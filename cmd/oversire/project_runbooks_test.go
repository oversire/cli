package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverAction("project.runbooks", "project runbooks")
	coverAction("project.setRunbooks", "project runbooks")
}

func runbooksAnswer(call wire.AppCall) wire.AppCallResult {
	b, _ := json.Marshal(wire.ProjectRunbooks{Project: "CAR", Plan: "plan", Ship: "ship", NoSpec: "plan"})
	return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "CAR plans with Plan and ships with Ship. An item with no spec: plan it first.", Data: b}
}

func TestProjectRunbooksShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = "/w/sub"
	app := appDaemon(t, c)
	app.answer = runbooksAnswer
	if err := c.dispatch(context.Background(), []string{"project", "runbooks"}); err != nil {
		t.Fatal(err)
	}
	want := `CAR plans with Plan and ships with Ship. An item with no spec: plan it first.
Plan with: plan
Ship with: ship
An item with no spec: plan it first
One session agent: default
`
	if out.String() != want {
		t.Fatalf("got\n%s", out)
	}
	// With no project, the app takes the project of the folder.
	if call := app.last(t); call.Action != "project.runbooks" || string(call.Args) != `{"dirs":["/w/sub"]}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if err := c.dispatch(context.Background(), []string{"project", "runbooks", "car", "--json"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); string(call.Args) != `{"dirs":["/w/sub"],"project":"CAR"}` {
		t.Fatal(string(call.Args))
	}
}

func TestProjectRunbooksSet(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = "/w/sub"
	app := appDaemon(t, c)
	app.answer = runbooksAnswer
	if err := c.dispatch(context.Background(), []string{"project", "runbooks", "car", "--plan", "plan", "--no-spec", "hold", "--agent", "default"}); err != nil {
		t.Fatal(err)
	}
	call := app.last(t)
	if call.Action != "project.setRunbooks" || app.count() != 1 {
		t.Fatal(call.Action, app.count())
	}
	// The args are flat. `default` sends an empty value.
	if string(call.Args) != `{"agent":"","noSpec":"hold","plan":"plan","project":"CAR"}` {
		t.Fatal(string(call.Args))
	}
	if !strings.Contains(out.String(), "Plan with: plan") {
		t.Fatal(out)
	}
	if err := c.dispatch(context.Background(), []string{"project", "runbooks", "--project", "CAR", "--ship", "default"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"project":"CAR","ship":""}` {
		t.Fatal(string(app.last(t).Args))
	}
	// With no project, the folder picks it: a read, then the change.
	if err := c.dispatch(context.Background(), []string{"project", "runbooks", "--plan", "mine", "--agent", "codex"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 4 || app.calls[2].Action != "project.runbooks" || app.calls[3].Action != "project.setRunbooks" ||
		string(app.calls[3].Args) != `{"agent":"codex","plan":"mine","project":"CAR"}` {
		t.Fatal(app.calls)
	}
}

func TestProjectRunbooksBadNoSpec(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = runbooksAnswer
	for _, args := range [][]string{
		{"--no-spec", "later"}, {"--no-spec", ""}, {"--plan", ""}, {"--ship", ""}, {"--agent", ""},
		{"BIG", "OTHER"}, {"--project", "OTHER", "BIG", "--plan", "plan"}, {"--nope"}, {"car", "other"},
	} {
		err := c.dispatch(context.Background(), append([]string{"project", "runbooks"}, args...))
		if exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("a bad call reached the app")
	}
}

func TestUsageHasProjectRunbooks(t *testing.T) {
	if !usageHas("project", "runbooks") || !strings.Contains(projectUsage, "oversire project runbooks") {
		t.Fatal("usage has no project runbooks")
	}
}
