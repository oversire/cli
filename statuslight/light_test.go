package statuslight_test

import (
	"context"
	"testing"
	"time"

	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/statuslight"
	"github.com/oversire/cli/wire"
)

type screens struct{ frames []wire.StatusLight }

// Screens gives a shim and a page of /v1/stream, which takes no light.
func (s *screens) Screens() []notify.Screen { return []notify.Screen{{ID: 1}, {ID: 2, Stream: true}} }

func (s *screens) SendScreen(_ uint64, msg any) bool {
	s.frames = append(s.frames, msg.(wire.StatusLightFrame).Light)
	return true
}

var now = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func run(id, status, conclusion string) wire.CIRun {
	return wire.CIRun{ID: id, WorkflowName: "w" + id, Status: status, Conclusion: conclusion, CreatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)}
}

func TestStatusLight(t *testing.T) {
	rows := func(kinds ...wire.NeedsKind) (out []wire.NeedsRow) {
		for _, k := range kinds {
			out = append(out, wire.NeedsRow{Kind: k})
		}
		return out
	}
	reached := wire.AgentAccount{ID: "claude:a", Harness: "claude", Level: wire.AgentLevelReached,
		Limits: &wire.AgentLimits{Windows: []wire.AgentLimitWindow{{Key: "5h", Level: wire.AgentLevelReached}}}}
	for _, tc := range []struct {
		name  string
		runs  []wire.CIRun
		rows  []wire.NeedsRow
		tests []wire.VerifyRun
		sources
		want wire.StatusLight
	}{
		{name: "nothing", want: wire.StatusLight{State: "none", Badge: "none", Label: "No runs"}},
		{name: "passing", runs: []wire.CIRun{run("1", "completed", "success")},
			want: wire.StatusLight{State: "passing", Badge: "check", Label: "All runs passing"}},
		{name: "failed", runs: []wire.CIRun{run("1", "completed", "failure")},
			want: wire.StatusLight{State: "failed", Badge: "cross", Label: "Run failed"}},
		{name: "a run goes on", runs: []wire.CIRun{run("1", "in_progress", ""), run("2", "completed", "failure")},
			want: wire.StatusLight{State: "running", Badge: "hourglass", Pulse: true, Label: "Run in progress"}},
		{name: "what waits", runs: []wire.CIRun{run("1", "queued", "")},
			rows: rows(wire.NeedsRunsStuck, wire.NeedsInput, wire.NeedsQuestion, wire.NeedsPermission, wire.NeedsGate, wire.NeedsReview, wire.NeedsUsageLimit),
			tests: []wire.VerifyRun{{State: wire.VerifyQueued, QueuedAt: now.Add(-3 * time.Minute)},
				{State: wire.VerifyRunning, Stall: &wire.VerifyStall{}}},
			sources: sources{problems: 2, accounts: []wire.AgentAccount{reached}},
			want: wire.StatusLight{State: "passing", Badge: "check", Dot: true, Problem: true, VerifyWait: true, Limit: "reached",
				Label: "All runs passing · 1 run stuck · 1 session waits · 2 questions · 1 runbook waits · 1 review to do · 2 problems · " +
					"1 test waits > 2 min · 1 test stalled · 1 session limited · claude reached"}},
		{name: "a snoozed stuck row", runs: []wire.CIRun{run("1", "queued", "")},
			want: wire.StatusLight{State: "passing", Badge: "check", Label: "All runs passing"}},
		{name: "unread items", sources: sources{unread: 3}, want: wire.StatusLight{State: "none", Badge: "none", Dot: true, Label: "No runs"}},
		{name: "waiting screenshots", sources: sources{shots: 2}, want: wire.StatusLight{State: "none", Badge: "none", Shots: 2, Label: "No runs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &screens{}
			light := statuslight.NewLight(statuslight.Sources{
				Needs:   func(context.Context) wire.NeedsList { return wire.NeedsList{Rows: tc.rows} },
				Runs:    func() map[string][]wire.CIRun { return map[string][]wire.CIRun{"o/r": tc.runs} },
				Ignored: func() map[string]wire.IgnoredFailure { return nil },
				Tests:   func(context.Context) []wire.VerifyRun { return tc.tests },
				Limits:  func() wire.AgentAccountsPage { return wire.AgentAccountsPage{Accounts: tc.accounts} },
				Problem: func() int { return tc.problems },
				Unread:  func() int { return tc.unread },
				Shots:   func() int { return tc.shots },
			}, srv, func() time.Time { return now })
			list := wire.NeedsList{Rows: tc.rows}
			// A screen gets the light at each change, and a new screen gets the last one.
			light.Screen(notify.Screen{ID: 1})
			light.Screen(notify.Screen{ID: 2, Stream: true})
			light.Update(context.Background(), list)
			light.Update(context.Background(), list)
			light.Screen(notify.Screen{ID: 1})
			light.Screen(notify.Screen{ID: 2, Stream: true})
			if len(srv.frames) != 2 || srv.frames[0] != tc.want || srv.frames[1] != tc.want {
				t.Fatalf("got %+v", srv.frames)
			}
		})
	}
}

// sources are the other reads of a row.
type sources struct {
	problems, unread int
	shots            int
	accounts         []wire.AgentAccount
}
