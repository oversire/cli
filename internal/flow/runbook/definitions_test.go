package runbook_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/tracker/work"

	agentdir "github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/flow/runbook/runbooktest"
	"github.com/oversire/cli/internal/session"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

var (
	byPerson = event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}
	byAgent  = event.Actor{Type: wire.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}
)

type eventRows struct {
	mu     sync.Mutex
	drafts []wire.EventDraft
}

func (r *eventRows) AddFor(ctx context.Context, _ wire.DaemonSession, d wire.EventDraft) {
	r.Add(ctx, d)
}

func (r *eventRows) Add(_ context.Context, d wire.EventDraft) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drafts = append(r.drafts, d)
}

func (r *eventRows) Append(context.Context, []wire.EventDraft) ([]wire.Event, error) { return nil, nil }

// books gives the summaries of the runbook rows.
func (r *eventRows) books() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, d := range r.drafts {
		if d.Kind == wire.KindRunbookChanged {
			out = append(out, d.Summary)
		}
	}
	return out
}

// defRig is the definitions of a home with the default runbooks and the project APP.
type defRig struct {
	t      *testing.T
	path   string
	set    *settings.Book
	books  *runbook.Definitions
	acts   *webserver.ActionBook
	rows   *eventRows
	agents []string
	open   string // the runbook of an open run
}

func newDefRig(t *testing.T) *defRig {
	r := &defRig{t: t, path: filepath.Join(t.TempDir(), "settings.json"), rows: &eventRows{},
		agents: []string{"claude", "claude-max", "claude-sonnet"}}
	r.reopen()
	r.edit(func(runtime map[string]any) { runtime["agent"] = "claude" })
	return r
}

// reopen makes new definitions on the same file, as a daemon restart does.
func (r *defRig) reopen() {
	r.t.Helper()
	set, err := settings.Open(settings.Options{Path: r.path, Machine: "mbp", Rows: r.rows})
	if err != nil {
		r.t.Fatal(err)
	}
	r.set = set
	app := []settings.Project{{Identifier: "APP", Account: "ocral", ID: "p1"}}
	src := webserver.ProjectSources{Projects: func() []settings.Project { return app }}
	projects := webserver.NewProjectActions(set, src)
	r.books = runbook.NewDefinitions(runbook.DefOptions{Settings: set, Projects: projects, Tracked: src.Projects, Machine: "mbp", Rows: r.rows,
		Agents: func() []string { return r.agents },
		MakeAgent: func(_ context.Context, _ event.Actor, d wire.AgentDef) error {
			r.agents = append(r.agents, d.Name)
			return nil
		},
		InUse: func(_ context.Context, id string) error {
			if id == r.open {
				return errors.New("APP-1 has an open run. Stop the run first.")
			}
			return nil
		},
	})
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	r.acts.Add(r.books.Actions()...)
}

