package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverAction("project.artifacts", "project artifacts")
	coverAction("project.setArtifacts", "project artifacts")
}

func artifactsAnswer(call wire.AppCall) wire.AppCallResult {
	target := "claude:btd"
	b, _ := json.Marshal(map[string]any{"project": "ACME", "target": target, "label": "Claude · BTD"})
	return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "New artifacts of ACME go to Claude · BTD.", Data: b}
}

func TestProjectArtifactsCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = artifactsAnswer
	if err := c.dispatch(context.Background(), []string{"project", "artifacts", "acme"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "project.artifacts" || string(call.Args) != `{"project":"ACME"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if want := "New artifacts of ACME go to Claude · BTD.\nProject: ACME\nArtifacts go to: Claude · BTD (claude:btd)\n"; out.String() != want {
		t.Fatalf("got\n%s", out)
	}

	for to, want := range map[string]string{"mac": "mac", "none": "none", "claude:btd": "claude:btd"} {
		if err := c.dispatch(context.Background(), []string{"project", "artifacts", "--project", "ACME", "--to", to}); err != nil {
			t.Fatal(err)
		}
		call := app.last(t)
		if call.Action != "project.setArtifacts" || string(call.Args) != `{"project":"ACME","to":"`+want+`"}` {
			t.Fatal(call.Action, string(call.Args))
		}
	}
	// The JSON answer of the app call.
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"project", "artifacts", "ACME", "--json"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"label": "Claude · BTD"`) || strings.Contains(out.String(), "Artifacts go to:") {
		t.Fatal(out.String())
	}
	// An app that refuses stops with exit 1.
	answerWith(app, wire.AppCallFailed, "to is mac, claude:<name> or none.", "")
	err := c.dispatch(context.Background(), []string{"project", "artifacts", "ACME", "--to", "claude:btd"})
	if exitCode(err) != 1 {
		t.Fatal(err)
	}
	// Trebi is no longer a target: the command stops before the app.
	calls := app.count()
	err = c.dispatch(context.Background(), []string{"project", "artifacts", "ACME", "--to", "trebi"})
	if exitCode(err) != 2 || app.count() != calls {
		t.Fatalf("trebi: %v (calls %d)", err, app.count())
	}
}

func TestProjectArtifactsBadTarget(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = artifactsAnswer
	for _, args := range [][]string{
		{"--to", "cloud"}, {"--to", "claude"}, {"--to", "claude:"}, {"--to", "claude:BTD"}, {"--to", "login"}, {"--to", "mac ", ""},
		{"ACME", "OTHER"}, {"--project", "OTHER", "ACME", "--to", "mac"}, {"--nope"},
	} {
		var a []string
		if len(args) > 0 && args[0] != "" {
			a = args
		}
		if err := c.dispatch(context.Background(), append([]string{"project", "artifacts"}, a...)); exitCode(err) != 2 {
			t.Errorf("%v: %v", a, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("a bad target sends nothing", app.count())
	}
}

func TestUsageHasProjectArtifacts(t *testing.T) {
	if !usageHas("project", "artifacts") || !strings.Contains(projectUsage, "oversire project artifacts") {
		t.Fatal("usage has no project artifacts")
	}
}
