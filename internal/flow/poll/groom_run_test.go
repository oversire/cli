package poll_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/tracker/source"
)

// groomHistory is the runtime of a session.
type groomHistory struct {
	runtime.Runtime
	m *groomRuntime
}

// groomRuntime is the runtime of a test: the launches, the sessions in the book and the text of the last turn.
type groomRuntime struct {
	r        *groomRunRig
	launched []session.LaunchRequest
	stopped  []string
	sent     []string
	text     string // the last turn
	budget   int
	read     func() // runs while the daemon reads the session
}

func (m *groomRuntime) Pick(context.Context, string) (string, error) {
	return agent.RuntimeOversire, nil
}

func (m *groomRuntime) Get(string) (runtime.Runtime, bool) { return groomHistory{m: m}, true }

func (m *groomRuntime) Launch(_ context.Context, _ string, _ runtime.Order, req session.LaunchRequest) (runtime.Started, error) {
	m.launched = append(m.launched, req)
	m.r.session(fmt.Sprintf("s%d", len(m.launched)), session.PhaseWorking)
	return runtime.Started{Session: session.SessionRef{ID: "t1"}}, nil
}

func (m *groomRuntime) Stop(_ context.Context, _ string, _ runtime.Order, s session.SessionRef) error {
	m.stopped = append(m.stopped, s.ID)
	return nil
}

func (m *groomRuntime) Send(_ context.Context, _ string, _ runtime.Order, p session.SendPayload) error {
	m.sent = append(m.sent, p.Text)
	return nil
}

func (h groomHistory) History(_ context.Context, _ session.SessionRef, b session.HistoryBudget) (session.SessionDigest, error) {
	m := h.m
	m.budget = *b.MaxChars
	if m.read != nil {
		m.read()
	}
	return session.SessionDigest{Last: []session.LastTurn{{Text: m.text}}}, nil
}

type groomQuestions []session.DaemonQuestion

func (a *groomQuestions) Open() []session.DaemonQuestion { return *a }

// groomRunRig is the rig with the runs of a daemon.
type groomRunRig struct {
	*groomRig
	m         *groomRuntime
	book      *session.Book
	questions groomQuestions
	busy      []string
	owns      bool
	clock     time.Time
	runs      *groom.Runs
}

func newGroomRunRig(t *testing.T) *groomRunRig {
	t.Helper()
	r := &groomRunRig{groomRig: newGroomRig(t), owns: true, clock: time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)}
	r.m = &groomRuntime{r: r}
	r.book = session.NewBook("mbp", nil, func() time.Time { return r.clock })
	r.setRoot("/work/fake")
	r.daemon()
	return r
}

// daemon makes the runs of a daemon that starts now.
func (r *groomRunRig) daemon() {
	r.runs = groom.NewRuns(groom.RunOptions{Writes: r.g, Board: r.board, Settings: r.settings, Launch: r.m, Runtimes: r.m,
		Agents: agents.NewCatalog(r.oplog, nil, nil, groomDevice, nil), Sessions: r.book, Questions: &r.questions, Reviews: r.reviews,
		Files: filepath.Join(r.t.TempDir(), "files"), Owns: func() bool { return r.owns }, Now: func() time.Time { return r.clock },
		Busy: func(_ context.Context, key string) bool { return slices.Contains(r.busy, key) }, Log: slog.New(slog.DiscardHandler)})
}

func (r *groomRunRig) setRoot(root string) {
	r.t.Helper()
	r.must(r.settings.EditProject(r.t.Context(), groomPerson, "FAKE", func(project, _ map[string]any) ([]string, error) {
		project["orcaRoot"] = root
		return []string{"orcaRoot"}, nil
	}))
}

// session sets the state of a session of the Groom.
func (r *groomRunRig) session(id string, state session.SessionPhase, change ...func(*session.Patch)) {
	rt, key := agent.RuntimeOversire, "groom:FAKE"
	p := session.Patch{ID: id, Source: session.FromWire, At: r.clock, Runtime: &rt, Key: &key, State: &state}
	for _, f := range change {
		f(&p)
	}
	r.book.Apply(p)
}

func (r *groomRunRig) review() groom.Review {
	r.t.Helper()
	var rec groom.Review
	if _, ok := r.reviews.Body("groom-review", r.p.Ref.StoreKey(), &rec); !ok {
		r.t.Fatal("no review")
	}
	return rec
}

// pass moves the clock and lets the daemon look.
func (r *groomRunRig) pass(d time.Duration) {
	r.clock = r.clock.Add(d)
	r.runs.Check(r.t.Context())
}

