package runbook

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func fixtures(t *testing.T, kind string) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "contract", "fixtures", kind, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures for %s: %v", kind, err)
	}
	out := map[string][]byte{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(p)] = data
	}
	return out
}

func TestFixturesAreValid(t *testing.T) {
	for name, data := range fixtures(t, "runbook") {
		var b wire.Runbook
		if err := json.Unmarshal(data, &b); err != nil {
			t.Fatal(name, err)
		}
		if p := Validate(b); len(p) > 0 {
			t.Errorf("runbook/%s: %+v", name, p)
		}
	}
	for name, data := range fixtures(t, "runbook-start") {
		var s wire.RunbookStart
		if err := json.Unmarshal(data, &s); err != nil {
			t.Fatal(name, err)
		}
		if p := validateStart(s); len(p) > 0 {
			t.Errorf("runbook-start/%s: %+v", name, p)
		}
	}
}

func TestValidate(t *testing.T) {
	ok := func(id string) wire.RunbookStep {
		return wire.RunbookStep{ID: id, Name: id, Agent: "claude", Prompt: "Do {key}. Then run {done}."}
	}
	review := func(id, fix string, rounds int) wire.RunbookStep {
		s := ok(id)
		s.Review = &wire.Review{Fix: fix, Rounds: rounds}
		return s
	}
	with := func(s wire.RunbookStep, f func(*wire.RunbookStep)) wire.RunbookStep { f(&s); return s }
	cases := []struct {
		name  string
		b     wire.Runbook
		wants []string // "step: text part"
	}{
		{"good", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{ok("a"), review("b", "c", 2), ok("c")}}, nil},
		{"no name and no step", wire.Runbook{}, []string{": has no name", ": has no steps"}},
		{"bad id", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{ok("Plan_1")}}, []string{"Plan_1: must use only"}},
		{"same id", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{ok("a"), ok("a")}}, []string{"a: two steps have the id a"}},
		{"no done", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{with(ok("a"), func(s *wire.RunbookStep) { s.Prompt = "Do {key}." })}}, []string{"a: has no {done}"}},
		{"unknown placeholder", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{with(ok("a"), func(s *wire.RunbookStep) { s.Prompt += " {branch} {Key}" })}}, []string{"a: {branch} is not a placeholder", "a: {Key} is not a placeholder"}},
		{"first pauses", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{with(ok("a"), func(s *wire.RunbookStep) { s.PauseBefore = true })}}, []string{"a: first step cannot pause"}},
		{"rounds", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{review("a", "b", 6), ok("b"), review("c", "d", -1), ok("d")}}, []string{"a: rounds must be 0 to 5", "c: rounds must be 0 to 5"}},
		{"fix before", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{ok("b"), review("a", "b", 1)}}, []string{"a: must be a step after"}},
		{"no fix step", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{review("a", "x", 1)}}, []string{"a: must be a step after"}},
		{"fix is a review", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{review("a", "b", 1), review("b", "c", 1), ok("c")}}, []string{"a: cannot be a review"}},
		{"one fix for two reviews", wire.Runbook{Name: "A", Steps: []wire.RunbookStep{review("a", "c", 1), review("b", "c", 1), ok("c")}}, []string{"b: c is the fix step of a already"}},
	}
	for _, c := range cases {
		got := Validate(c.b)
		if len(got) != len(c.wants) {
			t.Errorf("%s: %+v", c.name, got)
			continue
		}
		for i, w := range c.wants {
			step, text, _ := strings.Cut(w, ": ")
			if got[i].Step != step || !strings.Contains(got[i].Text, text) {
				t.Errorf("%s: %+v, want %s", c.name, got[i], w)
			}
		}
	}
}

func TestValidateStart(t *testing.T) {
	s := wire.RunbookStart{Runbook: linear(), Agents: map[string]wire.AgentLaunch{"claude": {CLI: "claude"}}, StartAt: "ship"}
	got := validateStart(s)
	want := []Problem{
		{Text: "The start needs an item with a key."},
		{Text: "The start needs a repo."},
		{Step: "ship", Text: `The runbook has no step "ship" to start at.`},
		{Step: "build", Text: `The agent "claude-max" is not in the agents of the start.`},
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%+v, want %+v", got[i], want[i])
		}
	}
	data, _ := json.Marshal(Problem{Text: "x"})
	if string(data) != `{"step":"","text":"x"}` {
		t.Fatal(string(data))
	}
}

