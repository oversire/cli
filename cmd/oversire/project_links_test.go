package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func linksAnswer(call wire.AppCall) wire.AppCallResult {
	b, _ := json.Marshal(wire.ProjectLinks{Project: "TREBI", Github: []string{"trebi-ai", "oversire/cli"}, Root: "/w",
		BranchTemplate: "{key}/{slug}", Missing: []string{"x/y"}})
	return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "TREBI links: trebi-ai, oversire/cli.", Data: b}
}

func TestProjectLinksShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = "/w/sub"
	app := appDaemon(t, c)
	app.answer = linksAnswer
	if err := c.dispatch(context.Background(), []string{"project", "links"}); err != nil {
		t.Fatal(err)
	}
	want := `TREBI links: trebi-ai, oversire/cli.
Project: TREBI
GitHub: trebi-ai, oversire/cli
Workspace folder: /w
Branch name: {key}/{slug}
Not linked: x/y
`
	if out.String() != want {
		t.Fatalf("got\n%s", out)
	}
	if call := app.last(t); call.Action != "project.links" || string(call.Args) != `{"dirs":["/w/sub"]}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if err := c.dispatch(context.Background(), []string{"project", "links", "trebi", "--json"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); string(call.Args) != `{"dirs":["/w/sub"],"project":"TREBI"}` {
		t.Fatal(string(call.Args))
	}
}

func TestProjectLinksAddRemove(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = "/w"
	app := appDaemon(t, c)
	app.answer = linksAnswer
	args := []string{"project", "links", "trebi", "--add", " trebi-ai/agent-wire/ ", "--add", "org", "--remove", "old/repo", "--branch", "{KEY}-{slug}", "--root", "/abs/dir"}
	if err := c.dispatch(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	call := app.last(t)
	if call.Action != "project.setLinks" || app.count() != 1 {
		t.Fatal(call.Action, app.count())
	}
	var got map[string]any
	json.Unmarshal(call.Args, &got)
	absDir, _ := filepath.Abs("/abs/dir")
	want := map[string]any{"project": "TREBI", "add": []any{"trebi-ai/agent-wire", "org"}, "remove": []any{"old/repo"},
		"branchTemplate": "{KEY}-{slug}", "root": absDir}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if !strings.Contains(out.String(), "Project: TREBI") {
		t.Fatal(out)
	}

	// A relative root becomes absolute.
	c.wd = "/w"
	if err := c.dispatch(context.Background(), []string{"project", "links", "trebi", "--root", "rel/dir"}); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(app.last(t).Args, &got)
	if r, _ := got["root"].(string); !filepath.IsAbs(r) || !strings.HasSuffix(r, filepath.FromSlash("/rel/dir")) {
		t.Fatal(got)
	}
}

func TestProjectLinksSetNone(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = linksAnswer
	run := func(args ...string) map[string]any {
		t.Helper()
		if err := c.dispatch(context.Background(), append([]string{"project", "links", "TREBI"}, args...)); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		json.Unmarshal(app.last(t).Args, &got)
		return got
	}
	if got := run("--set", "a, b/c"); !reflect.DeepEqual(got, map[string]any{"project": "TREBI", "set": []any{"a", "b/c"}}) {
		t.Fatalf("%v", got)
	}
	if got := run("--none", "--root", "none", "--branch", "none"); !reflect.DeepEqual(got,
		map[string]any{"project": "TREBI", "set": []any{}, "root": "", "branchTemplate": ""}) {
		t.Fatalf("%v", got)
	}
}

func TestProjectLinksBadFlags(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = linksAnswer
	for _, args := range [][]string{
		{"--add", "a/b/c"}, {"--add", "a b"}, {"--add", ""}, {"--remove", "a/b c"}, {"--set", "a,,b"},
		{"--set", "a", "--none"}, {"--set", "a", "--add", "b"}, {"--none", "--remove", "b"},
		{"--root", ""}, {"--branch", ""}, {"BIG", "OTHER"}, {"--project", "OTHER", "BIG", "--add", "a"}, {"--nope"},
	} {
		err := c.dispatch(context.Background(), append([]string{"project", "links"}, args...))
		if exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("a bad call reached the app")
	}
}

func TestProjectLinksNoProjectReadsFirst(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.wd = "/w"
	app := appDaemon(t, c)
	app.answer = linksAnswer
	if err := c.dispatch(context.Background(), []string{"project", "links", "--add", "org"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 2 || app.calls[0].Action != "project.links" || app.calls[1].Action != "project.setLinks" ||
		string(app.calls[1].Args) != `{"add":["org"],"project":"TREBI"}` {
		t.Fatal(app.calls)
	}
	// An app that refuses the read stops the change.
	app.calls = nil
	answerWith(app, wire.AppCallFailed, "No project matches here. Pass --project.", "")
	err := c.dispatch(context.Background(), []string{"project", "links", "--add", "org"})
	if exitCode(err) != 1 || app.count() != 1 {
		t.Fatal(err, app.count())
	}
}

func TestUsageHasProjectLinks(t *testing.T) {
	if !usageHas("project", "links") || !strings.Contains(projectUsage, "oversire project links") {
		t.Fatal("usage has no project links")
	}
}

func TestProjectLinkNormalizes(t *testing.T) {
	for in, want := range map[string]string{" trebi-ai/agent-wire/ ": "trebi-ai/agent-wire", "org": "org", "A.b_c-d/e": "A.b_c-d/e"} {
		if got, err := projectLink(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"a/b/c", "a b", "", "a/b c", "/", "a//b"} {
		if _, err := projectLink(in); err == nil {
			t.Errorf("%q is valid", in)
		}
	}
}
