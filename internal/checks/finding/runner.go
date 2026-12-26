package finding

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/event"
)

// ciRun is a run of the CI history.
type ciRun = ci.HistoryRun

const (
	firstRun = 2 * time.Minute
	runEvery = time.Hour
	// shortHistory is the history that a repo needs for the rate detectors.
	shortHistory = 7 * 24 * time.Hour
	// WindowDays is the history that the detectors read.
	WindowDays = 30
)

// InputSource makes the input of a run.
type InputSource interface {
	Input(ctx context.Context, now time.Time) (Input, error)
}

// Report tells what one run did.
type Report struct {
	At         time.Time `json:"at"`
	Detectors  int       `json:"detectors"`
	Candidates int       `json:"candidates"`
	Opened     int       `json:"opened"`
	// Changed counts the findings that opened again.
	Changed int `json:"changed"`
	Fixed   int `json:"fixed"`
	// Skipped is the reason for a run that did not happen.
	Skipped string `json:"skipped,omitempty"`
}

// Runner runs the detectors each hour and keeps the store and the events up to date.
type Runner struct {
	// Home tells if this daemon is the home of the group. Only home runs the detectors. nil: always.
	Home func() bool
	Log  *slog.Logger

	st        *Store
	detectors []Detector
	in        InputSource
	events    Events
	notify    func(checks.VerifyFinding)
	now       func() time.Time
	after     func(time.Duration) <-chan time.Time
	mu        sync.Mutex
}

// NewRunner makes a runner. events and notify may be nil.
func NewRunner(st *Store, detectors []Detector, in InputSource, events Events, notify func(checks.VerifyFinding), now func() time.Time) *Runner {
	if now == nil {
		now = time.Now
	}
	if notify == nil {
		notify = func(checks.VerifyFinding) {}
	}
	return &Runner{Log: slog.Default(), st: st, detectors: detectors, in: in, events: events, notify: notify, now: now, after: time.After}
}

// Run runs 2 min after the start and then each hour, until ctx ends.
func (r *Runner) Run(ctx context.Context) error {
	wait := firstRun
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-r.after(wait):
		}
		if _, err := r.Once(ctx); err != nil && ctx.Err() == nil {
			r.Log.WarnContext(ctx, "verify findings: run the detectors", "err", err)
		}
		wait = runEvery
	}
}

func (r *Runner) emit(ctx context.Context, d event.Draft) {
	if r.events != nil {
		r.events.AddSession(ctx, "", d)
	}
}

// SetState changes the state of a finding, writes its event and tells the pages. by is "human", "agent" or "detector".
func (r *Runner) SetState(ctx context.Context, id string, patch checks.VerifyFindingPatch, by string) (checks.VerifyFinding, error) {
	before, ok, err := r.st.Get(id)
	if err == nil && !ok {
		err = ErrNotFound
	}
	if err != nil {
		return before, err
	}
	f, err := r.st.SetState(before.ID, patch, by)
	if err != nil {
		return f, err
	}
	if before.State != f.State {
		r.emit(ctx, changedDraft(f, before.State, by, patch.Reason))
	}
	r.notify(f)
	return f, nil
}

// PutAI writes the weekly AI result and tells the pages. The AI changes no state, so it writes no event row.
func (r *Runner) PutAI(in checks.VerifyFindingsAI) (int, error) {
	n, changed, err := r.st.PutAI(in)
	if err != nil {
		return 0, err
	}
	for _, f := range changed {
		r.notify(f)
	}
	return n, nil
}

// Once runs the detectors now. A repo with less than 7 days of history gets the per-run detectors only.
func (r *Runner) Once(ctx context.Context) (Report, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Home != nil && !r.Home() {
		return Report{Skipped: "This daemon is not the home of the group."}, nil
	}
	now := r.now()
	in, err := r.in.Input(ctx, now)
	if err != nil {
		return Report{}, err
	}
	in.Now, in.Days = now, cmpDays(in.Days)
	if b, ok := in.Workflows.(interface {
		Bind(context.Context) WorkflowFacts
	}); ok {
		in.Workflows = b.Bind(ctx)
	}
	rep := Report{At: now, Detectors: len(r.detectors)}
	long := longRuns(in, now)
	for _, d := range r.detectors {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if err := r.apply(ctx, d, in, long, &rep); err != nil {
			return rep, err
		}
	}
	return rep, r.st.SetLastRun(now)
}

