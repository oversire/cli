package ci

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
)

// freshWait is the most that a fresh read waits for the next change of the index.
const freshWait = 10 * time.Second

// Reader reads from the vendor in this daemon. VendorReader has it.
type Reader interface {
	Active() bool
	Refresh(ctx context.Context, repo string) error
	Jobs(ctx context.Context, repo, run string, attempt int) (checks.CIJobsDoc, error)
	Log(ctx context.Context, repo, job string) (string, error) // raw
	Workflows(ctx context.Context, repo string) (checks.CIWorkflows, error)
	Watch(ws []checks.CIWatch)
}

func active(r Reader) bool { return r != nil && r.Active() }

// Desk does the work of the CI routes that needs more than the index: the fresh reads, from the vendor or with an app
// call, and the writes.
type Desk struct {
	appCalls
	x    *Index
	read Reader
	lim  *Limiter
	// findings gives the open findings of a repo. Nil gives 0.
	findings func(repo string) int

	// FreshWait is the most that a fresh read waits for the next change of the index.
	FreshWait time.Duration
}

func NewDesk(x *Index, calls Calls, read Reader, lim *Limiter, self func() fleet.GroupMember, findings func(repo string) int) *Desk {
	return &Desk{appCalls: appCalls{calls: calls, self: self}, x: x, read: read, lim: lim, findings: findings, FreshWait: freshWait}
}

// SourceMachine gives the machine of the source app, for the texts.
func (d *Desk) SourceMachine() string { return d.x.SourceMachine() }

// Self names this machine.
func (d *Desk) Self() string { return d.self().Machine }

// CheckRepo trims repo and checks that it is owner/name.
func CheckRepo(repo string) (string, error) {
	repo = strings.TrimSpace(repo)
	parts := strings.Split(repo, "/")
	if len(parts) < 2 || slices.Contains(parts, "") {
		return "", invalid("Give the repo as owner/name.")
	}
	return repo, nil
}

func invalid(format string, a ...any) error { return app.Refuse(app.Invalid, format, a...) }

// limited runs fetch when the window of key is free. A fetch that fails frees the window.
func (d *Desk) limited(key, what string, fetch func() error) error {
	if retry, ok := d.lim.Allow(key); !ok {
		return &TooSoonError{retry: retry, window: d.lim.Window(), what: what}
	}
	if err := fetch(); err != nil {
		d.lim.Forget(key)
		return err
	}
	return nil
}

// refresh reads the runs of the repo once, from the vendor or with an app call. It then waits for the next change of
// the index.
func (d *Desk) refresh(ctx context.Context, repo string) error {
	return d.limited("refresh:"+repo, "repo", func() error {
		changed := d.x.Changed()
		var err error
		if active(d.read) {
			err = d.read.Refresh(ctx, repo)
		} else {
			_, err = d.call(ctx, "ci.refresh", map[string]any{"repo": repo})
		}
		if err != nil {
			return err
		}
		d.x.Wake()
		select {
		case <-changed:
		case <-time.After(d.FreshWait):
		case <-ctx.Done():
		}
		return nil
	})
}

// fetchJobs reads the jobs of one attempt, from the vendor or with an app call.
func (d *Desk) fetchJobs(ctx context.Context, repo, run string, attempt int, fresh bool) (doc checks.CIJobsDoc, err error) {
	err = d.limited("run:"+repo+"/"+run, "run", func() error {
		if active(d.read) {
			doc, err = d.read.Jobs(ctx, repo, run, attempt)
			return err
		}
		data, err := d.call(ctx, "ci.jobs", map[string]any{"repo": repo, "runId": run, "attempt": attempt, "fresh": fresh})
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			return &RefusedCall{Summary: "OverSire sent no jobs for run " + run + "."}
		}
		return nil
	})
	return doc, err
}

// Status gives the rollup of a ref. ref is the text of the caller. fresh reads the runs first.
func (d *Desk) Status(ctx context.Context, repo, text string, fresh bool) (checks.CIRollup, error) {
	var none checks.CIRollup
	ref, err := ParseRef(text)
	if err != nil {
		return none, invalid("Give the ref.")
	}
	st, err := d.x.Repo(repo)
	if err != nil {
		return none, err
	}
	if fresh {
		if err := d.refresh(ctx, st.Repo); err != nil {
			return none, err
		}
	}
	t, err := d.x.Resolve(st.Repo, ref)
	if err != nil {
		return none, err
	}
	roll, err := d.x.Rollup(st.Repo, t, nil)
	if err != nil {
		return none, err
	}
	roll.Ref = text
	return roll, nil
}

