package adaptertest

import (
	"context"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

type CIOptions struct {
	Repo                          vendors.RepoRef
	ReadOnly                      bool
	DispatchWorkflow, DispatchRef string // "": no dispatch
}

// CI checks the newest run of o.Repo. Without ReadOnly it runs each RunAction on that run.
func CI(ctx context.Context, c checks.CIProvider, o CIOptions) error {
	r := &Report{}
	_, err := c.Workflows(ctx, o.Repo)
	r.Step("workflows", err)
	runs, err := c.Runs(ctx, checks.RunQuery{Repo: o.Repo, Limit: 3})
	if !r.Step("runs", err) {
		return r.Err()
	}
	r.Expect(len(runs) <= 3, "runs gave %d for limit 3", len(runs))
	r.Expect(slices.IsSortedFunc(runs, func(a, b checks.CIRun) int { return strings.Compare(b.CreatedAt, a.CreatedAt) }), "runs are not newest first")
	r.Expect(len(runs) > 0, "no run in %s", o.Repo.Path)
	if len(runs) == 0 {
		return r.Err()
	}
	refOf := func(run checks.CIRun) checks.RunRef {
		return checks.RunRef{Account: c.Account(), Repo: &o.Repo, ID: run.ID, Attempt: max(run.Attempt, 1)}
	}
	newest := runs[0]
	ref := refOf(newest)
	jobs := r.readRun(ctx, c, ref, newest.ID)
	if cp, ok := c.(checks.CommitPoller); ok {
		page, err := cp.PollCommit(ctx, checks.CommitInterest{Repo: o.Repo.Path, SHA: newest.HeadSha}, "")
		if r.Step("poll commit", err) {
			r.events(c, page.Events, map[string]bool{})
		}
	}
	if len(jobs) > 0 {
		r.job(ctx, c, checks.JobRef{Run: ref, ID: jobs[0].ID}, o.ReadOnly)
	}
	if g, ok := c.(checks.GateApprover); ok {
		for _, run := range runs {
			r.gates(ctx, g, refOf(run))
		}
	}
	if d, ok := c.(checks.Dispatcher); ok && !o.ReadOnly && o.DispatchWorkflow != "" {
		r.dispatch(ctx, d, o)
	}
	r.runActions(ctx, c, ref, o.ReadOnly)
	return r.Err()
}

// readRun checks the reads of one run. It gives the jobs of the run.
func (r *Report) readRun(ctx context.Context, c checks.CIProvider, ref checks.RunRef, id string) []checks.CIJob {
	one, err := c.Run(ctx, ref)
	if r.Step("run", err) {
		r.Expect(one.ID == id, "run gave %s for %s", one.ID, id)
		r.Expect(slices.Contains([]string{"queued", "in_progress", "completed"}, one.Status), "the run status %q is not known", one.Status)
	}
	jobs, err := c.Jobs(ctx, ref)
	r.Step("jobs", err)
	all, err := c.AllJobs(ctx, ref)
	if r.Step("all jobs", err) {
		r.Expect(!slices.ContainsFunc(all, func(j checks.CIJob) bool { return j.Attempt == 0 }), "all jobs gave a job with no attempt")
	}
	failures, err := c.Failures(ctx, ref, nil)
	if r.Step("failures", err) {
		r.Expect(!slices.ContainsFunc(failures, func(f checks.CIFailureView) bool { return f.Messages == nil }), "a failure has a null list")
	}
	return jobs
}

func (r *Report) job(ctx context.Context, c checks.CIProvider, job checks.JobRef, readOnly bool) {
	if logs, ok := c.(checks.LogReader); ok {
		_, err := logs.Log(ctx, job)
		r.Step("log", err)
	}
	if jr, ok := c.(checks.JobRerunner); ok && !readOnly {
		r.Step("rerun job", jr.RerunJob(ctx, job))
	}
}

func (r *Report) gates(ctx context.Context, g checks.GateApprover, ref checks.RunRef) {
	gates, err := g.DeployGates(ctx, ref)
	r.Step("gates", err)
	r.Expect(!slices.ContainsFunc(gates, func(x checks.DeployGate) bool { return x.ID == "" || x.Name == "" }),
		"a gate of run %s has no id or no name", ref.ID)
}

func (r *Report) dispatch(ctx context.Context, d checks.Dispatcher, o CIOptions) {
	started, err := d.Dispatch(ctx, o.Repo, o.DispatchWorkflow, o.DispatchRef, nil)
	if r.Step("dispatch", err) && started != nil {
		r.Expect(started.Repo != nil && *started.Repo == o.Repo, "dispatch gave a run of another repo")
	}
}

func (r *Report) runActions(ctx context.Context, c checks.CIProvider, ref checks.RunRef, readOnly bool) {
	for _, a := range []checks.RunAction{checks.RunRerun, checks.RunRerunFailed, checks.RunCancel} {
		need := checks.CapRerun
		if a == checks.RunCancel {
			need = checks.CapCancel
		}
		switch {
		case !slices.Contains(c.Flags(), need):
			r.Unsupported("perform "+string(a)+" without "+string(need), c.Perform(ctx, ref, a), need)
		case !readOnly:
			r.Step("perform "+string(a), c.Perform(ctx, ref, a))
		}
	}
}
