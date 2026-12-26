package needs_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/notify/needs"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

var now = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

// world is the loaded work of one case.
type world struct {
	questions []needs.Question
	runbooks  []wire.RunbookRun
	sessions  []wire.DaemonSession
	statuses  []aijobs.Record
	ai        bool
	items     map[string]needs.Item
	parents   []needs.Parent
	repos     []needs.Repo
	ignored   map[string]wire.IgnoredFailure
	mentions  []needs.Mention
	decided   bool
}

func book(t *testing.T, w *world, clock *time.Time) *needs.Book {
	t.Helper()
	log, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), webserver.RecordShapes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return needs.NewBook(needs.Sources{Machine: "mbp",
		Questions: func(context.Context) []needs.Question { return w.questions },
		Runbooks:  func(context.Context) []wire.RunbookRun { return w.runbooks },
		Sessions:  func(context.Context) []wire.DaemonSession { return w.sessions },
		KeyOf:     func(s wire.DaemonSession) string { return s.Key },
		Statuses:  func() []aijobs.Record { return w.statuses },
		Decided:   func(context.Context, aijobs.Record) bool { return w.decided },
		AIReads:   func() bool { return w.ai },
		Item:      func(key string) (needs.Item, bool) { i, ok := w.items[key]; return i, ok },
		Parents:   func() []needs.Parent { return w.parents },
		Repos:     func() []needs.Repo { return w.repos },
		Ignored:   func() map[string]wire.IgnoredFailure { return w.ignored },
		User:      func() string { return "me" },
		Mentions:  func() []needs.Mention { return w.mentions },
		Snoozes:   fleet.NewCollection[wire.Snooze](log, "snoozes", func() string { return "mbp" }),
	}, func() time.Time { return *clock })
}

// lines gives "kind key: reason [button, button]" for each row.
func lines(l wire.NeedsList) (out []string) {
	for _, r := range l.Rows {
		var acts []string
		for _, a := range r.Acts {
			acts = append(acts, a.Label)
		}
		line := string(r.Kind) + " " + r.Key + ": " + r.Reason + " [" + strings.Join(acts, ", ") + "]"
		if r.Detail != "" {
			line += " (" + r.Detail + ")"
		}
		if r.Watched {
			line += " watched"
		}
		out = append(out, line)
	}
	return out
}

func session(key string, state wire.SessionPhase, message string) wire.DaemonSession {
	return wire.DaemonSession{ID: "s-" + key, Machine: "mbp", Key: key, State: state, LastMessage: message, StateSince: ago(time.Hour)}
}

// record is a status of the last message "m" of a session: its hash is that of the app.
func record(key, state, headline string, steps ...aijobs.Step) aijobs.Record {
	return aijobs.Record{ID: "r-" + key, Key: key, Handled: "open", Phase: "working", At: ago(time.Minute), Message: "af63e04c8601f358",
		Reply: aijobs.Reply{State: state, Headline: headline, NeedsYou: steps}}
}

func run(key string, state wire.RunState, step wire.StepState, note string) wire.RunbookRun {
	ended := ago(2 * time.Hour)
	return wire.RunbookRun{ID: "run-" + key, Item: wire.ItemRef{Key: key}, Machine: "mbp", State: state, Current: "ship", Updated: ago(time.Hour),
		Runbook: wire.Runbook{Steps: []wire.RunbookStep{{ID: "plan", Name: "Plan"}, {ID: "ship", Name: "Ship"}, {ID: "check", Name: "Check", Review: &wire.Review{Rounds: 2}}}},
		Steps: []wire.StepRun{{Step: "plan", Round: 1, State: wire.StepPass, Note: "spec is done", Ended: &ended},
			{Step: "ship", Round: 2, State: step, Note: note}}}
}

func failure(n int, workflow, branch string) wire.CIRun {
	return wire.CIRun{ID: workflow + branch, WorkflowName: workflow, Number: n, HeadBranch: branch, Status: "completed", Conclusion: "failure",
		URL: "https://ci/" + workflow + branch, UpdatedAt: ago(time.Duration(n) * time.Minute).Format(time.RFC3339)}
}

func pull(n int, author, head string, draft bool) provider.ChangeRequest {
	return provider.ChangeRequest{Number: n, Title: "Fix it", Author: provider.ChangeAuthor{Login: author}, HeadRefName: head,
		URL: "https://host/pr", IsDraft: draft, CreatedAt: ago(time.Hour).Format(time.RFC3339)}
}

