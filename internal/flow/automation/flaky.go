package automation

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
)

const (
	flakyKind = "ci-flaky"
	flakyLife = 14 * 24 * time.Hour // the life of a mark
	freshRun  = 10 * time.Minute
)

// Flaky runs the failed jobs of a flaky workflow one time again. A record of ai-outputs marks each flaky workflow;
// the app shows the mark.
type Flaky struct {
	d       Deps
	runs    func() map[string][]checks.CIRun // the runs of each repository of the poll
	marks   fleet.Collection[ai.AIOutput]
	watched func(repo string, r checks.CIRun) bool
	rerun   func(context.Context, event.Actor, ci.RunAsk) (checks.CIActionResult, error)
}

func NewFlaky(d Deps, runs func() map[string][]checks.CIRun, marks fleet.Collection[ai.AIOutput],
	watched func(repo string, r checks.CIRun) bool,
	rerun func(context.Context, event.Actor, ci.RunAsk) (checks.CIActionResult, error)) *Flaky {
	return &Flaky{d: d, runs: runs, marks: marks, watched: watched, rerun: rerun}
}

type flakyMemory struct {
	Retried []string             `json:"retried,omitempty"` // the addresses of the runs that had their re-run
	Failed  map[string]failedRun `json:"failed,omitempty"`  // the failed runs, by address
}

type failedRun struct {
	Attempt int       `json:"attempt"`
	At      time.Time `json:"at"`
}

func (m *flakyMemory) retry(url string) {
	if !slices.Contains(m.Retried, url) {
		m.Retried = append(m.Retried, url)
		m.Retried = m.Retried[max(0, len(m.Retried)-200):]
	}
}

// Look learns the flaky workflows from the runs, and starts the re-runs.
func (f *Flaky) Look(ctx context.Context) error {
	mem, err := f.load()
	if err != nil || !f.on() {
		return err
	}
	if mem.Failed == nil {
		mem.Failed = map[string]failedRun{}
	}
	runs := f.runs()
	repos := slices.Sorted(maps.Keys(runs))
	passed := map[string]bool{} // the failed runs whose commit passed after them
	for _, repo := range repos {
		if err := f.learn(repo, runs[repo], &mem, passed); err != nil {
			return err
		}
	}
	if err := f.expire(); err != nil {
		return err
	}
	maps.DeleteFunc(mem.Failed, func(_ string, r failedRun) bool { return f.d.Now().Sub(r.At) >= flakyLife })

	var errs []error
	for _, repo := range repos {
		for _, r := range runs[repo] {
			if passed[r.URL] || !f.due(repo, r, mem) || !f.d.Owns() {
				continue
			}
			mem.retry(r.URL)
			if err := f.d.Memory.Save("flaky", mem); err != nil {
				return err
			}
			// A refused re-run has no second try: a run gets one.
			who := event.Actor{Type: event.ActorSystem, Name: "flaky", Via: "daemon"}
			if _, err := f.rerun(ctx, who, ci.RunAsk{Repo: repo, Run: r.ID, Failed: true}); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", r.URL, err))
			}
		}
	}
	return errors.Join(append(errs, f.d.Memory.Save("flaky", mem))...)
}

// load reads the memory, after it took the file of the app.
func (f *Flaky) load() (flakyMemory, error) {
	var mem flakyMemory
	if err := f.d.Memory.Load("flaky", &mem); err != nil {
		return mem, err
	}
	err := f.d.Memory.adopt("flaky", "ci-assist.json", &mem, func(data []byte) error { return f.join(&mem, data) })
	return mem, err
}

// join adds the marks of the app.
func (f *Flaky) join(mem *flakyMemory, data []byte) error {
	var old struct {
		Flaky   map[string]appleTime `json:"flaky"`
		Retried []string             `json:"retried"`
	}
	if err := json.Unmarshal(data, &old); err != nil {
		return err
	}
	for _, url := range old.Retried {
		mem.retry(url)
	}
	for subject, at := range old.Flaky {
		if err := f.mark(subject, at.Time()); err != nil {
			return err
		}
	}
	return nil
}