func TestGroomStart(t *testing.T) {
	const full = "FAKE-4 FAKE-6 FAKE-2 FAKE-3"
	scope := groom.Scope{StaleDays: 14}
	for _, tc := range []struct {
		name    string
		before  func(*groomRunRig)
		scope   *groom.Scope
		keys    string // of the lines of the file
		skipped string
		prompt  []string
		stopped int
		err     string
	}{
		{name: "the full scope", keys: full, prompt: []string{"the intake and the backlog", "older than 14 days", "The file has 4 items."}},
		{name: "the intake only", scope: &groom.Scope{IntakeOnly: true, StaleDays: 30}, keys: "FAKE-4 FAKE-6", prompt: []string{"older than 30 days"}},
		{name: "a label", before: func(r *groomRunRig) {
			r.must(r.f.FakeTracker.Update(r.t.Context(), r.items["FAKE-3"], source.ItemPatch{Labels: []string{"Bug"}}))
			r.publish()
		}, scope: &groom.Scope{Label: "bug", StaleDays: 14}, keys: "FAKE-4 FAKE-6 FAKE-3"},
		{name: "busy and started items", before: func(r *groomRunRig) {
			r.busy = []string{"FAKE-2", "FAKE-4"}
			status := "doing"
			r.must(r.f.FakeTracker.Update(r.t.Context(), r.items["FAKE-3"], source.ItemPatch{Status: &status}))
			r.publish()
		}, keys: "FAKE-6", skipped: "FAKE-2 FAKE-3 FAKE-4", prompt: []string{"are in a started state: FAKE-2, FAKE-3, FAKE-4."}},
		{name: "no stale check", scope: &groom.Scope{}, keys: full, prompt: []string{"Do not do step 2: the user turned off the stale check."}},
		{name: "a note and a vision", before: func(r *groomRunRig) {
			id := "vision-" + r.p.Ref.StoreKey()
			r.put("memory", id, map[string]any{"id": id, "scope": "project", "kind": "vision", "text": "Small and fast.",
				"source": "user", "updatedAt": "2026-10-01T10:00:00Z"})
		}, scope: &groom.Scope{Note: "Look at the CI items first.", StaleDays: 14}, keys: full, prompt: []string{"Small and fast.", "Look at the CI items first."}},
		{name: "too many items", before: func(r *groomRunRig) {
			for range 197 {
				r.create("More", "", "")
			}
			r.publish()
		}, err: "One Groom run holds at most 200 items. The scope has 201. Select Intake only or a label to stay under 200 items."},
		{name: "a Groom works", before: func(r *groomRunRig) { r.session("old", session.PhaseWorking) }, err: "Groom runs for FAKE already."},
		{name: "a Groom waits", before: func(r *groomRunRig) { r.session("old", session.PhaseWaiting) }, err: "Groom runs for FAKE already."},
		{name: "a done session closes", before: func(r *groomRunRig) { r.session("old", session.PhaseDone) }, keys: full, stopped: 1},
		{name: "a failed session closes", before: func(r *groomRunRig) { r.session("old", session.PhaseFailed) }, keys: full, stopped: 1},
		{name: "no root", before: func(r *groomRunRig) { r.setRoot("") },
			err: "Choose an Orca workspace for FAKE first: start any item of the project once."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGroomRunRig(t)
			if tc.before != nil {
				tc.before(r)
			}
			s := scope
			if tc.scope != nil {
				s = *tc.scope
			}
			out, err := r.runs.Start(t.Context(), "FAKE", s)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				if len(r.m.launched) != 0 {
					t.Error("an agent started")
				}
				return
			}
			r.must(err)
			if len(r.m.launched) != 1 || len(r.m.stopped) != tc.stopped {
				t.Fatalf("launches %d, stops %d", len(r.m.launched), len(r.m.stopped))
			}
			req := r.m.launched[0]
			if req.Key != "groom:FAKE" || !req.InPlace || req.Repo != "/work/fake" || req.Title != "Groom FAKE" || req.Agent != "claude" {
				t.Errorf("request %+v", req)
			}
			_, path, _ := strings.Cut(req.Prompt, "The file ")
			path, _, _ = strings.Cut(path, " holds")
			data, err := os.ReadFile(path)
			r.must(err)
			keys := []string{}
			for l := range strings.Lines(string(data)) {
				var line struct{ Key string }
				r.must(json.Unmarshal([]byte(l), &line))
				keys = append(keys, line.Key)
			}
			rec := r.review()
			if got := strings.Join(keys, " "); got != tc.keys || out.Items != len(keys) || strings.Join(rec.Keys, " ") != tc.keys {
				t.Errorf("file %q, items %d, record %q, want %q", got, out.Items, rec.Keys, tc.keys)
			}
			if rec.State != groom.StateRunning || strings.Join(rec.Skipped, " ") != tc.skipped || strings.Join(out.Skipped, " ") != tc.skipped {
				t.Errorf("record %s, skipped %q and %q, want %q", rec.State, rec.Skipped, out.Skipped, tc.skipped)
			}
			for _, want := range tc.prompt {
				if !strings.Contains(req.Prompt, want) {
					t.Errorf("the prompt has no %q:\n%s", want, req.Prompt)
				}
			}
		})
	}
	t.Run("a line of the file", func(t *testing.T) {
		r := newGroomRunRig(t)
		_, err := r.runs.Start(t.Context(), "FAKE", scope)
		r.must(err)
		_, path, _ := strings.Cut(r.m.launched[0].Prompt, "The file ")
		path, _, _ = strings.Cut(path, " holds")
		data, err := os.ReadFile(path)
		r.must(err)
		// The keys are in order, and the OverSire block is not in the body.
		want := `{"areas":[],"body":"old two","comments":0,"intake":false,"key":"FAKE-2",`
		if filepath.Base(path) != "groom-fake.jsonl" || !strings.Contains(string(data), want) {
			t.Errorf("%s:\n%s", path, data)
		}
	})
}

