package needs_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/notify/needs"
	webserver "github.com/oversire/cli/internal/server"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

var now = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

// world is the loaded work of one case.
type world struct {
	questions []needs.Question
	runbooks  []runbook.RunbookRun
	sessions  []sessionbook.DaemonSession
	statuses  []aijobs.Record
	ai        bool
	items     map[string]needs.Item
	parents   []needs.Parent
	repos     []needs.Repo
	ignored   map[string]checks.IgnoredFailure
	mentions  []needs.Mention
	decided   bool
}

func book(t *testing.T, w *world, clock *time.Time) *needs.Book {
	t.Helper()
	log := fleettest.Records(t, t.TempDir(), webserver.RecordShapes(), nil)
	return needs.NewBook(needs.Sources{Machine: "mbp",
		Questions: func(context.Context) []needs.Question { return w.questions },
		Runbooks:  func(context.Context) []runbook.RunbookRun { return w.runbooks },
		Sessions:  func(context.Context) []sessionbook.DaemonSession { return w.sessions },
		KeyOf:     func(s sessionbook.DaemonSession) string { return s.Key },
		Statuses:  func() []aijobs.Record { return w.statuses },
		Decided:   func(context.Context, aijobs.Record) bool { return w.decided },
		AIReads:   func() bool { return w.ai },
		Item:      func(key string) (needs.Item, bool) { i, ok := w.items[key]; return i, ok },
		Parents:   func() []needs.Parent { return w.parents },
		Repos:     func() []needs.Repo { return w.repos },
		Ignored:   func() map[string]checks.IgnoredFailure { return w.ignored },
		User:      func() string { return "me" },
		Mentions:  func() []needs.Mention { return w.mentions },
		Snoozes:   fleet.NewCollection[work.Snooze](log, "snoozes", func() string { return "mbp" }),
	}, func() time.Time { return *clock })
}