func (r *defRig) edit(change func(runtime map[string]any)) {
	r.t.Helper()
	_, err := r.set.Edit(r.t.Context(), byPerson, settings.Projects, func(v map[string]any) error {
		change(object(v, "runtime"))
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

// take gives the summary of the action, or the text of its refusal.
func (r *defRig) take(who event.Actor, id, args string) string {
	r.t.Helper()
	in := wire.ActionRequest{Args: json.RawMessage(args)}
	if who.Type == wire.ActorAgent {
		in.Agent = who.Name
	}
	res, err := r.acts.Command(r.t.Context(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, id, in)
	if err != nil {
		r.t.Fatal(err)
	}
	return res.Summary
}

// list is "id:step,step" for each runbook.
func (r *defRig) list() string {
	var out []string
	for _, b := range r.set.Now().Projects.Runtime.Runbooks {
		var steps []string
		for _, s := range b.Steps {
			steps = append(steps, s.ID)
		}
		out = append(out, b.ID+":"+strings.Join(steps, ","))
	}
	return strings.Join(out, " ")
}

const (
	shipSteps = "ship:implement,review,fixes"
	fixSteps  = "fix:fix-change,fix-review,fix-fixes,fix-hand-off"
	allBooks  = "plan:plan,review-plan,plan-fixes " + shipSteps + " " + fixSteps
	quick     = `{"runbook":{"name":"Quick fix","steps":[{"name":"Do it","agent":"claude","prompt":"Do {key}. Then run {done}."}]}}`
)

func TestDefinitions(t *testing.T) {
	catalog, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		who   event.Actor
		id    string
		args  string
		open  string
		want  string // the summary, or the text of the refusal
		books string // the list after a restart; empty: no change
		row   string // the runbook row; empty: none
	}{
		{name: "list", id: "runbook.list", want: "Plan, Ship, Fix"},
		{name: "get", id: "runbook.get", args: `{"id":"small"}`, want: "Ship: Implement → Review Implementation → Implement Fixes"},
		{name: "get unknown", id: "runbook.get", args: `{"id":"gone"}`, want: "There is no runbook gone. The runbooks: plan, ship, fix."},
		{name: "create", id: "runbook.create", args: quick, want: "Quick fix is saved (id quick-fix).",
			books: allBooks + " quick-fix:do-it", row: "Runbook quick-fix created"},
		{name: "create with a used id", id: "runbook.create", args: `{"runbook":{"id":"ship","name":"X","steps":[]}}`,
			want: "There is a runbook with the id ship already. Use runbook.update."},
		{name: "create with an error", id: "runbook.create", args: `{"runbook":{"name":"No done","steps":[{"name":"A","agent":"claude","prompt":"x"}]}}`,
			want: "No done has problems. Nothing is saved.\n! A: the prompt has no {done}."},
		{name: "create with no field", id: "runbook.create", args: `{"runbook":{"name":"X","steps":[{"name":"A","prompt":"x"}]}}`,
			want: "The runbook has no steps.0.agent."},
		{name: "create with a wrong type", id: "runbook.create", args: `{"runbook":{"name":"X","steps":[{"name":1}]}}`,
			want: "The runbook JSON is not valid at steps.0.name."},
		{name: "patch: add, move, set, rename", id: "runbook.update",
			args: `{"id":"ship","patch":[{"op":"add","step":{"name":"Docs","agent":"claude","prompt":"Write. {done}"}},` +
				`{"op":"move","step":"docs","after":""},{"op":"set","step":"docs","agent":"claude-max"},{"op":"rename","name":"Ship and docs"}]}`,
			want:  "Ship and docs is saved: Docs → Implement → Review Implementation → Implement Fixes.",
			books: "plan:plan,review-plan,plan-fixes ship:docs,implement,review,fixes " + fixSteps,
			row:   "Runbook ship saved: name, steps"},
		{name: "patch: remove", id: "runbook.update", args: `{"id":"fix","patch":[{"op":"remove","step":"fix-hand-off"}]}`,
			want:  "Fix is saved: Change → Review Change → Fix Gaps.",
			books: "plan:plan,review-plan,plan-fixes " + shipSteps + " fix:fix-change,fix-review,fix-fixes", row: "Runbook fix saved: steps"},
		{name: "patch with an error", id: "runbook.update", args: `{"id":"ship","patch":[{"op":"remove","step":"fixes"}]}`,
			want: "Ship has problems. Nothing is saved.\n! Review Implementation: the fix step must be a step after the review."},
		{name: "patch of no step", id: "runbook.update", args: `{"id":"ship","patch":[{"op":"remove","step":"x"}]}`, want: "Ship has no step x."},
		{name: "unknown op", id: "runbook.update", args: `{"id":"ship","patch":[{"op":"drop"}]}`,
			want: "The op must be add, remove, move, set or rename."},
		{name: "no change", id: "runbook.update", args: `{"id":"ship","patch":[{"op":"rename","name":"Ship"}]}`, want: "Ship did not change."},
		{name: "the full runbook keeps the id", id: "runbook.update",
			args: `{"id":"ship","runbook":{"id":"other","name":"Ship","steps":[{"name":"A","agent":"claude","prompt":"{done}"}]}}`,
			want: "Ship is saved: A.", books: "plan:plan,review-plan,plan-fixes ship:a " + fixSteps, row: "Runbook ship saved: steps"},
		{name: "delete", id: "runbook.delete", args: `{"id":"fix"}`, want: "Fix is deleted.",
			books: "plan:plan,review-plan,plan-fixes " + shipSteps, row: "Runbook fix deleted"},
		{name: "delete in use", id: "runbook.delete", args: `{"id":"ship"}`, open: "ship", want: "APP-1 has an open run. Stop the run first."},
		{name: "an agent cannot delete", who: byAgent, id: "runbook.delete", args: `{"id":"fix"}`,
			want: "An agent cannot run runbook.delete. Ask the user to run it."},
		{name: "set default", id: "runbook.setDefault", args: `{"project":"app","id":"fix"}`, want: "APP uses Fix."},
		{name: "set the project runbooks", id: "project.setRunbooks", args: `{"project":"APP","ship":"fix","noSpec":"hold","agent":"claude-max"}`,
			want: "APP plans with Plan and ships with Fix. An item with no spec: hold it."},
		{name: "an unknown agent of a project", id: "project.setRunbooks", args: `{"project":"APP","agent":"x"}`,
			want: "There is no agent x. The agents: claude, claude-max, claude-sonnet."},
		{name: "a project with no change", id: "project.setRunbooks", args: `{"project":"APP"}`, want: "Give a change."},
		{name: "project runbooks by key", id: "project.runbooks", args: `{"project":"app"}`,
			want: "APP plans with Plan and ships with Ship. An item with no spec: plan it first."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDefRig(t)
			r.open = tc.open
			who := tc.who
			if who.Type == "" {
				who = byPerson
			}
			if got := r.take(who, tc.id, tc.args); got != tc.want {
				t.Fatalf("%q", got)
			}
			var rows []string
			if tc.row != "" {
				rows = []string{tc.row}
			}
			if got := r.rows.books(); !slices.Equal(got, rows) {
				t.Errorf("rows %q", got)
			}
			for _, d := range r.rows.drafts {
				if p := catalog.Problems(d); len(p) > 0 {
					t.Error(d.Kind, p)
				}
			}
			want := tc.books
			if want == "" {
				want = allBooks
			}
			r.reopen()
			if got := r.list(); got != want {
				t.Errorf("list %s", got)
			}
		})
	}
}

func TestUndo(t *testing.T) {
	r := newDefRig(t)
	run := func(id, args, want string) {
		t.Helper()
		if got := r.take(byPerson, id, args); got != want {
			t.Fatalf("%s: %q", id, got)
		}
	}
	rename := func(id, name string) {
		t.Helper()
		if got := r.take(byPerson, "runbook.update", `{"id":"`+id+`","patch":[{"op":"rename","name":"`+name+`"}]}`); !strings.HasPrefix(got, name+" is saved") {
			t.Fatal(got)
		}
	}
	undo := func(want string) {
		t.Helper()
		run("runbook.undo", "", want)
	}
	project := func() settings.ProjectSettings { return r.set.Now().Project("APP") }

	// Each kind of change, the last one first.
	r.take(byPerson, "runbook.create", quick)
	rename("fix", "Repair")
	run("runbook.setDefault", `{"project":"APP","id":"quick-fix"}`, "APP uses Quick fix.")
	run("runbook.delete", `{"id":"quick-fix"}`, "Quick fix is deleted.")
	if project().Runbook != "" {
		t.Fatalf("delete keeps the default: %+v", project())
	}
	undo("Undid: Delete Quick fix.")
	if project().Runbook != "quick-fix" || !strings.Contains(r.list(), " quick-fix:do-it") {
		t.Fatalf("%+v %s", project(), r.list())
	}
	undo("Undid: Default of APP.")
	undo("Undid: Change Fix.")
	undo("Undid: New Quick fix.")
	if project().Runbook != "" || r.list() != allBooks {
		t.Fatalf("%+v %s", project(), r.list())
	}
	undo("There is no runbook change to undo.")
	want := []string{"Runbook quick-fix created", "Runbook fix saved: name", "Runbook quick-fix deleted",
		"Runbook quick-fix undone", "Runbook fix undone: name", "Runbook quick-fix undone"}
	if got := r.rows.books(); !slices.Equal(got, want) {
		t.Fatalf("rows %q", got)
	}

	// A value that changed again stays.
	rename("ship", "Deliver")
	r.edit(func(runtime map[string]any) {
		for _, b := range runtime["runbooks"].([]any) {
			if m := b.(map[string]any); m["id"] == "ship" {
				m["name"] = "Send"
			}
		}
	})
	undo("Undid: Change Ship. Send changed later and stays.")
	if b, _ := r.books.Find("ship"); b.Name != "Send" {
		t.Fatal(b.Name)
	}
	run("project.setRunbooks", `{"project":"APP","ship":"fix","noSpec":"hold"}`, "APP plans with Plan and ships with Fix. An item with no spec: hold it.")
	if _, err := r.set.Edit(t.Context(), byPerson, settings.Projects, func(v map[string]any) error {
		object(object(v, "settings"), "APP")["runbook"] = "plan"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	undo("Undid: Runbooks of APP. The settings of APP changed later and stay.")
	if p := project(); p.Runbook != "plan" || p.NoSpec != "" {
		t.Fatalf("%+v", p)
	}

	// The daemon keeps 20 changes, and a restart drops them.
	for i := range 21 {
		rename("fix", "Fix "+strconv.Itoa(i))
	}
	for i := 20; i > 0; i-- {
		undo("Undid: Change Fix " + strconv.Itoa(i-1) + ".")
	}
	undo("There is no runbook change to undo.")
	rename("fix", "Other")
	r.reopen()
	undo("There is no runbook change to undo.")

	// An agent reverts its own change.
	r.take(byAgent, "runbook.create", quick)
	if got := r.take(byAgent, "runbook.undo", ""); got != "Undid: New Quick fix." {
		t.Fatal(got)
	}
}

func TestCheck(t *testing.T) {
	one := func(agent, prompt string) string {
		return `{"runbook":{"name":"X","steps":[{"name":"A","agent":"` + agent + `","prompt":"` + prompt + `"}]}}`
	}
	for _, tc := range []struct {
		name   string
		args   string
		agents []string
		want   string
		fixes  []string // of the first problem
	}{
		{name: "valid", args: one("claude", "{done}"), want: "✓ Valid: A."},
		{name: "a typo", args: one("clause-sonnet", "{done}"), want: "▲ A: there is no agent clause-sonnet. The step runs claude, the default.",
			fixes: []string{"Use claude-sonnet"}},
		{name: "the strong agent", args: one("claude-max", "{done}"), agents: []string{"claude"},
			want:  "▲ A: there is no agent claude-max. The step runs claude, the default.",
			fixes: []string{"Make claude-max (opus · max)", "Use claude"}},
		{name: "a tie", args: one("codex-c", "{done}"), agents: []string{"claude", "codex-a", "codex-b"},
			want: "▲ A: there is no agent codex-c. The step runs claude, the default.", fixes: []string{"Use claude"}},
		{name: "too far", args: one("gpt-nine", "{done}"), want: "▲ A: there is no agent gpt-nine. The step runs claude, the default.",
			fixes: []string{"Use claude"}},
		{name: "no default agent", args: one("gpt", "{done}"), agents: []string{"codex"}, want: "! A: there is no agent gpt."},
		{name: "an error has no fix", args: one("claude", "x"), want: "! A: the prompt has no {done}."},
		{name: "empty", args: `{"runbook":{"name":" "}}`, want: "! The runbook has no name.\n! The runbook has no steps."},
		{name: "not an object", args: `{"runbook":"[]"}`, want: "The runbook must be a JSON object."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDefRig(t)
			if tc.agents != nil {
				r.agents = tc.agents
			}
			a, err := r.acts.Run(t.Context(), "runbook.validate", webserver.Call{Who: byPerson, Args: json.RawMessage(tc.args)})
			summary := a.Summary
			if err != nil {
				summary = err.Error()
			}
			var out struct{ Problems []struct{ Fixes []string } }
			raw, _ := json.Marshal(a.Data)
			_ = json.Unmarshal(raw, &out)
			var got []string
			if len(out.Problems) > 0 {
				got = out.Problems[0].Fixes
			}
			if summary != tc.want || !slices.Equal(got, tc.fixes) {
				t.Errorf("%q %q", summary, got)
			}
		})
	}

	r := newDefRig(t)
	r.agents = []string{"claude"}
	saved := r.take(byPerson, "runbook.create", `{"runbook":{"name":"Typo","steps":[`+
		`{"name":"A","agent":"claude-max","prompt":"{done}"},{"name":"B","agent":"claude-max","prompt":"{done}"}]}}`)
	if !strings.HasPrefix(saved, "Typo is saved (id typo).\n▲ A: there is no agent claude-max.") {
		t.Fatal(saved)
	}
	for _, tc := range []struct{ args, want string }{
		{`{"id":"typo"}`, "Give a step or all."},
		{`{"id":"typo","step":"a","all":true}`, "Give a step or all."},
		{`{"id":"typo","step":"x"}`, "Typo has no step x."},
		{`{"id":"typo","step":"a","pick":9}`, "a has no fix 9. The fixes: Make claude-max (opus · max), Use claude."},
		{`{"id":"ship","all":true}`, "Ship has no problem with a fix."},
		// One new agent serves each step: no step changes, so Undo has nothing of the fix.
		{`{"id":"typo","all":true}`, "Typo fixed: Make claude-max (opus · max)."},
	} {
		if got := r.take(byPerson, "runbook.fix", tc.args); got != tc.want {
			t.Errorf("%s: %q", tc.args, got)
		}
	}
	if !slices.Equal(r.agents, []string{"claude", "claude-max"}) {
		t.Fatal(r.agents)
	}
	r.agents = []string{"claude"}
	if got := r.take(byPerson, "runbook.fix", `{"id":"typo","step":"b","pick":1}`); got !=
		"Typo fixed: Use claude.\n▲ A: there is no agent claude-max. The step runs claude, the default." {
		t.Fatal(got)
	}
	if got := r.take(byPerson, "runbook.undo", ""); got != "Undid: Fix Typo." {
		t.Fatal(got)
	}
	if b, _ := r.books.Find("typo"); b.Steps[1].Agent != "claude-max" {
		t.Fatal(b.Steps[1].Agent)
	}
}

func TestSeed(t *testing.T) {
	unset := newDefRig(t)
	unset.path = filepath.Join(t.TempDir(), "settings.json")
	unset.reopen()
	if err := unset.books.Seed(t.Context()); err != nil || !unset.set.Unset() {
		t.Fatal("a home with no settings changed", err)
	}

	books := func(raw string) []any {
		var out []any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	old := `[{"id":"full","name":"Full","steps":[{"id":"plan","name":"Plan","agent":"claude","prompt":"{done}"},` +
		`{"id":"implement","name":"Implement","agent":"claude","prompt":"Mine {done}","pauseBefore":true}]},` +
		`{"id":"plan-only","name":"Plan only","steps":[{"id":"plan","name":"Plan","agent":"claude","prompt":"Mine {done}"}]},` +
		`{"id":"mine","name":"Mine","steps":[{"id":"a","name":"A","agent":"claude","prompt":"{done}"}]}]`
	for _, tc := range []struct {
		name    string
		runtime func(map[string]any)
		want    string
		note    bool
	}{
		{name: "no list", runtime: func(v map[string]any) { delete(v, "runbooks") }, want: allBooks},
		{name: "the old names", runtime: func(v map[string]any) { v["runbooks"], v["fixRunbookAdded"] = books(old), false },
			want: "plan:plan ship:implement mine:a " + fixSteps, note: true},
		{name: "Fix comes one time", runtime: func(v map[string]any) { v["runbooks"], v["fixRunbookAdded"] = books(`[{"id":"plan"}]`), false },
			want: "plan: " + fixSteps},
		{name: "a deleted Fix stays deleted", runtime: func(v map[string]any) { v["runbooks"] = books(`[{"id":"plan"},{"id":"ship"}]`) },
			want: "plan: ship:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDefRig(t)
			r.edit(tc.runtime)
			if err := r.books.Seed(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := r.list(); got != tc.want {
				t.Errorf("list %s", got)
			}
			var note any
			r.edit(func(runtime map[string]any) { note = runtime["runbookNote"] })
			if (note != nil) != tc.note {
				t.Errorf("note %v", note)
			}
		})
	}
}

type memSecrets struct{ m sync.Map }

func (s *memSecrets) Set(_ context.Context, account, value string) error {
	s.m.Store(account, value)
	return nil
}

func (s *memSecrets) Get(_ context.Context, account string) (string, error) {
	v, _ := s.m.Load(account)
	out, _ := v.(string)
	return out, nil
}

func (s *memSecrets) Delete(_ context.Context, account string) { s.m.Delete(account) }

type noAccounts struct{}

func (noAccounts) Account(string) (wire.AgentAccountDef, bool, error) {
	return wire.AgentAccountDef{}, false, nil
}

var t0 = time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)

// node is the engine of one machine, with a fake launcher and a fake session book.
type node struct {
	e *runbook.Engine
	l *runbooktest.Launcher
	c *runbooktest.Clock
}

func newNode(t *testing.T) *node {
	b := runbooktest.NewBook()
	n := &node{l: runbooktest.NewLauncher(b), c: runbooktest.NewClock(t0)}
	n.e = runbook.NewEngine(fleettest.DB(t, t.TempDir()), n.l, runbooktest.Picker("orca"), b, "mbp", func(context.Context, wire.RunbookRun) {}, n.c.Now)
	return n
}

// settle waits until no step of a run starts.
func (n *node) settle(t *testing.T) {
	t.Helper()
	starts := func(r wire.RunbookRun) bool {
		return slices.ContainsFunc(r.Steps, func(s wire.StepRun) bool { return s.State == wire.StepStarting })
	}
	for end := time.Now().Add(30 * time.Second); slices.ContainsFunc(n.e.List(""), starts); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the start of a step does not end")
		}
	}
}

// run gives the run after the background launches end.
func (n *node) run(t *testing.T, id string) wire.RunbookRun {
	t.Helper()
	n.settle(t)
	r, ok := n.e.Get(id)
	if !ok {
		t.Fatalf("no run %s", id)
	}
	return r
}

func (n *node) done(t *testing.T, id, step string) {
	t.Helper()
	n.settle(t)
	if _, err := n.e.Done(context.Background(), id, step, wire.StepDone{Verdict: wire.VerdictDone}); err != nil {
		t.Fatalf("done %s: %v", step, err)
	}
	n.settle(t)
}

// serveRuns gives the address of a server with the run routes of e, for the calls of caller. down makes it not answer.
func serveRuns(t *testing.T, e *runbook.Engine, caller webserver.Caller, down *atomic.Bool) string {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range webserver.NewRunbookRuns(e, func() string { return "mbp" }).Routes() {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			if down.Load() {
				panic(http.ErrAbortHandler)
			}
			r.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), caller)))
		})
	}
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s.URL
}