func TestStartRefusesABadTab(t *testing.T) {
	tab := &wire.LaunchTab{Key: "epic:e1", Title: "DIS · Discovery v0"}
	cases := []struct {
		name  string
		set   func(s *wire.RunbookStart)
		wants []string
	}{
		{"tab", func(s *wire.RunbookStart) { s.Place, s.Tab, s.WorkDir = wire.PlaceTab, tab, "/r/app/.wt/oversire-341" }, nil},
		{"workspace", func(s *wire.RunbookStart) { s.Place = wire.PlaceWorkspace }, nil},
		{"bad place", func(s *wire.RunbookStart) { s.Place = "pane" }, []string{`The place "pane" is not tab or workspace.`}},
		{"tab with no place", func(s *wire.RunbookStart) { s.Tab = tab }, []string{"tab and workDir need the place tab."}},
		{"workDir with no place", func(s *wire.RunbookStart) { s.WorkDir = "/r/app/.wt/oversire-341" }, []string{"tab and workDir need the place tab."}},
		{"tab in a workspace", func(s *wire.RunbookStart) { s.Place, s.Tab = wire.PlaceWorkspace, tab }, []string{"tab and workDir need the place tab."}},
		{"tab place with no tab", func(s *wire.RunbookStart) { s.Place = wire.PlaceTab }, []string{"place tab needs a tab."}},
		{"relative workDir", func(s *wire.RunbookStart) { s.Place, s.Tab, s.WorkDir = wire.PlaceTab, tab, "r/.wt/oversire-341" }, []string{"workDir is not an absolute path."}},
		{"tab with no key", func(s *wire.RunbookStart) { s.Place, s.Tab = wire.PlaceTab, &wire.LaunchTab{Title: "DIS"} }, []string{"tab needs a key and a title."}},
		{"tab with no title", func(s *wire.RunbookStart) { s.Place, s.Tab = wire.PlaceTab, &wire.LaunchTab{Key: "epic:e1"} }, []string{"tab needs a key and a title."}},
	}
	for _, c := range cases {
		s := wire.RunbookStart{Item: item, Repo: "/r/app", Runbook: linear(), Agents: map[string]wire.AgentLaunch{"claude": {CLI: "claude"}, "claude-max": {CLI: "claude"}}}
		c.set(&s)
		var got []string
		for _, p := range validateStart(s) {
			got = append(got, p.Text)
		}
		if len(got) != len(c.wants) {
			t.Errorf("%s: %+v, want %q", c.name, got, c.wants)
			continue
		}
		for i, w := range c.wants {
			if got[i] != w {
				t.Errorf("%s: %q, want %q", c.name, got[i], w)
			}
		}
	}
	// The engine refuses the start and tells the problems.
	g := newRig(t, "")
	_, err := g.e.Start(context.Background(), wire.RunbookStart{Item: item, Repo: "/r/app", Runbook: linear(), Agents: agents, Place: wire.PlaceTab})
	var e *Error
	if !errors.As(err, &e) || e.Kind != server.Invalid || len(e.Problems) != 1 || e.Problems[0].Text != "place tab needs a tab." {
		t.Fatalf("start: %v %+v", err, e)
	}
	if g.l.count() != 0 {
		t.Fatal("a refused start launched a step")
	}
}