// lines gives "kind key: reason [button, button]" for each row.
func lines(l work.NeedsList) (out []string) {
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

func session(key string, state sessionbook.SessionPhase, message string) sessionbook.DaemonSession {
	return sessionbook.DaemonSession{ID: "s-" + key, Machine: "mbp", Key: key, State: state, LastMessage: message, StateSince: ago(time.Hour)}
}

// record is a status of the last message "m" of a session: its hash is that of the app.
func record(key, state, headline string, steps ...aijobs.Step) aijobs.Record {
	return aijobs.Record{ID: "r-" + key, Key: key, Handled: "open", Phase: "working", At: ago(time.Minute), Message: "af63e04c8601f358",
		Reply: aijobs.Reply{State: state, Headline: headline, NeedsYou: steps}}
}

func run(key string, state runbook.RunState, step runbook.StepState, note string) runbook.RunbookRun {
	ended := ago(2 * time.Hour)
	return runbook.RunbookRun{ID: "run-" + key, Item: sessionbook.ItemRef{Key: key}, Machine: "mbp", State: state, Current: "ship", Updated: ago(time.Hour),
		Runbook: settings.Runbook{Steps: []settings.RunbookStep{{ID: "plan", Name: "Plan"}, {ID: "ship", Name: "Ship"}, {ID: "check", Name: "Check", Review: &settings.Review{Rounds: 2}}}},
		Steps: []runbook.StepRun{{Step: "plan", Round: 1, State: runbook.StepPass, Note: "spec is done", Ended: &ended},
			{Step: "ship", Round: 2, State: step, Note: note}}}
}

func failure(n int, workflow, branch string) checks.CIRun {
	return checks.CIRun{ID: workflow + branch, WorkflowName: workflow, Number: n, HeadBranch: branch, Status: "completed", Conclusion: "failure",
		URL: "https://ci/" + workflow + branch, UpdatedAt: ago(time.Duration(n) * time.Minute).Format(time.RFC3339)}
}

func pull(n int, author, head string, draft bool) code.ChangeRequest {
	return code.ChangeRequest{Number: n, Title: "Fix it", Author: code.ChangeAuthor{Login: author}, HeadRefName: head,
		URL: "https://host/pr", IsDraft: draft, CreatedAt: ago(time.Hour).Format(time.RFC3339)}
}

func TestList(t *testing.T) {
	queued := func(n int, workflow string, age time.Duration) checks.CIRun {
		return checks.CIRun{ID: workflow + "q", WorkflowName: workflow, Number: n, HeadBranch: "main", Status: "queued",
			CreatedAt: ago(age).Format(time.RFC3339)}
	}
	linked := func(r checks.CIRun) string { return map[string]string{"test": "A-9"}[r.WorkflowName] }
	limit := func(resume sessionbook.LimitResume) *sessionbook.SessionLimit {
		return &sessionbook.SessionLimit{Resume: resume, Cap: 3}
	}
	limited := func(key string, resume sessionbook.LimitResume) sessionbook.DaemonSession {
		s := session(key, sessionbook.PhaseLimited, "")
		s.Limit = limit(resume)
		return s
	}
	overseen := func(key string) sessionbook.DaemonSession {
		s := session(key, sessionbook.PhaseWaiting, "go on?")
		s.Overseer = "conductor"
		return s
	}
	away := session("A-4", sessionbook.PhaseWaiting, "Which one?\nA or B")
	away.Machine = "mini"
	cases := []struct {
		name string
		w    world
		want []string
	}{
		{name: "questions and permissions, with the step of a run", w: world{
			questions: []needs.Question{{ID: "daemon:mbp:1", Key: "A-1", Text: "Which port?", At: ago(time.Hour), Machine: "mbp"},
				{ID: "daemon:mini:2", Text: "rm -rf build", Permission: true, At: ago(time.Hour), Machine: "mini"}},
			runbooks: []runbook.RunbookRun{run("A-1", runbook.RunRunning, runbook.StepAsks, "")},
			sessions: []sessionbook.DaemonSession{session("A-1", sessionbook.PhaseWaiting, "Which port?")},
		}, want: []string{"question A-1: Ship · round 2: Which port? [Answer]", "permission Session: Allow rm -rf build [Answer] (mini)"}},
		{name: "two questions with no item in one folder", w: world{questions: []needs.Question{
			{ID: "daemon:mbp:1", Text: "Push?", Folder: "sling", Name: "Release", At: ago(time.Hour), Machine: "mbp"},
			{ID: "daemon:mbp:2", Text: "Which port?", Folder: "sling", Name: "Fix the proxy", At: ago(2 * time.Hour), Machine: "mbp"}},
		}, want: []string{"question sling: Push? [Answer]", "question sling: Which port? [Answer]"}},
		{name: "a session that needs input, not the worker of a conductor", w: world{
			sessions: []sessionbook.DaemonSession{overseen("A-2"), away, session("A-5", sessionbook.PhaseWaiting, ""), session("enhance:x", sessionbook.PhaseWaiting, "")},
		}, want: []string{"needsInput A-4: Asks: Which one? A or B [Reply] (mini)", "needsInput A-5: Waits for your input [Reply]"}},
		{name: "runbook runs", w: world{runbooks: []runbook.RunbookRun{
			run("A-1", runbook.RunGate, runbook.StepWaits, ""),
			func() runbook.RunbookRun {
				r := run("A-2", runbook.RunPaused, runbook.StepGaps, "two tests")
				r.Current, r.Steps[1].Step = "check", "check"
				return r
			}(),
			run("A-3", runbook.RunPaused, runbook.StepEnded, ""),
			run("A-4", runbook.RunPaused, runbook.StepBlocked, "no token"),
			run("A-5", runbook.RunPaused, runbook.StepFailed, ""),
			run("A-6", runbook.RunRunning, runbook.StepWorking, ""),
		}}, want: []string{"gate A-1: Approve to start Ship · Plan passed: “spec is done” [Approve]",
			"stepEnded A-3: Ship: step ended with no result · the session ended [Mark done, Retry step]",
			"stepEnded A-4: Ship is blocked · no token [Retry step]",
			"stepEnded A-5: Ship: step ended with no result · the session ended [Retry step, Skip step]",
			"roundLimit A-2: Check: review still finds gaps · the fix round limit is 2. “two tests” [One more round, Mark pass]"}},
		{name: "usage limits that need a hand", w: world{sessions: []sessionbook.DaemonSession{
			limited("A-1", sessionbook.LimitPlanned), limited("A-2", sessionbook.LimitUnknownReset), limited("A-3", sessionbook.LimitOff), limited("A-4", sessionbook.LimitStopped),
		}}, want: []string{"usageLimit A-2: Limited · reset time unknown · resume by hand [Resume now]",
			"usageLimit A-3: Limited · auto-resume off [Resume now]", "usageLimit A-4: Limited · stopped after 3 tries [Resume now]"}},
		{name: "results of the status job", w: world{ai: true,
			sessions: []sessionbook.DaemonSession{session("A-1", sessionbook.PhaseDone, "m"), session("A-2", sessionbook.PhaseDone, "m"),
				session("A-3", sessionbook.PhaseDone, "m"), session("A-4", sessionbook.PhaseDone, "m"), session("A-5", sessionbook.PhaseDone, "new")},
			statuses: []aijobs.Record{record("A-1", "stuck", ""), record("A-2", "unfinished", "The tests fail."), record("A-3", "done", ""),
				record("A-4", "blocked", "", aijobs.Step{Kind: "secret", Text: "Set NPM_TOKEN"}, aijobs.Step{Kind: "secret", Text: "Set GH_TOKEN"}), record("A-5", "done", "")},
		}, want: []string{"blocked A-4: 2 secrets: Set NPM_TOKEN, Set GH_TOKEN [Checklist]",
			"stuck A-1: Looks stuck [Send nudge, Hold, Blocked on you]",
			"notFinished A-2: The tests fail. [Ask the agent, Hold, Blocked on you]",
			"done A-3: Looks done [Approve, Hold, Blocked on you]"}},
		{name: "a decision of a person hides the result", w: world{ai: true, decided: true,
			sessions: []sessionbook.DaemonSession{session("A-1", sessionbook.PhaseDone, "m")}, statuses: []aijobs.Record{record("A-1", "stuck", "")},
		}},
		{name: "with no AI, the last message gives the steps", w: world{
			items: map[string]needs.Item{"A-1": {Status: source.StatusProgress}, "A-2": {Status: source.StatusDone}, "A-3": {}},
			sessions: []sessionbook.DaemonSession{
				session("A-1", sessionbook.PhaseDone, "Done.\n\nI can't do the check:\n- a capture on 2 displays\n- a **send** to Orca"),
				session("A-2", sessionbook.PhaseDone, "The token is not set."),
				session("A-3", sessionbook.PhaseDone, "Released v2. If you want, I can add a test."),
				session("A-4", sessionbook.PhaseDone, "All is ready. You need to approve the deploy. Then it ships."),
			},
		}, want: []string{"blocked A-1: 2 manual checks: a capture on 2 displays, a send to Orca [Checklist]", "blocked A-4: You need to approve the deploy [Checklist]"}},
		{name: "done items with open sub-items of the last week", w: world{parents: []needs.Parent{
			{Key: "A-1", Title: "Big", Open: 2, At: ago(time.Hour)}, {Key: "A-2", Open: 1, At: ago(8 * 24 * time.Hour)},
		}}, want: []string{"openSubItems A-1: Done with 2 open sub-items · Big [Close sub-items]"}},
		{name: "failed runs of a default branch or an own branch, watched last", w: world{
			sessions: []sessionbook.DaemonSession{session("A-9", sessionbook.PhaseWorking, "")},
			repos: []needs.Repo{{Path: "o/app", ItemOf: linked, PRs: []code.ChangeRequest{pull(3, "me", "mine", true), pull(4, "you", "theirs", true)},
				Runs: []checks.CIRun{failure(1, "test", "main"), failure(2, "build", "mine"), failure(3, "lint", "theirs"),
					failure(4, "docs", "main"), failure(5, "pages", "main")}}},
			ignored: map[string]checks.IgnoredFailure{"https://ci/docsmain#1": {}},
		}, want: []string{"runFailed app #2: build #2 failed · mine [Re-run failed]", "runFailed app #5: pages #5 failed · main [Re-run failed]",
			"runFailed A-9: test #1 failed · main [Re-run failed] watched"}},
		{name: "stuck runs in one row", w: world{repos: []needs.Repo{{Path: "o/ui", ItemOf: linked, Runs: []checks.CIRun{
			queued(135, "release", 15*time.Hour), queued(9, "nightly", 3*time.Hour)}}}},
			want: []string{"runsStuck ui: 2 runs are stuck [Open runs] (ui · release #135 · queued 15 h · 1 more)"}},
		{name: "reviews of other people and mentions", w: world{
			repos: []needs.Repo{{Path: "o/app", ItemOf: linked, PRs: []code.ChangeRequest{pull(1, "you", "x", false), pull(2, "me", "y", false),
				pull(3, "you", "z", true)}}},
			mentions: []needs.Mention{{Key: "A-1", Title: "Look", At: ago(time.Hour)}, {Key: "A-2", At: ago(4 * 24 * time.Hour)}},
		}, want: []string{"review app #1: Review: Fix it [Open PR]", "mention A-1: Mentions you: Look [Open item]"}},
		{name: "one row for each key: the most urgent", w: world{
			questions: []needs.Question{{ID: "q", Key: "A-1", Text: "Why?", At: ago(time.Hour), Machine: "mbp"}},
			sessions:  []sessionbook.DaemonSession{session("A-1", sessionbook.PhaseWaiting, "Why?")},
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

// desk is a group of one machine with one terminal, or with a machine that does not answer.
type desk struct {
	title string
	err   error
}

func (d desk) All(context.Context) []launch.MachineSessions { return nil }

func (d desk) Call(_ context.Context, _, _, _ string, _, out any) error {
	*out.(*sessionbook.DaemonWorkspacesPage) = sessionbook.DaemonWorkspacesPage{Workspaces: []sessionbook.DaemonWorkspace{{
		Terminals: []sessionbook.DaemonTerminal{{Session: "tab:0", Title: "Another tab"}, {Session: "tab:1", Title: d.title}}}}}
	return d.err
}

func TestSessionName(t *testing.T) {
	for _, c := range []struct {
		name string
		desk desk
		want string
	}{
		{name: "a title with a status glyph", desk: desk{title: "✳ Release the app"}, want: "Release the app"},
		{name: "an empty title", want: "Push it"},
		{name: "a machine that does not answer", desk: desk{err: errors.New("no answer")}, want: "Push it"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &needs.Reads{Desk: c.desk, Log: slog.New(slog.DiscardHandler)}
			if got := r.SessionName(t.Context(), sessionbook.DaemonSession{ID: "tab:1", Prompt: "\nPush it\nand release"}); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestCountsAndButtons(t *testing.T) {
	away := run("A-1", runbook.RunPaused, runbook.StepEnded, "")
	away.Machine = "mini"
	w := world{runbooks: []runbook.RunbookRun{away}, items: map[string]needs.Item{"A-1": {Title: "One"}},
		sessions: []sessionbook.DaemonSession{session("B-1", sessionbook.PhaseWorking, ""), session("B-2", sessionbook.PhaseStarting, "")}}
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