const groomResult = "Done.\n```oversire-result\n" + `{"proposals":[{"kind":"done","keys":["FAKE-2"],"reason":"A commit does it.","confidence":"sure"},` +
	`{"keys":["FAKE-3"]},{"kind":"vague","keys":["FAKE-3"],"confidence":"high"}],"findings":["one"]}` + "\n```\n"

func TestGroomFollow(t *testing.T) {
	done := func(r *groomRunRig) { r.session("s1", session.PhaseDone) }
	for _, tc := range []struct {
		name  string
		text  string
		steps func(*groomRunRig)
		state groom.State
		lines int
		fail  string
		reply string
	}{
		{name: "a result", text: groomResult, steps: func(r *groomRunRig) { done(r); r.pass(time.Minute) }, lines: 2},
		{name: "a result with no block", text: `I am done: {"proposals":[{"kind":"done","keys":["FAKE-2"]}]} That is all.`,
			steps: func(r *groomRunRig) { done(r); r.pass(time.Minute) }, lines: 1},
		{name: "no result", text: "I cannot read the file.", steps: func(r *groomRunRig) { done(r); r.pass(time.Minute) },
			state: groom.StateFailed, fail: "The agent gave no result.", reply: "I cannot read the file."},
		{name: "a result that is not valid", text: "```oversire-result\n{\n```", steps: func(r *groomRunRig) { done(r); r.pass(time.Minute) },
			state: groom.StateFailed, fail: "The agent gave no result.", reply: "```oversire-result\n{\n```"},
		{name: "a question stops the clock", text: groomResult, steps: func(r *groomRunRig) {
			r.pass(30 * time.Second)
			r.questions = groomQuestions{{Session: "s1"}}
			r.pass(30 * time.Second)
			r.pass(2 * time.Hour)
			r.questions = nil
			r.pass(30 * time.Second)
		}, state: groom.StateRunning},
		{name: "the time limit", steps: func(r *groomRunRig) { r.pass(30 * time.Second); r.pass(time.Hour) },
			state: groom.StateFailed, fail: "No result after 60 minutes of work. Open the session to look."},
		{name: "the limit of the login", steps: func(r *groomRunRig) {
			at := time.Date(2026, 10, 2, 17, 30, 0, 0, time.Local)
			r.session("s1", session.PhaseLimited, func(p *session.Patch) { p.Limit = &session.SessionLimit{ResetsAt: &at} })
			r.pass(time.Minute)
		}, state: groom.StateFailed, fail: "Usage limit until 17:30"},
		{name: "a failed session", steps: func(r *groomRunRig) { r.session("s1", session.PhaseFailed); r.pass(time.Minute) },
			state: groom.StateFailed, fail: "The session did not start."},
		{name: "a session that ended", text: groomResult, steps: func(r *groomRunRig) {
			r.clock = r.clock.Add(time.Minute)
			r.book.Apply(session.Patch{ID: "s1", Source: session.FromWire, At: r.clock, End: true})
			r.pass(time.Minute)
		}, lines: 2},
		{name: "a restart in the middle", text: groomResult, steps: func(r *groomRunRig) {
			r.pass(30 * time.Second)
			r.clock = r.clock.Add(3 * time.Hour)
			r.daemon()
			r.pass(30 * time.Second)
			done(r)
			r.pass(time.Minute)
		}, lines: 2},
		{name: "no ownership", text: groomResult, steps: func(r *groomRunRig) { done(r); r.owns = false; r.pass(time.Minute) }, state: groom.StateRunning},
		{name: "a discard while the daemon reads", text: groomResult, steps: func(r *groomRunRig) {
			r.m.read = func() {
				rec := r.review()
				rec.At = rec.At.Add(time.Second)
				r.must(r.reviews.Put("groom-review", r.p.Ref.StoreKey(), "", rec, 50))
			}
			done(r)
			r.pass(time.Minute)
		}, state: groom.StateRunning},
		{name: "a second result after ask again", text: "nothing", steps: func(r *groomRunRig) {
			done(r)
			r.pass(time.Minute)
			r.clock = r.clock.Add(time.Minute)
			r.must(r.runs.AskAgain(r.t.Context(), "FAKE"))
			// The old done state is not the answer.
			r.pass(30 * time.Second)
			if rec := r.review(); rec.State != groom.StateRunning || rec.Rounds != 2 || rec.Error != "" {
				r.t.Fatalf("after ask again: %+v", rec)
			}
			if err := r.runs.AskAgain(r.t.Context(), "FAKE"); err == nil {
				r.t.Fatal("ask again while it runs")
			}
			r.m.text = groomResult
			r.session("s1", session.PhaseWorking)
			r.clock = r.clock.Add(time.Minute)
			done(r)
			r.pass(30 * time.Second)
			if len(r.m.sent) != 1 || !strings.Contains(r.m.sent[0], "Check your proposals again.") {
				r.t.Fatalf("sent %q", r.m.sent)
			}
		}, lines: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGroomRunRig(t)
			r.m.text = tc.text
			_, err := r.runs.Start(t.Context(), "FAKE", groom.Scope{StaleDays: 14})
			r.must(err)
			tc.steps(r)
			rec := r.review()
			lines := 0
			if rec.Result != nil {
				lines = len(rec.Result.Proposals)
			}
			if rec.State != tc.state || lines != tc.lines || rec.Error != tc.fail || rec.Reply != tc.reply {
				t.Errorf("state %q, lines %d, error %q, reply %q", rec.State, lines, rec.Error, rec.Reply)
			}
			if tc.lines > 0 && r.m.budget != 200_000 {
				t.Errorf("budget %d", r.m.budget)
			}
		})
	}
	t.Run("a session that does not show", func(t *testing.T) {
		r := newGroomRunRig(t)
		_, err := r.runs.Start(t.Context(), "FAKE", groom.Scope{})
		r.must(err)
		r.book = session.NewBook("mbp", nil, func() time.Time { return r.clock })
		r.daemon()
		r.pass(time.Minute)
		if rec := r.review(); rec.State != groom.StateRunning {
			t.Fatalf("early: %+v", rec)
		}
		r.pass(3 * time.Minute)
		if rec := r.review(); rec.State != groom.StateFailed || rec.Error != "The agent gave no result." {
			t.Errorf("late: %+v", rec)
		}
	})
}

