// Package statuslight gives the light of the menu bar (OVERSIRE-1323).
package statuslight

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const testWait = 2 * time.Minute // a test that waits longer shows the wait mark

// Sources are the reads of the light. Each one is on this machine.
type Sources struct {
	Needs   func(ctx context.Context) wire.NeedsList
	Runs    func() map[string][]wire.CIRun // by repo
	Ignored func() map[string]wire.IgnoredFailure
	Tests   func(ctx context.Context) []wire.VerifyRun // queued and running
	Limits  func() wire.AgentAccountsPage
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
	last *wire.StatusLight
}

func NewLight(s Sources, srv Server, now func() time.Time) *Light {
	return &Light{s: s, srv: srv, now: now}
}

// Read gives the light for the rows of Needs you.
func (l *Light) Read(ctx context.Context, list wire.NeedsList) wire.StatusLight {
	var active, any, failed bool
	var stuck int
	ignored := l.s.Ignored()
	for _, runs := range l.s.Runs() {
		any = any || len(runs) > 0
		waits := provider.StuckRuns(runs, l.now())
		stuck += len(waits)
		active = active || slices.ContainsFunc(runs, func(r wire.CIRun) bool {
			return r.Status != "completed" && !slices.ContainsFunc(waits, func(s provider.StuckRun) bool { return s.Run.ID == r.ID })
		})
		failed = failed || len(ci.Failing(runs, ignored)) > 0
	}
	out := wire.StatusLight{State: "none", Badge: "none"}
	words := []string{"No runs"}
	switch {
	case active:
		out.State, out.Badge, out.Pulse, words[0] = "running", "hourglass", true, "Run in progress"
	case failed:
		out.State, out.Badge, words[0] = "failed", "cross", "Run failed"
	case any:
		out.State, out.Badge, words[0] = "passing", "check", "All runs passing"
	}
	say := func(n int, one, many string) {
		switch {
		case n == 1:
			words = append(words, "1 "+one)
		case n > 1:
			words = append(words, fmt.Sprintf("%d %s", n, many))
		}
	}
	count := map[wire.NeedsKind]int{}
	for _, r := range list.Rows {
		count[r.Kind]++
	}
	sessions := count[wire.NeedsInput] + count[wire.NeedsStuck]
	questions := count[wire.NeedsQuestion] + count[wire.NeedsPermission]
	runbooks := count[wire.NeedsGate] + count[wire.NeedsStepEnded] + count[wire.NeedsRoundLimit]
	reviews, limited := count[wire.NeedsReview], count[wire.NeedsUsageLimit]
	if count[wire.NeedsRunsStuck] == 0 {
		stuck = 0 // no stuck run, or the user snoozed the row
	}
	var waiting, stalled int
	for _, r := range l.s.Tests(ctx) {
		switch {
		case r.Stalled():
			stalled++
		case r.State == wire.VerifyQueued && l.now().Sub(r.QueuedAt) > testWait:
			waiting++
		}
	}
	problems := l.s.Problem()
	say(stuck, "run stuck", "runs stuck")
	say(sessions, "session waits", "sessions wait")
	say(questions, "question", "questions")
	say(runbooks, "runbook waits", "runbooks wait")
	say(reviews, "review to do", "reviews to do")
	say(problems, "problem", "problems")
	say(waiting, "test waits > 2 min", "tests wait > 2 min")
	say(stalled, "test stalled", "tests stalled")
	say(limited, "session limited", "sessions limited")
	out.Dot = sessions+questions+runbooks+reviews+stuck+stalled+limited > 0 || l.s.Unread() > 0
	out.Problem, out.VerifyWait = problems > 0, waiting > 0

	// The worst window that no acknowledge holds shows from High.
	var worst wire.AgentAccount
	var level wire.AgentLimitLevel
	page := l.s.Limits()
	for _, a := range page.Accounts {
		if open := agentaccount.OpenLevel(a, page.Acks); open.Rank() >= wire.AgentLevelHigh.Rank() && open.Rank() > level.Rank() {
			worst, level = a, open
		}
	}
	if level != "" {
		out.Limit = string(level)
		words = append(words, string(worst.Harness)+" "+string(level))
	}
	out.Label = strings.Join(words, " · ")
	out.Shots = l.s.Shots()
	return out
}

// Update sends the light to each screen when it changed (notices.Desk.After).
func (l *Light) Update(ctx context.Context, list wire.NeedsList) {
	light := l.Read(ctx, list)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last != nil && *l.last == light {
		return
	}
	l.last = &light
	for _, s := range l.srv.Screens() {
		if !s.Stream {
			l.srv.SendScreen(s.ID, wire.StatusLightFrame{Type: wire.FrameStatusLight, Light: light})
		}
	}
}

// Screen gives a client the light that the other ones have (server.NotifyClients.OnScreen).
func (l *Light) Screen(s notify.Screen) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last != nil && !s.Stream {
		l.srv.SendScreen(s.ID, wire.StatusLightFrame{Type: wire.FrameStatusLight, Light: *l.last})
	}
}

// Routes gives GET /v1/status-light. wrap sends the call of a member to the home.
func (l *Light) Routes(wrap func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	return []server.Route{{Pattern: "GET /v1/status-light", Access: server.Member, Handle: wrap(func(w http.ResponseWriter, r *http.Request) {
		server.WriteJSON(w, http.StatusOK, l.Read(r.Context(), l.s.Needs(r.Context())))
	})}}
}