// Takes tells that the re-run of a failed run comes or came. Thus no AI reason is paid for this failure.
func (f *Flaky) Takes(repo string, r checks.CIRun) bool {
	var mem flakyMemory
	if !f.on() || f.d.Memory.Load("flaky", &mem) != nil {
		return false
	}
	return r.Attempt <= 1 && slices.Contains(mem.Retried, r.URL) || f.due(repo, r, mem)
}

func (f *Flaky) on() bool { return f.d.Settings.Now().AIJobs.Flaky && f.d.Owns() }

// due tells that r is a new failure of a flaky workflow, with no re-run and no agent.
func (f *Flaky) due(repo string, r checks.CIRun, mem flakyMemory) bool {
	if r.Status != "completed" || r.Conclusion != "failure" || r.Attempt > 1 || slices.Contains(mem.Retried, r.URL) {
		return false
	}
	// An old failure stays: else the first look after a start would run old runs again.
	ended, _ := time.Parse(time.RFC3339, r.UpdatedAt)
	if !ended.After(f.d.Since()) && f.d.Now().Sub(ended) >= freshRun {
		return false
	}
	mark, ok, err := f.marks.Get(flakyKind + ":" + flakySubject(repo, r))
	return ok && err == nil && f.d.Now().Sub(mark.At) < flakyLife && !f.watched(repo, r)
}

// learn marks each workflow that failed and then passed on one commit, or passed on a later attempt.
func (f *Flaky) learn(repo string, runs []checks.CIRun, mem *flakyMemory, passed map[string]bool) error {
	done := slices.DeleteFunc(slices.Clone(runs), func(r checks.CIRun) bool { return r.Status != "completed" })
	slices.SortStableFunc(done, func(a, b checks.CIRun) int { return cmp.Compare(a.CreatedAt, b.CreatedAt) })
	failed := map[string][]string{} // the addresses, by workflow and commit
	for _, r := range done {
		subject := flakySubject(repo, r)
		at, _ := time.Parse(time.RFC3339, r.UpdatedAt)
		if r.Conclusion == "failure" {
			failed[subject+"|"+r.HeadSha] = append(failed[subject+"|"+r.HeadSha], r.URL)
			mem.Failed[r.URL] = failedRun{Attempt: max(r.Attempt, 1), At: at}
			continue
		}
		old, again := mem.Failed[r.URL]
		delete(mem.Failed, r.URL)
		before := failed[subject+"|"+r.HeadSha]
		if r.Conclusion == "success" && (len(before) > 0 || again && r.Attempt > old.Attempt) {
			for _, url := range before {
				passed[url] = true
			}
			if err := f.mark(subject, at); err != nil {
				return err
			}
		}
	}
	return nil
}

func flakySubject(repo string, r checks.CIRun) string {
	return repo + "|" + cmp.Or(r.WorkflowName, r.Name)
}

// mark writes the record of a flaky workflow. at is its last flaky run.
func (f *Flaky) mark(subject string, at time.Time) error {
	id := flakyKind + ":" + subject
	old, ok, err := f.marks.Get(id)
	if err != nil {
		return err
	}
	if !f.d.Owns() || f.d.Now().Sub(at) >= flakyLife || ok && !at.After(old.At) {
		return nil
	}
	return f.marks.Put(id, ai.AIOutput{ID: id, Kind: flakyKind, Subject: subject, Body: json.RawMessage("{}"),
		At: at.UTC().Truncate(time.Second)})
}

// expire removes the marks that are too old.
func (f *Flaky) expire() error {
	all, err := f.marks.All()
	if err != nil {
		return err
	}
	for id, rec := range all {
		if rec.Kind == flakyKind && f.d.Now().Sub(rec.At) >= flakyLife && f.d.Owns() {
			if err := f.marks.Delete(id); err != nil {
				return err
			}
		}
	}
	return nil
}