func TestGroomReviewSize(t *testing.T) {
	long := func(n int) string {
		var p []groom.Proposal
		for range n {
			p = append(p, groom.Proposal{Kind: "done", Keys: []string{"FAKE-2"}, Reason: "A commit does it.",
				Evidence: []string{strings.Repeat("e", 300)}, Confidence: "sure"})
		}
		data, _ := json.Marshal(groom.Result{Proposals: p})
		return "```oversire-result\n" + string(data) + "\n```"
	}
	for _, tc := range []struct {
		name  string
		text  string
		lines int
		fail  string
		reply bool
	}{
		{name: "the evidence goes", text: long(100), lines: 100},
		{name: "too long", text: long(400), fail: "The result is too long. Use a smaller scope."},
		{name: "a long text with no result", text: strings.Repeat("x", 100_000), fail: "The agent gave no result.", reply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGroomRunRig(t)
			r.m.text = tc.text
			_, err := r.runs.Start(t.Context(), "FAKE", groom.Scope{})
			r.must(err)
			r.session("s1", session.PhaseDone)
			r.pass(time.Minute)
			rec := r.review()
			lines := 0
			if rec.Result != nil {
				lines = len(rec.Result.Proposals)
				if rec.Result.Proposals[0].Evidence != nil {
					t.Error("the evidence stays")
				}
			}
			if lines != tc.lines || rec.Error != tc.fail || (rec.Reply != "") != tc.reply || len(rec.Intake) != 2 {
				t.Errorf("lines %d, error %q, reply %d, intake %d", lines, rec.Error, len(rec.Reply), len(rec.Intake))
			}
		})
	}
}
