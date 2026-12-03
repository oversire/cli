package finding

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/wire"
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
	notify    func(wire.VerifyFinding)
	now       func() time.Time
	after     func(time.Duration) <-chan time.Time
	mu        sync.Mutex
}

// NewRunner makes a runner. events and notify may be nil.
func NewRunner(st *Store, detectors []Detector, in InputSource, events Events, notify func(wire.VerifyFinding), now func() time.Time) *Runner {
	if now == nil {
		now = time.Now
	}
	if notify == nil {
		notify = func(wire.VerifyFinding) {}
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
			r.Log.Warn("verify findings: run the detectors", "err", err)
		}
		wait = runEvery
	}
}

func (r *Runner) emit(d wire.EventDraft) {
	if r.events != nil {
		r.events.Add("", d)
	}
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
		if err := r.apply(d, in, long, &rep); err != nil {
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

func (r *Runner) apply(d Detector, in Input, long []ciRun, rep *Report) error {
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
		f, opened, err := r.st.Upsert(c)
		if err != nil {
			return err
		}
		switch {
		case opened:
			rep.Opened++
			r.emit(openedDraft(f))
			r.notify(f)
		case had && before.State != f.State:
			rep.Changed++
			reason := "The waste came back."
			if before.State == wire.FindingIgnored {
				reason = "The time to ignore the finding ended."
			}
			r.emit(changedDraft(f, before.State, string(wire.ByDetector), reason))
			r.notify(f)
		}
	}
	repos, err := r.resolvable(d, tr, din)
	if err != nil {
		return err
	}
	for _, repo := range repos {
		if err := r.resolve(d, tr, repo, seen[repo], din, rep); err != nil {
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

func (r *Runner) resolve(d Detector, tr Traits, repo string, seen []string, in Input, rep *Report) error {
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
	before := map[string]wire.VerifyFindingState{}
	for _, f := range active {
		before[f.ID] = f.State
	}
	fixed, err := r.st.Resolve(d.ID(), repo, seen, in.Now)
	if err != nil {
		return err
	}
	for _, f := range fixed {
		rep.Fixed++
		r.emit(changedDraft(f, before[f.ID], string(wire.ByDetector), "The detector found no more evidence."))
		r.notify(f)
	}
	return nil
}

func hasRunSince(in Input, repo string, since time.Time) bool {
	return slices.ContainsFunc(in.Runs, func(r ciRun) bool { return r.Repo == repo && r.Created().After(since) })
}