func prompt(s string) string { return s + " Then run {done} --verdict done." }

func object(v map[string]any, k string) map[string]any {
	o, ok := v[k].(map[string]any)
	if !ok {
		o = map[string]any{}
		v[k] = o
	}
	return o
}

// plain is the form of the runbooks in the settings.
func plain(books []wire.Runbook) []any {
	var out []any
	raw, _ := json.Marshal(books) // runbooks always encode
	_ = json.Unmarshal(raw, &out)
	return out
}

// groupRig is a group of mbp (home), mini and a machine that never answers, with a Starter on mbp.
type groupRig struct {
	home, mini *node
	down       *atomic.Bool // mini does not answer
	machines   *fleet.Roster
	books      *runbook.Definitions
	starter    *runbook.Starter
	edit       func(settings.Section, func(map[string]any))
	must       func(error)
}

func newGroupRig(t *testing.T) *groupRig {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	device := func() string { return "mbp" }
	home, mini := newNode(t), newNode(t)
	homeURL := serveRuns(t, home.e, webserver.Caller{Loopback: true}, &atomic.Bool{})
	// mini takes the calls of the home daemon. down makes it not answer.
	down := &atomic.Bool{}
	miniURL := serveRuns(t, mini.e, webserver.Caller{DeviceID: "d-mbp", Kind: string(wire.DeviceDaemon), Machine: "mbp"}, down)

	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	must(err)
	t.Cleanup(func() { m.Close() })
	d := poll.NewBook(poll.BookConfig{DB: m, Now: home.c.Now})
	project := provider.Project{Identifier: "FAKE", Title: "Fake project",
		Ref: wire.ProjectRef{Account: wire.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}}
	read := source.TrackerRead{Summary: project, FetchedAt: t0}
	for _, n := range []string{"1", "2", "3", "4"} {
		read.Items = append(read.Items, provider.Item{ID: "i" + n, Key: "FAKE-" + n, Title: "Fix door " + n, URL: "https://x/FAKE-" + n})
	}
	must(d.PutProject(t.Context(), read, nil))

	rows := &eventRows{}
	oplog := fleettest.Records(t, dir, webserver.RecordShapes(), home.c.Now)
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: rows})
	must(err)
	edit := func(s settings.Section, change func(map[string]any)) {
		t.Helper()
		_, err := set.Edit(t.Context(), byPerson, s, func(v map[string]any) error {
			change(v)
			return nil
		})
		must(err)
	}
	edit(settings.Projects, func(v map[string]any) {
		v["orca"] = map[string]any{"roots": map[string]any{project.Ref.StoreKey(): abs("/code/fake")}}
	})
	catalog := agentdir.NewCatalog(oplog, noAccounts{}, rows, device, home.c.Now)
	_, err = catalog.Put(context.Background(), wire.AgentDef{Name: "reviewer", CLI: "claude", Model: "opus", Effort: "high"}, byPerson)
	must(err)

	self := wire.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	_, port, err := net.SplitHostPort(strings.TrimPrefix(homeURL, "http://"))
	must(err)
	self.Port, err = strconv.Atoi(port)
	must(err)
	machines := fleet.NewRoster(filepath.Join(dir, "group.json"), &memSecrets{}, peer.New(http.DefaultClient), nil)
	must(machines.EnsureCreated(self))
	must(machines.Adopt(wire.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: wire.Group{ID: "g1", Home: "mbp",
		Members: []wire.GroupMember{self, {Machine: "mini", Host: miniURL, Roles: []string{"serve"}},
			{Machine: "gone", Host: "http://127.0.0.1:1", Roles: []string{"serve"}}},
		Devices: []wire.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: wire.DeviceDaemon, Machine: "mbp"}}}}))

	index := binding.NewIndex("mbp", nil)
	oplog.OnApply(func(ops []wire.StoreOp, _ int) { index.Apply(ops) })
	writer := session.NewWriter(rows, nil, nil, "mbp", "fritz", nil)
	board := work.NewBoard(work.Options{Docs: d, Settings: set, Rows: writer, Machine: device, Now: home.c.Now})
	binder := binding.NewBinder(binding.Options{Index: index, Settings: set, Now: home.c.Now,
		Records: fleet.NewCollection[wire.WorktreeBinding](oplog, wire.CollectionWorktreeBindings, device),
		Rows:    func(context.Context, event.Actor, wire.EventDraft) error { return nil }})
	desk := launch.NewDesk(launch.Options{Board: board, Settings: set, Agents: catalog, Binder: binder, Group: machines,
		Links: fleet.NewCollection[wire.AgentLink](oplog, wire.CollectionAgentLinks, device), Now: home.c.Now,
		PlanBook: func(string) (wire.Runbook, error) { return wire.Runbook{}, errors.New("no book") }})

	books := runbook.NewDefinitions(runbook.DefOptions{Settings: set, Rows: rows, Machine: "mbp", Agents: func() []string { return []string{"claude", "reviewer"} }})
	edit(settings.Projects, func(v map[string]any) {
		runtime := object(v, "runtime")
		runtime["agent"] = "claude"
		list := settings.DefaultRunbooks()
		list = append(list, wire.Runbook{ID: "mixed", Name: "Mixed", Steps: []wire.RunbookStep{
			{ID: "a", Name: "A", Agent: "reviewer", Prompt: "{done}"}, {ID: "b", Name: "B", Agent: "nobody", Prompt: "{done}"}}})
		runtime["runbooks"] = plain(list)
	})
	starter := runbook.NewStarter(runbook.StartOptions{Desk: desk, Board: board, Books: books})
	return &groupRig{home: home, mini: mini, down: down, machines: machines, books: books, starter: starter, edit: edit, must: must}
}