func TestStartRefusesRuntimeAgentWithCommand(t *testing.T) {
	ok := wire.AgentLaunch{CLI: "opencode", Profile: "orca:opencode", RuntimeAgent: "opencode", Model: "opencode-go/deepseek-v4.1-flash"}
	start := func(a wire.AgentLaunch) wire.RunbookStart {
		return wire.RunbookStart{Item: item, Repo: "/r/app", Runbook: linear(), Agents: map[string]wire.AgentLaunch{"claude": {CLI: "claude"}, "claude-max": a}}
	}
	problems := func(s wire.RunbookStart) []string {
		var out []string
		for _, p := range validateStart(s) {
			out = append(out, p.Text)
		}
		return out
	}
	if got := problems(start(ok)); len(got) != 0 {
		t.Fatalf("an agent kind with a model is valid: %+v", got)
	}
	// Each field that the runtime cannot use is a problem. All together are one problem.
	set := map[string]func(*wire.AgentLaunch){
		"command": func(a *wire.AgentLaunch) { a.Command = "opencode" },
		"env":     func(a *wire.AgentLaunch) { a.Env = map[string]string{"K": "v"} },
		"envSecrets": func(a *wire.AgentLaunch) {
			a.EnvSecrets = map[string]wire.AgentSecretRef{"S": {Agent: "opencode", Scope: wire.AgentSecretShared}}
		},
		"definedAccount": func(a *wire.AgentLaunch) { a.DefinedAccount = "opencode:ada" },
	}
	for name, f := range set {
		a := ok
		f(&a)
		if want := []string{"The agent claude-max: an agent kind of the runtime takes no " + name + "."}; !slices.Equal(problems(start(a)), want) {
			t.Errorf("%s: %+v, want %q", name, problems(start(a)), want)
		}
	}
	a := ok
	for _, f := range set {
		f(&a)
	}
	want := []string{"The agent claude-max: an agent kind of the runtime takes no command, env, envSecrets, definedAccount."}
	if got := problems(start(a)); !slices.Equal(got, want) {
		t.Fatalf("all fields: %+v, want %q", got, want)
	}
	// An OverSire agent keeps its command and its account: the rule is for an agent kind of the runtime only.
	plain := ok
	plain.RuntimeAgent, plain.CLI, plain.Command, plain.DefinedAccount = "", "gemini", "gemini-work", "gemini:ada"
	if got := problems(start(plain)); len(got) != 0 {
		t.Fatalf("an OverSire agent with a command is valid: %+v", got)
	}
	// The engine refuses the start and tells the problem.
	g := newRig(t, "")
	a = ok
	set["command"](&a)
	_, err := g.e.Start(context.Background(), start(a))
	var e *Error
	if !errors.As(err, &e) || e.Kind != server.Invalid || len(e.Problems) != 1 || e.Problems[0].Text != "The agent claude-max: an agent kind of the runtime takes no command." {
		t.Fatalf("start: %v %+v", err, e)
	}
	if g.l.count() != 0 {
		t.Fatal("a refused start launched a step")
	}
}

func TestRender(t *testing.T) {
	r := &wire.RunbookRun{ID: "rb_0a1b2c3d", Item: item, Title: "Retry a sync", Notes: "Keep the API.", Runbook: small(2),
		Steps: []wire.StepRun{
			{Step: "implement", Round: 1, State: wire.StepComplete, Note: "Store first.", Ended: &t0},
			{Step: "review", Round: 1, State: wire.StepGaps, Note: "No test.", Ended: &t0},
			{Step: "fixes", Round: 1, State: wire.StepComplete, Ended: &t0},
			{Step: "review", Round: 2, State: wire.StepGaps, Note: "Still no test.", Ended: &t0},
			{Step: "fixes", Round: 2, State: wire.StepWorking, Note: "not ended"},
		}}
	step := wire.RunbookStep{ID: "fixes", Prompt: "{key} {url} {title} {item} {workspace} {project} {round} {group} {worktree} {branch} {done} | {notes}"}
	got := render(r, step, 2, "")
	want := "OVERSIRE-341 https://app.plane.so/ocral/browse/OVERSIRE-341/ Retry a sync i1 ocral OVERSIRE 2 .wt/oversire-341 .wt/oversire-341 {branch} " +
		"oversire step done --run rb_0a1b2c3d --step fixes | Keep the API.; Implement: Store first.; Review Implementation: No test.; Review Implementation (round 2): Still no test."
	if got != want {
		t.Fatalf("\n%s\n%s", got, want)
	}
	r.Title = ""
	if got := render(r, wire.RunbookStep{Prompt: "{title}"}, 1, ""); got != "OVERSIRE-341" {
		t.Fatal(got)
	}
}

func TestRenderGroupUsesBinding(t *testing.T) {
	r := &wire.RunbookRun{ID: "rb_1", Item: item, Runbook: small(2)}
	step := wire.RunbookStep{Prompt: "{group} {worktree}"}
	if got := render(r, step, 1, "elsewhere/quick"); got != "elsewhere/quick elsewhere/quick" {
		t.Fatal(got)
	}
	if got := render(r, step, 1, ""); got != ".wt/oversire-341 .wt/oversire-341" {
		t.Fatal(got)
	}
}
