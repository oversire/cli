package popover_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/notify/notices"
	"github.com/oversire/cli/internal/notify/popover"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

var now = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }

// text gives the parts of a tab that a person reads: "title", then "section: row | row".
func text(t popover.PopoverTab) []string {
	out := []string{t.Title}
	for _, s := range t.Sections {
		rows := []string{}
		for _, r := range s.Rows {
			parts := slices.DeleteFunc([]string{r.Chip, r.Title, r.Detail, r.Note}, func(p string) bool { return p == "" })
			for _, b := range r.Buttons {
				parts = append(parts, "["+b.Label+"]")
			}
			rows = append(rows, strings.Join(parts, " · "))
		}
		if len(rows) == 0 {
			rows = []string{s.Empty}
		}
		more := ""
		if s.More != nil {
			more = " > " + s.More.Label
		}
		out = append(out, s.Title+": "+strings.Join(rows, " | ")+more)
	}
	return out
}

type data struct {
	rows     []work.NeedsRow
	runs     []checks.CIRun
	sessions []session.DaemonSession
	projects []work.Snap
	lanes    []queue.QueueLane
	plans    int
	accounts agent.AgentAccountsPage
	pace     pace.PacePage
}

func TestPopover(t *testing.T) {
	snap := work.Snap{ProjectSnapshot: source.ProjectSnapshot{Me: "me", TrackerRead: source.TrackerRead{
		StatusOptions: []source.StatusOption{{ID: "1", Name: "Todo", Group: "unstarted"}, {ID: "2", Name: "Done", Group: "completed"}},
		Items: []source.Item{
			{ID: "a", Key: "A-1", Title: "First", StatusOptionID: "1", Assignees: []string{"me"}, ActivityAt: now},
			{ID: "b", Key: "A-2", Title: "Closed", StatusOptionID: "2", Author: "me"},
			{ID: "c", Key: "A-3", Title: "Part", StatusOptionID: "1", Author: "me", ParentID: "a"},
			{ID: "d", Key: "A-4", Title: "Theirs", StatusOptionID: "1", Author: "you"},
		},
		Intake: []source.IntakeItem{{}, {}},
	}}}
	reached := agent.AgentAccount{ID: "claude:a", Harness: "claude", Plan: "Max", Machines: []string{"mbp"}, Level: agent.AgentLevelReached,
		Limits: &agent.AgentLimits{Windows: []agent.AgentLimitWindow{{Key: "5h", Minutes: 300, UsedPercent: 100, Level: agent.AgentLevelReached}}}}
	full := data{
		rows: []work.NeedsRow{{Kind: work.NeedsInput, Key: "A-1", Title: "First", Reason: "Waits for you", At: now, Page: "session/s-1",
			Acts: []work.NeedsAct{{Label: "Resume", Path: "/v1/sessions/s-1/resume"}}}},
		runs: []checks.CIRun{
			{ID: "3", Number: 3, WorkflowName: "Test", Status: "in_progress", HeadBranch: "main", CreatedAt: ago(time.Minute), UpdatedAt: ago(0)},
			{ID: "2", Number: 2, WorkflowName: "Lint", Status: "queued", HeadBranch: "main", CreatedAt: ago(2 * time.Hour), UpdatedAt: ago(2 * time.Hour)},
			{ID: "1", Number: 1, WorkflowName: "Test", Status: "completed", Conclusion: "success", HeadBranch: "main",
				CreatedAt: ago(3 * time.Hour), UpdatedAt: ago(3*time.Hour - 90*time.Second)},
		},
		sessions: []session.DaemonSession{
			{ID: "s-2", Harness: "codex", Cwd: "/code/app", State: session.PhaseWorking, Auto: &session.SessionAuto{Allowed: 4, Answered: 1}},
			{ID: "s-1", Harness: "claude", State: session.PhaseWaiting, LastMessage: "Which port?\nMore."},
			{ID: "s-3", State: session.PhaseFailed},
		},
		projects: []work.Snap{snap},
		lanes:    []queue.QueueLane{{Identifier: "A", Entries: []queue.QueueEntry{{Key: "A-4", Title: "Theirs", Condition: "after A-1"}}}},
		plans:    2,
		accounts: agent.AgentAccountsPage{Accounts: []agent.AgentAccount{reached, {ID: "codex:b", Harness: "codex"}}},
		pace:     pace.PacePage{Settings: pace.PaceSettings{On: true, Reserve: pace.PaceReserve{FiveHour: 20}}},
	}
	for _, tc := range []struct {
		name string
		in   data
		want [][]string
	}{
		{"empty", data{}, [][]string{
			{"Now", "Needs you: Nothing waits for you.", "Running: No run is in progress.", "Sessions: No session works now. > All worktrees"},
			{"Runs", "Stuck: ", "Latest run of each workflow: No runs. > All runs"},
			{"Work", "My items: Loading projects… > All my items", "Queue next: The queue is empty.", "Intake: Intake · No item waits for triage."},
			{"Limits", ": No agent account yet.", ": Pacing off"},
		}},
		{"full", full, [][]string{
			{"Now 1", "Needs you: A-1 · First · Waits for you · [Resume] · [Reply]",
				"Running: Test #3 · o/r · main · A-1 · now",
				"Sessions: First · A-1 · Waits · Which port? | app · Works · ✓ 4 · 1 answered · [Keep going on] > All worktrees"},
			{"Runs", "Stuck: Stuck · Lint #2 · o/r · main · queued 120 min · [Cancel run] · [Ignore]",
				"Latest run of each workflow: Test #3 · o/r · main · A-1 · now | Stuck · Lint #2 · o/r · main · A-1 · 2 h ago > All runs"},
			{"Work", "My items: First · A-1 · Todo > All my items", "Queue next: A-4 Theirs · A · after A-1", ": Plan: 2 suggestions",
				"Intake: Intake · 2 items wait for triage."},
			{"Limits ■", ": Claude · Max · mbp · [Acknowledge] | No numbers · Codex", ": Pacing on · keep 20% for you"},
		}},
	} {
		var calls []string
		srv := webserver.NewServer(config.ServeConfig{}, nil, nil, nil, nil, nil)
		record := func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			calls = append(calls, r.Method+" "+r.URL.Path+" "+string(body))
		}
		for _, p := range []string{"POST /v1/actions/{id}", "POST /v1/sessions/{id}/resume", "PUT /v1/sessions/{id}/keep-going",
			"POST /v1/agent-accounts/ack"} {
			srv.Handle(webserver.Route{Pattern: p, Access: webserver.Member, Handle: record})
		}
		desk := notices.NewDesk(notices.Sources{}, webserver.NewNotifyClients(srv), func() time.Time { return now })
		pop := popover.NewBuilder(popover.Sources{
			Needs:  func(context.Context) work.NeedsList { return work.NeedsList{Rows: tc.in.rows} },
			Runs:   func() map[string][]checks.CIRun { return map[string][]checks.CIRun{"o/r": tc.in.runs} },
			ItemOf: func(string, checks.CIRun) string { return "A-1" },
			Sessions: func(context.Context) []session.DaemonSession {
				return slices.Clone(tc.in.sessions)
			},
			KeyOf: func(s session.DaemonSession) string {
				if s.ID == "s-1" {
					return "A-1"
				}
				return ""
			},
			Projects: func() []work.Snap { return tc.in.projects },
			Lanes:    func() []queue.QueueLane { return tc.in.lanes },
			Plans:    func() int { return tc.in.plans },
			Accounts: func() agent.AgentAccountsPage { return tc.in.accounts },
			Pace:     func() pace.PacePage { return tc.in.pace },
			Keep:     desk.Keep,
		}, func() time.Time { return now })
		page := pop.Read(context.Background(), webserver.Caller{Loopback: true}.Viewer())
		for i, want := range tc.want {
			if got := text(page.Tabs[i]); !slices.Equal(got, want) {
				t.Errorf("%s: tab %d:\n got %q\nwant %q", tc.name, i, got, want)
			}
		}
		if tc.name != "full" {
			continue
		}
		if r := page.Tabs[0].Sections[1].Rows[0]; r.Expected != 90 || r.Since == nil || r.Route != "run/o/r/3" {
			t.Errorf("running row: %+v", r)
		}
		// Each button of a row runs through the press of its notice id.
		by := webserver.Caller{Loopback: true}
		run := func(ctx context.Context, method, path string, body []byte) error {
			if status, out := srv.Do(ctx, by, method, path, body); status >= http.StatusMultipleChoices {
				return fmt.Errorf("%d %s", status, out)
			}
			return nil
		}
		for _, press := range [][2]string{{"need:A-1", "resume"}, {"need:A-1", "reply"}, {"session:s-2", "keep-going"}, {"stuck:2", "cancel"},
			{"stuck:2", "ignore"}, {"limit:claude:a", "acknowledge"}} {
			if err := desk.Press(context.Background(), by.Viewer(), run, press[0], notices.NoticePress{Button: press[1], Text: "go"}); err != nil {
				t.Errorf("press %v: %v", press, err)
			}
		}
		want := []string{
			`POST /v1/sessions/s-1/resume {}`,
			`POST /v1/actions/session.send {"args":{"key":"A-1","text":"go"}}`,
			`PUT /v1/sessions/s-2/keep-going {"on":true}`,
			`POST /v1/actions/ci.cancel {"args":{"repo":"o/r","run":"2"}}`,
			`POST /v1/actions/run.ignore {"args":{"on":true,"repo":"o/r","runId":"2"}}`,
			`POST /v1/agent-accounts/ack {"account":"claude:a","undo":false}`,
		}
		if !slices.Equal(calls, want) {
			t.Errorf("calls %q", calls)
		}
	}
}