// Run gives one run with its jobs. attempt 0 is the newest one. It reads the jobs that the index does not have, and
// with fresh.
func (d *Desk) Run(ctx context.Context, repo, id string, attempt int, fresh bool) (checks.CIRunAnswer, error) {
	var none checks.CIRunAnswer
	st, err := d.x.Repo(repo)
	if err != nil {
		return none, err
	}
	ans, err := d.x.RunAnswer(st.Repo, id, attempt)
	if err != nil {
		return none, err
	}
	if _, has := d.x.JobsDoc(st.Repo, id, ans.Run.Attempt); !has || fresh {
		doc, err := d.fetchJobs(ctx, st.Repo, id, ans.Run.Attempt, fresh)
		if err != nil {
			return none, err
		}
		ans.Run.Jobs, ans.Run.Failures = doc.Jobs, doc.Failures
	}
	return ans, nil
}

// Failures gives the failures of a run attempt. It reads the jobs that the index does not have.
func (d *Desk) Failures(ctx context.Context, repo, id string, attempt int) (checks.CIFailuresAnswer, error) {
	ans, err := d.x.Failures(repo, id, attempt)
	if errors.Is(err, ErrNoJobs) {
		var doc checks.CIJobsDoc
		if doc, err = d.fetchJobs(ctx, ans.Repo, id, ans.Attempt, false); err == nil {
			ans.Failures = doc.Failures
			if ans.Failures == nil {
				ans.Failures = []checks.CIFailureView{}
			}
		}
	}
	return ans, err
}

// Workflows gives the workflows of a repo. It reads the ones that the book does not have, and with fresh.
func (d *Desk) Workflows(ctx context.Context, repo string, fresh bool) (checks.CIWorkflows, error) {
	var none checks.CIWorkflows
	st, err := d.x.Repo(repo)
	if err != nil {
		return none, err
	}
	wf, ok, err := d.x.book.Workflows(st.Repo)
	if err != nil {
		return none, err
	}
	if !ok || fresh {
		err = d.limited("workflows:"+st.Repo, "repo", func() error {
			if active(d.read) {
				if wf, err = d.read.Workflows(ctx, st.Repo); err != nil {
					return err
				}
			} else {
				data, err := d.call(ctx, "ci.workflows", map[string]any{"repo": st.Repo})
				if err != nil {
					return err
				}
				if err := json.Unmarshal(data, &wf); err != nil {
					return &RefusedCall{Summary: "OverSire sent no workflows."}
				}
			}
			wf.Repo = st.Repo
			return d.x.book.PutWorkflows(wf)
		})
		if err != nil {
			return none, err
		}
	}
	if wf.Workflows == nil {
		wf.Workflows = []checks.CIWorkflow{}
	}
	wf.CIFreshness = d.x.Freshness(st.Repo)
	return wf, nil
}

// Write runs one ci.* write for who and gives its data. A rerun shows as queued until the mirror has the new attempt.
func (d *Desk) Write(ctx context.Context, who event.Actor, id string, in checks.CIActionRequest) (checks.CIActionResult, error) {
	var none checks.CIActionResult
	st, err := d.x.Repo(in.Repo)
	if err != nil {
		return none, err
	}
	in.Repo = st.Repo
	// The agent goes in the call, not in the args.
	agent := in.Agent
	in.Agent = ""
	args, err := json.Marshal(in)
	if err != nil {
		return none, err
	}
	data, err := d.send(ctx, who, id, agent, args)
	if err != nil {
		return none, err
	}
	var res checks.CIActionResult
	if err := json.Unmarshal(data, &res); err != nil {
		return none, &RefusedCall{Summary: "OverSire sent no result for " + id + "."}
	}
	if (id == CallRerun || id == CallRerunJob) && !res.Noop && res.Run != nil {
		d.x.ExpectAttempt(st.Repo, in.Run, res.Run.Attempt+1)
	}
	return res, nil
}

// Stats gives the Insights stats of days. org "" is all. withReport adds the report for an agent.
func (d *Desk) Stats(days int, org string, withReport bool) (checks.CIStats, error) {
	s, err := d.x.book.Stats(StatsQuery{Days: days, Org: org, Now: d.x.now(), Findings: d.findings})
	if err == nil && withReport {
		s.Report = report(s)
	}
	return s, err
}
