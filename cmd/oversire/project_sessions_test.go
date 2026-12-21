package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverAction("project.sessions", "project sessions")
	coverAction("project.setSessions", "project sessions")
}

func sessionsAnswer(openIn string, root any) func(wire.AppCall) wire.AppCallResult {
	return func(call wire.AppCall) wire.AppCallResult {
		b, _ := json.Marshal(map[string]any{"project": "CAR", "openIn": openIn, "root": root, "group": ".wt/{key}"})
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "line", Data: b}
	}
}

func TestProjectSessionsShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = "/w/sub"
	app := appDaemon(t, c)
	app.answer = sessionsAnswer("tab", "/w/car")
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"project", "sessions"}); err != nil {
		t.Fatal(err)
	}
	want := `line
Sessions open in: tab
One tab for each epic in the main workspace, one pane for each session. The code goes to .wt/{key}.
Workspace: /w/car
`
	if out.String() != want {
		t.Fatalf("got\n%s", out)
	}
	// With no project, the app takes the project of the folder.
	if call := app.last(t); call.Action != "project.sessions" || string(call.Args) != `{"dirs":["/w/sub"]}` {
		t.Fatal(call.Action, string(call.Args))
	}
	out.Reset()
	app.answer = sessionsAnswer("workspace", nil)
	if err := c.dispatch(ctx, []string{"project", "sessions", "car"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"dirs":["/w/sub"],"project":"CAR"}` {
		t.Fatal(string(app.last(t).Args))
	}
	if want := "Sessions open in: own Orca workspace\nEach session gets its own Orca card. The code goes to .wt/{key}.\n" +
		"Workspace: none. Set it with: oversire project links --root DIR\n"; out.String() != "line\n"+want {
		t.Fatalf("got\n%s", out)
	}
}

func TestProjectSessionsSet(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = "/w/sub"
	app := appDaemon(t, c)
	app.answer = sessionsAnswer("tab", "/w/car")
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"project", "sessions", "car", "--open-in", "Workspace"}); err != nil {
		t.Fatal(err)
	}
	call := app.last(t)
	if call.Action != "project.setSessions" || app.count() != 1 || string(call.Args) != `{"openIn":"workspace","project":"CAR"}` {
		t.Fatal(call.Action, app.count(), string(call.Args))
	}
	if !strings.Contains(out.String(), "Sessions open in: tab") {
		t.Fatal(out.String())
	}
	// With no project, the folder picks it: a read, then the change.
	if err := c.dispatch(ctx, []string{"project", "sessions", "--open-in", "tab"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 3 || app.calls[1].Action != "project.sessions" || app.calls[2].Action != "project.setSessions" ||
		string(app.calls[2].Args) != `{"openIn":"tab","project":"CAR"}` {
		t.Fatal(app.calls)
	}
	if err := c.dispatch(ctx, []string{"project", "sessions", "--project", "CAR", "--open-in", "tab"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"openIn":"tab","project":"CAR"}` || app.count() != 4 {
		t.Fatal(string(app.last(t).Args), app.count())
	}
}

func TestProjectSessionsBadPlace(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = sessionsAnswer("tab", "/w/car")
	for _, args := range [][]string{
		{"--open-in", "card"}, {"--open-in", ""}, {"BIG", "OTHER"},
		{"--project", "OTHER", "BIG", "--open-in", "tab"}, {"--nope"}, {"car", "other"},
	} {
		err := c.dispatch(context.Background(), append([]string{"project", "sessions"}, args...))
		if exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("a bad call reached the app")
	}
}

func TestUsageHasProjectSessions(t *testing.T) {
	if !usageHas("project", "sessions") || !strings.Contains(projectUsage, "oversire project sessions") {
		t.Fatal("usage has no project sessions")
	}
}

// OVERSIRE-1077: --agent and --model set the agent of the sessions of a project and its model.
func TestProjectSessionsAgentModel(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = "/w/sub"
	app := appDaemon(t, c)
	app.answer = func(call wire.AppCall) wire.AppCallResult {
		b, _ := json.Marshal(map[string]any{"project": "CAR", "openIn": "tab", "root": "/w/car", "group": ".wt/{key}",
			"agent": "orca:opencode", "model": "opencode-go/deepseek-v4.1-flash"})
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "line", Data: b}
	}
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"project", "sessions", "car", "--agent", "orca:opencode", "--model", "opencode-go/deepseek-v4.1-flash"}); err != nil {
		t.Fatal(err)
	}
	call := app.last(t)
	if call.Action != "project.setSessions" || app.count() != 1 ||
		string(call.Args) != `{"agent":"orca:opencode","model":"opencode-go/deepseek-v4.1-flash","project":"CAR"}` {
		t.Fatal(call.Action, app.count(), string(call.Args))
	}
	for _, want := range []string{"Agent: orca:opencode\n", "Model: opencode-go/deepseek-v4.1-flash\n"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no %q in\n%s", want, out.String())
		}
	}
	// default clears a value. The place flag goes in the same call.
	if err := c.dispatch(ctx, []string{"project", "sessions", "--project", "CAR", "--agent", "default", "--open-in", "tab"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"agent":"","openIn":"tab","project":"CAR"}` || app.count() != 2 {
		t.Fatal(string(app.last(t).Args), app.count())
	}
	// With no project, the folder picks it: a read, then the change.
	if err := c.dispatch(ctx, []string{"project", "sessions", "--model", "default"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 4 || app.calls[2].Action != "project.sessions" || app.calls[3].Action != "project.setSessions" ||
		string(app.calls[3].Args) != `{"model":"","project":"CAR"}` {
		t.Fatal(app.calls)
	}
	// An empty value is a usage error. The app gets no call.
	n := app.count()
	for _, args := range [][]string{{"--agent", ""}, {"--model", ""}} {
		if err := c.dispatch(ctx, append([]string{"project", "sessions", "car"}, args...)); exitCode(err) != 2 {
			t.Fatalf("%v: exit %d", args, exitCode(err))
		}
	}
	if app.count() != n {
		t.Fatal("a usage error reached the app")
	}
	if !strings.Contains(projectUsage, "[--agent A|default] [--model M|default]") || !strings.Contains(projectHelp, "[--agent A|default]") {
		t.Fatal("the usage does not name --agent and --model")
	}
}