func TestList(t *testing.T) {
	queued := func(n int, workflow string, age time.Duration) wire.CIRun {
		return wire.CIRun{ID: workflow + "q", WorkflowName: workflow, Number: n, HeadBranch: "main", Status: "queued",
			CreatedAt: ago(age).Format(time.RFC3339)}
	}
	linked := func(r wire.CIRun) string { return map[string]string{"test": "A-9"}[r.WorkflowName] }
	limit := func(resume wire.LimitResume) *wire.SessionLimit { return &wire.SessionLimit{Resume: resume, Cap: 3} }
	limited := func(key string, resume wire.LimitResume) wire.DaemonSession {
		s := session(key, wire.PhaseLimited, "")
		s.Limit = limit(resume)
		return s
	}
	overseen := func(key string) wire.DaemonSession {
		s := session(key, wire.PhaseWaiting, "go on?")
		s.Overseer = "conductor"
		return s
	}
	away := session("A-4", wire.PhaseWaiting, "Which one?\nA or B")
	away.Machine = "mini"
	cases := []struct {
		name string
		w    world
		want []string
	}{
		{name: "questions and permissions, with the step of a run", w: world{
			questions: []needs.Question{{ID: "daemon:mbp:1", Key: "A-1", Text: "Which port?", At: ago(time.Hour), Machine: "mbp"},
				{ID: "daemon:mini:2", Text: "rm -rf build", Permission: true, At: ago(time.Hour), Machine: "mini"}},
			runbooks: []wire.RunbookRun{run("A-1", wire.RunRunning, wire.StepAsks, "")},
			sessions: []wire.DaemonSession{session("A-1", wire.PhaseWaiting, "Which port?")},
		}, want: []string{"question A-1: Ship · round 2: Which port? [Answer]", "permission Session: Allow rm -rf build [Answer] (mini)"}},
		{name: "a session that needs input, not the worker of a conductor", w: world{
			sessions: []wire.DaemonSession{overseen("A-2"), away, session("A-5", wire.PhaseWaiting, ""), session("enhance:x", wire.PhaseWaiting, "")},
		}, want: []string{"needsInput A-4: Asks: Which one? A or B [Reply] (mini)", "needsInput A-5: Waits for your input [Reply]"}},
		{name: "runbook runs", w: world{runbooks: []wire.RunbookRun{
			run("A-1", wire.RunGate, wire.StepWaits, ""),
			func() wire.RunbookRun {
				r := run("A-2", wire.RunPaused, wire.StepGaps, "two tests")
				r.Current, r.Steps[1].Step = "check", "check"
				return r
			}(),
			run("A-3", wire.RunPaused, wire.StepEnded, ""),
			run("A-4", wire.RunPaused, wire.StepBlocked, "no token"),
			run("A-5", wire.RunPaused, wire.StepFailed, ""),
			run("A-6", wire.RunRunning, wire.StepWorking, ""),
		}}, want: []string{"gate A-1: Approve to start Ship · Plan passed: “spec is done” [Approve]",
			"stepEnded A-3: Ship: step ended with no result · the session ended [Mark done, Retry step]",
			"stepEnded A-4: Ship is blocked · no token [Retry step]",
			"stepEnded A-5: Ship: step ended with no result · the session ended [Retry step, Skip step]",
			"roundLimit A-2: Check: review still finds gaps · the fix round limit is 2. “two tests” [One more round, Mark pass]"}},
		{name: "usage limits that need a hand", w: world{sessions: []wire.DaemonSession{
			limited("A-1", wire.LimitPlanned), limited("A-2", wire.LimitUnknownReset), limited("A-3", wire.LimitOff), limited("A-4", wire.LimitStopped),
		}}, want: []string{"usageLimit A-2: Limited · reset time unknown · resume by hand [Resume now]",
			"usageLimit A-3: Limited · auto-resume off [Resume now]", "usageLimit A-4: Limited · stopped after 3 tries [Resume now]"}},
		{name: "results of the status job", w: world{ai: true,
			sessions: []wire.DaemonSession{session("A-1", wire.PhaseDone, "m"), session("A-2", wire.PhaseDone, "m"),
				session("A-3", wire.PhaseDone, "m"), session("A-4", wire.PhaseDone, "m"), session("A-5", wire.PhaseDone, "new")},
			statuses: []aijobs.Record{record("A-1", "stuck", ""), record("A-2", "unfinished", "The tests fail."), record("A-3", "done", ""),
				record("A-4", "blocked", "", aijobs.Step{Kind: "secret"}, aijobs.Step{Kind: "secret"}), record("A-5", "done", "")},
		}, want: []string{"blocked A-4: 2 secrets [Checklist]",
			"stuck A-1: Looks stuck [Send nudge, Hold, Blocked on you]",
			"notFinished A-2: The tests fail. [Ask the agent, Hold, Blocked on you]",
			"done A-3: Looks done [Approve, Hold, Blocked on you]"}},
		{name: "a decision of a person hides the result", w: world{ai: true, decided: true,
			sessions: []wire.DaemonSession{session("A-1", wire.PhaseDone, "m")}, statuses: []aijobs.Record{record("A-1", "stuck", "")},
		}},
		{name: "with no AI, the last message gives the steps", w: world{
			items: map[string]needs.Item{"A-1": {Status: provider.StatusProgress}, "A-2": {Status: provider.StatusDone}, "A-3": {}},
			sessions: []wire.DaemonSession{
				session("A-1", wire.PhaseDone, "Done.\n\nI can't do the check:\n- a capture on 2 displays\n- a **send** to Orca"),
				session("A-2", wire.PhaseDone, "The token is not set."),
				session("A-3", wire.PhaseDone, "Released v2. If you want, I can add a test."),
				session("A-4", wire.PhaseDone, "All is ready. You need to approve the deploy. Then it ships."),
			},
		}, want: []string{"blocked A-1: 2 manual checks [Checklist]", "blocked A-4: You need to approve the deploy [Checklist]"}},
		{name: "done items with open sub-items of the last week", w: world{parents: []needs.Parent{
			{Key: "A-1", Title: "Big", Open: 2, At: ago(time.Hour)}, {Key: "A-2", Open: 1, At: ago(8 * 24 * time.Hour)},
		}}, want: []string{"openSubItems A-1: Done with 2 open sub-items · Big [Close sub-items]"}},
		{name: "failed runs of a default branch or an own branch, watched last", w: world{
			sessions: []wire.DaemonSession{session("A-9", wire.PhaseWorking, "")},
			repos: []needs.Repo{{Path: "o/app", ItemOf: linked, PRs: []provider.ChangeRequest{pull(3, "me", "mine", true), pull(4, "you", "theirs", true)},
				Runs: []wire.CIRun{failure(1, "test", "main"), failure(2, "build", "mine"), failure(3, "lint", "theirs"),
					failure(4, "docs", "main"), failure(5, "pages", "main")}}},
			ignored: map[string]wire.IgnoredFailure{"https://ci/docsmain#1": {}},
		}, want: []string{"runFailed app #2: build #2 failed · mine [Re-run failed]", "runFailed app #5: pages #5 failed · main [Re-run failed]",
			"runFailed A-9: test #1 failed · main [Re-run failed] watched"}},
		{name: "stuck runs in one row", w: world{repos: []needs.Repo{{Path: "o/ui", ItemOf: linked, Runs: []wire.CIRun{
			queued(135, "release", 15*time.Hour), queued(9, "nightly", 3*time.Hour)}}}},
			want: []string{"runsStuck ui: 2 runs are stuck [Open runs] (ui · release #135 · queued 15 h · 1 more)"}},
		{name: "reviews of other people and mentions", w: world{
			repos: []needs.Repo{{Path: "o/app", ItemOf: linked, PRs: []provider.ChangeRequest{pull(1, "you", "x", false), pull(2, "me", "y", false),
				pull(3, "you", "z", true)}}},
			mentions: []needs.Mention{{Key: "A-1", Title: "Look", At: ago(time.Hour)}, {Key: "A-2", At: ago(4 * 24 * time.Hour)}},
		}, want: []string{"review app #1: Review: Fix it [Open PR]", "mention A-1: Mentions you: Look [Open item]"}},
		{name: "one row for each key: the most urgent", w: world{
			questions: []needs.Question{{ID: "q", Key: "A-1", Text: "Why?", At: ago(time.Hour), Machine: "mbp"}},
			sessions:  []wire.DaemonSession{session("A-1", wire.PhaseWaiting, "Why?")},
			mentions:  []needs.Mention{{Key: "A-1", At: now}},
		}, want: []string{"question A-1: Why? [Answer]"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clock := now
			if got := lines(book(t, &c.w, &clock).List(context.Background())); !slices.Equal(got, c.want) {
				t.Fatalf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestCountsAndButtons(t *testing.T) {
	away := run("A-1", wire.RunPaused, wire.StepEnded, "")
	away.Machine = "mini"
	w := world{runbooks: []wire.RunbookRun{away}, items: map[string]needs.Item{"A-1": {Title: "One"}},
		sessions: []wire.DaemonSession{session("B-1", wire.PhaseWorking, ""), session("B-2", wire.PhaseStarting, "")}}
	clock := now
	got := book(t, &w, &clock).List(context.Background())
	if got.Working != 2 || got.Waiting != 1 || len(got.Rows) != 1 {
		t.Fatalf("list = %+v", got)
	}
	r := got.Rows[0]
	if r.Title != "One" || r.Page != "item/A-1/runbook" || r.Acts[0].Path != "/v1/runbook-runs/run-A-1/steps/ship/done?machine=mini" ||
		r.Acts[1].Path != "/v1/actions/runbook.retry" {
		t.Fatalf("row = %+v", r)
	}
}

func TestSnooze(t *testing.T) {
	w := world{mentions: []needs.Mention{{Key: "A-1", Title: "Look", At: ago(time.Hour)}}}
	clock := now
	b := book(t, &w, &clock)
	rows := func() int { return len(b.List(context.Background()).Rows) }
	if err := b.Snooze("A-1", time.Hour); err == nil {
		t.Fatal("a snooze with no row id passed")
	}
	id := b.List(context.Background()).Rows[0].ID
	if err := b.Snooze(id, 0); err != nil {
		t.Fatal(err)
	}
	if rows() != 0 {
		t.Fatal("the row shows after a snooze")
	}
	w.mentions[0].At = now
	if rows() != 1 {
		t.Fatal("a new event does not show")
	}
	w.mentions[0].At, clock = ago(time.Hour), now.Add(25*time.Hour)
	if rows() != 1 {
		t.Fatal("the row does not show after one day")
	}
}
