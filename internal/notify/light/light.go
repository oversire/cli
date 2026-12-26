// Package light gives the light of the menu bar (OVERSIRE-1323).
package light

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/tracker/work"
)

const testWait = 2 * time.Minute // a test that waits longer shows the wait mark

// Sources are the reads of the light. Each one is on this machine.
type Sources struct {
	Needs   func(ctx context.Context) work.NeedsList
	Runs    func() map[string][]checks.CIRun // by repo
	Ignored func() map[string]checks.IgnoredFailure
	Tests   func(ctx context.Context) []checks.VerifyRun // queued and running
	Limits  func() agent.AgentAccountsPage
	Problem func() int
	Unread  func() int // nil or a zero when the unread dot is off
	Shots   func() int // the screenshots that wait in the snap baskets
}

// Server gives the light the clients of the daemon.
type Server interface {
	Screens() []notify.Screen
	SendScreen(id uint64, msg any) bool
}

// Light keeps the light that the screens have.
type Light struct {
	s   Sources
	srv Server
	now func() time.Time

	mu   sync.Mutex
	last *StatusLight
}

func NewLight(s Sources, srv Server, now func() time.Time) *Light {
	return &Light{s: s, srv: srv, now: now}
}

// Current gives the light for the rows of Needs you that wait now.
func (l *Light) Current(ctx context.Context) StatusLight { return l.read(ctx, l.s.Needs(ctx)) }

func (l *Light) read(ctx context.Context, list work.NeedsList) StatusLight {
	out := StatusLight{State: "none", Badge: "none"}
	first, stuck := l.runState(&out)
	words := label{first}
	count := map[work.NeedsKind]int{}
	for _, r := range list.Rows {
		count[r.Kind]++
	}
	sessions := count[work.NeedsInput] + count[work.NeedsStuck]
	questions := count[work.NeedsQuestion] + count[work.NeedsPermission]
	runbooks := count[work.NeedsGate] + count[work.NeedsStepEnded] + count[work.NeedsRoundLimit]
	reviews, limited := count[work.NeedsReview], count[work.NeedsUsageLimit]
	if count[work.NeedsRunsStuck] == 0 {
		stuck = 0 // no stuck run, or the user snoozed the row
	}
	waiting, stalled := l.tests(ctx)
	problems := l.s.Problem()
	words.say(stuck, "run stuck", "runs stuck")
	words.say(sessions, "session waits", "sessions wait")
	words.say(questions, "question", "questions")
	words.say(runbooks, "runbook waits", "runbooks wait")
	words.say(reviews, "review to do", "reviews to do")
	words.say(problems, "problem", "problems")
	words.say(waiting, "test waits > 2 min", "tests wait > 2 min")
	words.say(stalled, "test stalled", "tests stalled")
	words.say(limited, "session limited", "sessions limited")
	out.Dot = sessions+questions+runbooks+reviews+stuck+stalled+limited > 0 || l.s.Unread() > 0
	out.Problem, out.VerifyWait = problems > 0, waiting > 0
	if harness, level := l.limit(); level != "" {
		out.Limit = string(level)
		words = append(words, harness+" "+string(level))
	}
	out.Label = strings.Join(words, " · ")
	out.Shots = l.s.Shots()
	return out
}

// label is the parts of the text of the light.
type label []string

// say adds a count. A zero adds nothing.
func (w *label) say(n int, one, many string) {
	switch {
	case n == 1:
		*w = append(*w, "1 "+one)
	case n > 1:
		*w = append(*w, fmt.Sprintf("%d %s", n, many))
	}
}

// runState sets the state of the CI runs in out. It gives the first part of the label and the number of stuck runs.
func (l *Light) runState(out *StatusLight) (first string, stuck int) {
	var active, any, failed bool
	ignored := l.s.Ignored()
	for _, runs := range l.s.Runs() {
		any = any || len(runs) > 0
		waits := checks.StuckRuns(runs, l.now())
		stuck += len(waits)
		active = active || slices.ContainsFunc(runs, func(r checks.CIRun) bool {
			return r.Status != "completed" && !slices.ContainsFunc(waits, func(s checks.StuckRun) bool { return s.Run.ID == r.ID })
		})
		failed = failed || len(ci.Failing(runs, ignored)) > 0
	}
	first = "No runs"
	switch {
	case active:
		out.State, out.Badge, out.Pulse, first = "running", "hourglass", true, "Run in progress"
	case failed:
		out.State, out.Badge, first = "failed", "cross", "Run failed"
	case any:
		out.State, out.Badge, first = "passing", "check", "All runs passing"
	}
	return first, stuck
}

// tests counts the tests that wait long and the tests that stalled.
func (l *Light) tests(ctx context.Context) (waiting, stalled int) {
	for _, r := range l.s.Tests(ctx) {
		switch {
		case r.Stalled():
			stalled++
		case r.State == checks.VerifyQueued && l.now().Sub(r.QueuedAt) > testWait:
			waiting++
		}
	}
	return waiting, stalled
}

// limit gives the worst window that no acknowledge holds, from High. level is "" for none.
func (l *Light) limit() (harness string, level agent.AgentLimitLevel) {
	page := l.s.Limits()
	for _, a := range page.Accounts {
		if open := agentaccount.OpenLevel(a, page.Acks); open.Rank() >= agent.AgentLevelHigh.Rank() && open.Rank() > level.Rank() {
			harness, level = a.Harness, open
		}
	}
	return harness, level
}

// Update sends the light to each screen when it changed (notices.Desk.After).
func (l *Light) Update(ctx context.Context, list work.NeedsList) {
	light := l.read(ctx, list)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last != nil && *l.last == light {
		return
	}
	l.last = &light
	for _, s := range l.srv.Screens() {
		if !s.Stream {
			l.srv.SendScreen(s.ID, StatusLightFrame{Type: FrameStatusLight, Light: light})
		}
	}
}

// Screen gives a client the light that the other ones have (server.NotifyClients.OnScreen).
func (l *Light) Screen(s notify.Screen) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last != nil && !s.Stream {
		l.srv.SendScreen(s.ID, StatusLightFrame{Type: FrameStatusLight, Light: *l.last})
	}
}
