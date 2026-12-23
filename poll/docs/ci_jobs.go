package docs

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	jobsWindow     = 24 * time.Hour
	jobsKeep       = 7 * 24 * time.Hour
	attemptsCap    = 50 // for each repo
	jobsParallel   = 4
	failedJobsCap  = 3
	logTailLines   = 40
	statusComplete = "completed"
)

type heldJobs struct {
	doc       wire.CIJobsDoc
	updatedAt string // of the run at the read; "": not known
	noLog     bool   // a log was not there: the next change of the run reads it
	lowQuota  bool   // a log was left out while degraded
}

func jobsID(repo, run string, attempt int) string {
	return repo + "/" + run + "/" + strconv.Itoa(max(attempt, 1))
}

// due tells if the run has news for the jobs doc.
func (c *CI) due(repo string, r wire.CIRun, degraded bool) bool {
	c.mu.Lock()
	h, ok := c.jobs[jobsID(repo, r.ID, r.Attempt)]
	c.mu.Unlock()
	done := r.Status == statusComplete
	at, err := time.Parse(time.RFC3339, r.UpdatedAt)
	switch {
	case !done && degraded, !ok && done && err == nil && c.b.c.Now().Sub(at) > jobsWindow:
		return false
	case !ok:
		return true
	case h.lowQuota:
		return !degraded
	case done:
		return !h.doc.Final || h.noLog && h.updatedAt != r.UpdatedAt
	}
	return h.updatedAt != r.UpdatedAt
}

func (c *CI) readJobs(ctx context.Context, repos []string, lists map[string]noted) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, jobsParallel)
	for _, repo := range repos {
		adapter, ok := c.src.CI(repo)
		if !ok {
			continue
		}
		for _, r := range lists[repo].runs {
			if ctx.Err() != nil || !c.due(repo, r, c.degraded()) {
				continue
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				if _, err := c.fetch(ctx, adapter, repo, r); err != nil && ctx.Err() == nil {
					c.b.c.Log.Debug("docs: jobs", "repo", repo, "run", r.ID, "err", err)
				}
			})
		}
	}
	wg.Wait()
}

func runRef(adapter provider.CIProvider, repo, run string, attempt int) wire.RunRef {
	ref := adapter.RepoRef(repo)
	return wire.RunRef{Account: adapter.Account(), Repo: &ref, ID: run, Attempt: max(attempt, 1)}
}

// Jobs reads the jobs of a run now. attempt 0 is the newest one. The vendor gives the jobs of the newest attempt
// only, so an older attempt comes from the mirror.
func (c *CI) Jobs(ctx context.Context, repo, run string, attempt int) (wire.CIJobsDoc, error) {
	adapter, ok := c.src.CI(repo)
	if !ok {
		return wire.CIJobsDoc{}, &provider.Error{Kind: provider.ErrNotFound}
	}
	r, err := adapter.Run(ctx, runRef(adapter, repo, run, attempt))
	if err != nil {
		return wire.CIJobsDoc{}, err
	}
	if attempt > 0 && attempt != max(r.Attempt, 1) {
		var doc wire.CIJobsDoc
		if !c.b.read(wire.MirrorCIJobs, jobsID(repo, run, attempt), &doc) {
			return doc, &provider.Error{Kind: provider.ErrNotFound}
		}
		return doc, nil
	}
	return c.fetch(ctx, adapter, repo, r)
}

// fetch reads one attempt and writes its doc. A read that fails at the write still gives the doc.
func (c *CI) fetch(ctx context.Context, adapter provider.CIProvider, repo string, r wire.CIRun) (wire.CIJobsDoc, error) {
	ref := runRef(adapter, repo, r.ID, r.Attempt)
	jobs, err := adapter.Jobs(ctx, ref)
	if err != nil {
		return wire.CIJobsDoc{}, err
	}
	id := jobsID(repo, r.ID, r.Attempt)
	c.mu.Lock()
	old := c.jobs[id]
	c.mu.Unlock()
	h := heldJobs{updatedAt: r.UpdatedAt, doc: wire.CIJobsDoc{Repo: repo, Run: r.ID, Attempt: ref.Attempt, Status: r.Status,
		Conclusion: r.Conclusion, Workflow: r.WorkflowName, HeadSha: r.HeadSha, HeadBranch: r.HeadBranch, Event: r.Event, URL: r.URL,
		Jobs: list(jobs), Failures: []wire.CIFailureView{}, FetchedAt: c.b.c.Now().UTC()}}
	var failed []wire.CIJob
	for _, j := range jobs {
		if wire.CIFailedConclusion(j.Conclusion) {
			failed = append(failed, j)
		}
	}
	done := r.Status == statusComplete
	limited := false
	if done && wire.CIFailedConclusion(r.Conclusion) || !done && len(failed) > 0 {
		limited = c.failures(ctx, adapter, ref, &h, failed[:min(len(failed), failedJobsCap)], old.doc.Failures)
	}
	// With no reason because of the rate limit, a later pass reads again.
	h.doc.Final = done && !limited && !h.lowQuota
	if err := ctx.Err(); err != nil {
		return wire.CIJobsDoc{}, err
	}
	var w batch
	w.add(wire.MirrorCIJobs, id, h.doc)
	if c.put(ctx, w) {
		c.mu.Lock()
		c.jobs[id] = h
		c.mu.Unlock()
	}
	return h.doc, nil
}