// abs makes a Unix path of a test absolute on each system.
func abs(path string) string {
	out, _ := filepath.Abs(path)
	return out
}

// TestStarter starts runs from the definitions, through the real routes of the engine of each machine.
func TestStarter(t *testing.T) {
	g := newGroupRig(t)
	home, mini, edit, starter, must := g.home, g.mini, g.edit, g.starter, g.must
	start := func(key string, a runbook.RunAsk) (wire.RunbookRun, error) {
		return starter.Start(t.Context(), byPerson, key, a)
	}

	// Each step takes its agent. An agent that does not exist runs the default agent.
	run, err := start("fake-1", runbook.RunAsk{Runbook: "mixed", Notes: "n", Origin: "cli"})
	must(err)
	run = home.run(t, run.ID)
	if run.Item.Key != "FAKE-1" || run.Title != "Fix door 1" || run.Notes != "n" || run.Origin != "cli" ||
		run.Place != wire.PlaceTab || run.WorkDir != abs("/code/fake/.wt/fake-1") {
		t.Fatalf("%+v", run)
	}
	if req := home.l.Last(); req.Agent != "claude" || req.Model != "opus" || req.Effort != "high" || req.Profile != "reviewer" {
		t.Fatalf("%+v", req)
	}
	home.done(t, run.ID, "a")
	if req := home.l.Last(); req.Profile != "claude" || req.Model != "" {
		t.Fatalf("%+v", req)
	}

	for _, tc := range []struct {
		name string
		key  string
		ask  runbook.RunAsk
		want string // a part of the error, or "place workDir runbook step" of the run
	}{
		{name: "the runbook Ship", key: "FAKE-2", want: "tab " + abs("/code/fake/.wt/fake-2") + " ship implement"},
		{name: "in a workspace, at a step", key: "FAKE-3", ask: runbook.RunAsk{In: "Workspace", At: "review"}, want: "  ship review"},
		{name: "Plan reads the repo in place", key: "FAKE-4", ask: runbook.RunAsk{Runbook: "plan"}, want: "tab  plan plan"},
		{name: "an open run", key: "FAKE-2", want: "FAKE-2 has the open run "},
		{name: "unknown step", key: "FAKE-1", ask: runbook.RunAsk{At: "x"}, want: "Ship has no step x."},
		{name: "unknown place", key: "FAKE-1", ask: runbook.RunAsk{In: "pane"}, want: "in is tab or workspace."},
		{name: "unknown runbook", key: "FAKE-1", ask: runbook.RunAsk{Runbook: "x"}, want: "There is no runbook x."},
		{name: "unknown item", key: "FAKE-9", want: "FAKE-9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, err := start(tc.key, tc.ask)
			if err != nil {
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatal(err)
				}
				return
			}
			run = home.run(t, run.ID)
			if got := string(run.Place) + " " + run.WorkDir + " " + run.Runbook.ID + " " + run.Current; got != tc.want {
				t.Fatalf("%q", got)
			}
		})
	}

	// The run goes to the machine of the sessions.
	edit(settings.Sessions, func(v map[string]any) { v["sessions"] = "mini" })
	run, err = start("FAKE-1", runbook.RunAsk{})
	must(err)
	mini.run(t, run.ID)
	if mini.l.Count() != 1 {
		t.Fatal(mini.l.Count())
	}

	// A project with no saved folder takes the root of the ask and saves it.
	edit(settings.Projects, func(v map[string]any) { delete(v, "orca") })
	for _, tc := range []struct{ key, root, want string }{
		{"FAKE-3", "", "FAKE has no saved Orca workspace."},
		{"FAKE-4", abs("/code/other"), abs("/code/other")},
	} {
		run, err = start(tc.key, runbook.RunAsk{Root: tc.root})
		if err == nil {
			run = mini.run(t, run.ID)
		}
		if got := fmt.Sprint(run.Repo, err); !strings.Contains(got, tc.want) {
			t.Fatal(tc.key, got)
		}
	}
}