func cmpDays(d int) int {
	if d <= 0 {
		return WindowDays
	}
	return d
}

// longRuns keeps the runs of the repos with a history of 7 days or more.
func longRuns(in Input, now time.Time) []ciRun {
	var out []ciRun
	for _, run := range in.Runs {
		if since, ok := in.Covered[run.Repo]; ok && now.Sub(since) >= shortHistory {
			out = append(out, run)
		}
	}
	return out
}

func (r *Runner) apply(ctx context.Context, d Detector, in Input, long []ciRun, rep *Report) error {
	tr := TraitsOf(d)
	din := in
	if !tr.PerRun {
		din.Runs = long
	}
	seen := map[string][]string{}
	for _, c := range d.Detect(din) {
		c.Detector, c.Rule = d.ID(), d.Rule()
		rep.Candidates++
		seen[c.Repo] = append(seen[c.Repo], c.Subject)
		before, had, err := r.st.Get(FindingID(c.Detector, c.Repo, c.Subject))
		if err != nil {
			return err
		}
		f, opened, reason, err := r.st.upsert(c)
		if err != nil {
			return err
		}
		switch {
		case opened:
			rep.Opened++
			r.emit(ctx, openedDraft(f))
			r.notify(f)
		case had && before.State != f.State:
			rep.Changed++
			r.emit(ctx, changedDraft(f, before.State, string(checks.ByDetector), reason))
			r.notify(f)
		}
	}
	repos, err := r.resolvable(d, tr, din)
	if err != nil {
		return err
	}
	for _, repo := range repos {
		if err := r.resolve(ctx, d, tr, repo, seen[repo], din, rep); err != nil {
			return err
		}
	}
	return nil
}

// resolvable gives the repos for which the absence of a candidate means that the waste is gone.
func (r *Runner) resolvable(d Detector, tr Traits, in Input) ([]string, error) {
	repos, err := r.st.ActiveRepos(d.ID())
	if err != nil || tr.Global {
		return repos, err
	}
	have := map[string]bool{}
	for _, run := range in.Runs {
		have[run.Repo] = true
	}
	return slices.DeleteFunc(repos, func(repo string) bool { return !have[repo] }), nil
}

func (r *Runner) resolve(ctx context.Context, d Detector, tr Traits, repo string, seen []string, in Input, rep *Report) error {
	active, err := r.st.Active(d.ID(), repo)
	if err != nil {
		return err
	}
	if tr.Quiet > 0 {
		// A rate detector waits for a quiet time that has runs. A repo with no new run proves nothing.
		if !hasRunSince(in, repo, in.Now.Add(-tr.Quiet)) {
			return nil
		}
		for _, f := range active {
			if f.LastSeen != nil && f.LastSeen.After(in.Now.Add(-tr.Quiet)) {
				seen = append(seen, f.Subject)
			}
		}
	}
	before := map[string]checks.VerifyFindingState{}
	for _, f := range active {
		before[f.ID] = f.State
	}
	fixed, err := r.st.Resolve(d.ID(), repo, seen, in.Now)
	if err != nil {
		return err
	}
	for _, f := range fixed {
		rep.Fixed++
		r.emit(ctx, changedDraft(f, before[f.ID], string(checks.ByDetector), "The detector found no more evidence."))
		r.notify(f)
	}
	return nil
}

func hasRunSince(in Input, repo string, since time.Time) bool {
	return slices.ContainsFunc(in.Runs, func(r ciRun) bool { return r.Repo == repo && r.Created().After(since) })
}