// failures adds a view for each failed job. A view with a log tail stays. It tells if the rate limit cut a read.
func (c *CI) failures(ctx context.Context, adapter provider.CIProvider, ref wire.RunRef, h *heldJobs, failed []wire.CIJob, old []wire.CIFailureView) (limited bool) {
	kept := func(job string) (wire.CIFailureView, bool) {
		i := slices.IndexFunc(old, func(v wire.CIFailureView) bool { return v.JobID == job && len(v.LogTail) > 0 })
		if i < 0 {
			return wire.CIFailureView{}, false
		}
		return old[i], true
	}
	var reasons []wire.CIFailureView
	if slices.ContainsFunc(failed, func(j wire.CIJob) bool { _, ok := kept(j.ID); return !ok }) {
		var err error
		reasons, err = adapter.Failures(ctx, ref, h.doc.Jobs)
		limited = errors.Is(err, provider.ErrRateLimited)
	}
	for _, j := range failed {
		if v, ok := kept(j.ID); ok {
			h.doc.Failures = append(h.doc.Failures, v)
			continue
		}
		v := wire.CIFailureView{Job: j.Name, JobID: j.ID, Messages: []string{}, URL: j.URL}
		if i := slices.IndexFunc(reasons, func(x wire.CIFailureView) bool { return x.JobID == j.ID }); i >= 0 {
			v.Step, v.Messages = reasons[i].Step, list(reasons[i].Messages)
		}
		if i := slices.IndexFunc(j.Steps, func(s wire.CIStep) bool { return s.Conclusion == "failure" }); v.Step == "" && i >= 0 {
			v.Step = j.Steps[i].Name
		}
		switch logs, ok := adapter.(provider.LogReader); {
		case !ok:
		case c.degraded():
			h.lowQuota = true
		default:
			raw, err := logs.Log(ctx, wire.JobRef{Run: ref, ID: j.ID})
			switch {
			case errors.Is(err, provider.ErrRateLimited):
				limited = true
			case err != nil:
				h.noLog = true
			default:
				v.LogTail = ci.CleanLog(raw, logTailLines)
			}
		}
		h.doc.Failures = append(h.doc.Failures, v)
	}
	return limited
}

// prune drops the old attempts and checks.
func (c *CI) prune(ctx context.Context) {
	now := c.b.c.Now()
	var w batch
	c.mu.Lock()
	ids := make([]string, 0, len(c.jobs))
	for id := range c.jobs {
		ids = append(ids, id)
	}
	// Newest first, so the cap drops the oldest.
	slices.SortFunc(ids, func(a, b string) int { return c.jobs[b].doc.FetchedAt.Compare(c.jobs[a].doc.FetchedAt) })
	count := map[string]int{}
	var jobs, checks []string
	for _, id := range ids {
		d := c.jobs[id].doc
		if count[d.Repo]++; count[d.Repo] > attemptsCap || now.Sub(d.FetchedAt) > jobsKeep {
			jobs = append(jobs, id)
			w.drop(wire.MirrorCIJobs, id)
		}
	}
	for id, h := range c.checks {
		if now.Sub(h.interestedAt) > checksKeep {
			checks = append(checks, id)
			w.drop(wire.MirrorCIChecks, id)
		}
	}
	c.mu.Unlock()
	if len(w.docs) == 0 || ctx.Err() != nil || !c.put(ctx, w) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range jobs {
		delete(c.jobs, id)
	}
	for _, id := range checks {
		delete(c.checks, id)
	}
}
