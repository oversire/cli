package light_test

import (
	"context"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/notify/light"
	"github.com/oversire/cli/internal/tracker/work"
)

type screens struct{ frames []light.StatusLight }

// Screens gives a shim and a page of /v1/stream, which takes no light.
func (s *screens) Screens() []notify.Screen { return []notify.Screen{{ID: 1}, {ID: 2, Stream: true}} }

func (s *screens) SendScreen(_ uint64, msg any) bool {
	s.frames = append(s.frames, msg.(light.StatusLightFrame).Light)
	return true
}

var now = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func run(id, status, conclusion string) checks.CIRun {
	return checks.CIRun{ID: id, WorkflowName: "w" + id, Status: status, Conclusion: conclusion, CreatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)}
}

func TestStatusLight(t *testing.T) {
	rows := func(kinds ...work.NeedsKind) (out []work.NeedsRow) {
		for _, k := range kinds {
			out = append(out, work.NeedsRow{Kind: k})
		}
		return out
	}
	reached := agent.AgentAccount{ID: "claude:a", Harness: "claude", Level: agent.AgentLevelReached,
		Limits: &agent.AgentLimits{Windows: []agent.AgentLimitWindow{{Key: "5h", Level: agent.AgentLevelReached}}}}
	for _, tc := range []struct {
		name  string
		runs  []checks.CIRun
		rows  []work.NeedsRow
		tests []checks.VerifyRun
		sources
		want light.StatusLight
	}{
		{name: "nothing", want: light.StatusLight{State: "none", Badge: "none", Label: "No runs"}},
		{name: "passing", runs: []checks.CIRun{run("1", "completed", "success")},
			want: light.StatusLight{State: "passing", Badge: "check", Label: "All runs passing"}},
		{name: "failed", runs: []checks.CIRun{run("1", "completed", "failure")},
			want: light.StatusLight{State: "failed", Badge: "cross", Label: "Run failed"}},
		{name: "a run goes on", runs: []checks.CIRun{run("1", "in_progress", ""), run("2", "completed", "failure")},
			want: light.StatusLight{State: "running", Badge: "hourglass", Pulse: true, Label: "Run in progress"}},
		{name: "what waits", runs: []checks.CIRun{run("1", "queued", "")},
			rows: rows(work.NeedsRunsStuck, work.NeedsInput, work.NeedsQuestion, work.NeedsPermission, work.NeedsGate, work.NeedsReview, work.NeedsUsageLimit),
			tests: []checks.VerifyRun{{State: checks.VerifyQueued, QueuedAt: now.Add(-3 * time.Minute)},
				{State: checks.VerifyRunning, Stall: &checks.VerifyStall{}}},
			sources: sources{problems: 2, accounts: []agent.AgentAccount{reached}},
			want: light.StatusLight{State: "passing", Badge: "check", Dot: true, Problem: true, VerifyWait: true, Limit: "reached",
				Label: "All runs passing · 1 run stuck · 1 session waits · 2 questions · 1 runbook waits · 1 review to do · 2 problems · " +
					"1 test waits > 2 min · 1 test stalled · 1 session limited · claude reached"}},
		{name: "a snoozed stuck row", runs: []checks.CIRun{run("1", "queued", "")},
			want: light.StatusLight{State: "passing", Badge: "check", Label: "All runs passing"}},
		{name: "unread items", sources: sources{unread: 3}, want: light.StatusLight{State: "none", Badge: "none", Dot: true, Label: "No runs"}},
		{name: "waiting screenshots", sources: sources{shots: 2}, want: light.StatusLight{State: "none", Badge: "none", Shots: 2, Label: "No runs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &screens{}
			l := light.NewLight(light.Sources{
				Needs:   func(context.Context) work.NeedsList { return work.NeedsList{Rows: tc.rows} },
				Runs:    func() map[string][]checks.CIRun { return map[string][]checks.CIRun{"o/r": tc.runs} },
				Ignored: func() map[string]checks.IgnoredFailure { return nil },
				Tests:   func(context.Context) []checks.VerifyRun { return tc.tests },
				Limits:  func() agent.AgentAccountsPage { return agent.AgentAccountsPage{Accounts: tc.accounts} },
				Problem: func() int { return tc.problems },
				Unread:  func() int { return tc.unread },
				Shots:   func() int { return tc.shots },
			}, srv, func() time.Time { return now })
			list := work.NeedsList{Rows: tc.rows}
			// A screen gets the light at each change, and a new screen gets the last one.
			l.Screen(notify.Screen{ID: 1})
			l.Screen(notify.Screen{ID: 2, Stream: true})
			l.Update(context.Background(), list)
			l.Update(context.Background(), list)
			l.Screen(notify.Screen{ID: 1})
			l.Screen(notify.Screen{ID: 2, Stream: true})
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
	accounts         []agent.AgentAccount
}
