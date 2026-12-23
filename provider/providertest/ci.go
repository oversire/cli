package providertest

import (
	"context"
	"slices"
	"strings"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

type CIOptions struct {
	Repo                          wire.RepoRef
	ReadOnly                      bool
	DispatchWorkflow, DispatchRef string // "": no dispatch
}

// CI checks the newest run of o.Repo. Without ReadOnly it runs each RunAction on that run.
func CI(ctx context.Context, c provider.CIProvider, o CIOptions) error {
	r := &report{}
	r.flags(c)
	_, err := c.Workflows(ctx, o.Repo)
	r.step("workflows", err)
	runs, err := c.Runs(ctx, provider.RunQuery{Repo: o.Repo, Limit: 3})
	if !r.step("runs", err) {
		return r.err()
	}
	r.expect(len(runs) <= 3, "runs gave %d for limit 3", len(runs))
	r.expect(slices.IsSortedFunc(runs, func(a, b wire.CIRun) int { return strings.Compare(b.CreatedAt, a.CreatedAt) }), "runs are not newest first")
	r.expect(len(runs) > 0, "no run in %s", o.Repo.Path)
	if len(runs) == 0 {
		return r.err()
	}
	refOf := func(run wire.CIRun) wire.RunRef {
		return wire.RunRef{Account: c.Account(), Repo: &o.Repo, ID: run.ID, Attempt: max(run.Attempt, 1)}
	}
	newest := runs[0]
	ref := refOf(newest)
	one, err := c.Run(ctx, ref)
	if r.step("run", err) {
		r.expect(one.ID == newest.ID, "run gave %s for %s", one.ID, newest.ID)
		r.expect(slices.Contains([]string{"queued", "in_progress", "completed"}, one.Status), "the run status %q is not known", one.Status)
	}
	jobs, err := c.Jobs(ctx, ref)
	r.step("jobs", err)
	all, err := c.AllJobs(ctx, ref)
	if r.step("all jobs", err) {
		r.expect(!slices.ContainsFunc(all, func(j wire.CIJob) bool { return j.Attempt == 0 }), "all jobs gave a job with no attempt")
	}
	failures, err := c.Failures(ctx, ref, nil)
	if r.step("failures", err) {
		r.expect(!slices.ContainsFunc(failures, func(f wire.CIFailureView) bool { return f.Messages == nil }), "a failure has a null list")
	}
	if cp, ok := c.(provider.CommitPoller); ok {
		page, err := cp.PollCommit(ctx, provider.CommitInterest{Repo: o.Repo.Path, SHA: newest.HeadSha}, "")
		if r.step("poll commit", err) {
			r.events(c, page.Events, map[string]bool{})
		}
	}
	if len(jobs) > 0 {
		job := wire.JobRef{Run: ref, ID: jobs[0].ID}
		if logs, ok := c.(provider.LogReader); ok {
			_, err := logs.Log(ctx, job)
			r.step("log", err)
		}
		if jr, ok := c.(provider.JobRerunner); ok && !o.ReadOnly {
			r.step("rerun job", jr.RerunJob(ctx, job))
		}
	}
	if g, ok := c.(provider.GateApprover); ok {
		for _, run := range runs {
			gates, err := g.DeployGates(ctx, refOf(run))
			r.step("gates", err)
			r.expect(!slices.ContainsFunc(gates, func(x provider.DeployGate) bool { return x.ID == "" || x.Name == "" }),
				"a gate of run %s has no id or no name", run.ID)
		}
	}
	if d, ok := c.(provider.Dispatcher); ok && !o.ReadOnly && o.DispatchWorkflow != "" {
		started, err := d.Dispatch(ctx, o.Repo, o.DispatchWorkflow, o.DispatchRef, nil)
		if r.step("dispatch", err) && started != nil {
			r.expect(started.Repo != nil && *started.Repo == o.Repo, "dispatch gave a run of another repo")
		}
	}
	for _, a := range []wire.RunAction{wire.RunRerun, wire.RunRerunFailed, wire.RunCancel} {
		need := provider.CapRerun
		if a == wire.RunCancel {
			need = provider.CapCancel
		}
		switch {
		case !provider.Has(c, need):
			r.unsupported("perform "+string(a)+" without "+string(need), c.Perform(ctx, ref, a), need)
		case !o.ReadOnly:
			r.step("perform "+string(a), c.Perform(ctx, ref, a))
		}
	}
	return r.err()
}
