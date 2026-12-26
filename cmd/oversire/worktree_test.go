package main

import (
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/code/binding"
	coreapp "github.com/oversire/cli/internal/core/app"
)

func TestWorktreeLs(t *testing.T) {
	c, out, _ := rtSetup(t, map[string]any{"GET /v1/worktrees": binding.WorktreesPage{Worktrees: []binding.WorktreeInfo{
		{Path: "/w/.wt/a/oversire", Repo: "oversire", Branch: "oversire-1", Base: "main", Uncommitted: 2, Ahead: 3,
			Guess: &binding.WorktreeGuess{Key: "OVERSIRE-1", From: "branch"}}}}})
	if err := c.worktree(context.Background(), []string{"ls"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"REPO", "oversire-1", "OVERSIRE-1 (branch)", "/w/.wt/a/oversire"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	out.Reset()
	if err := c.worktree(context.Background(), []string{"ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page binding.WorktreesPage
	if err := json.Unmarshal([]byte(out.String()), &page); err != nil || len(page.Worktrees) != 1 {
		t.Fatalf("json: %v\n%s", err, out)
	}
}

func TestWorktreeBindings(t *testing.T) {
	b := binding.WorktreeBinding{Key: "OVERSIRE-1", Machine: "mbp", Root: "/w", Group: ".wt/oversire-1", Branch: "oversire-1", Mode: binding.WorktreeOwn, Source: "app"}
	c, out, d := rtSetup(t, map[string]any{"GET /v1/worktree-bindings": binding.WorktreeBindingsPage{Bindings: []binding.WorktreeBinding{b}}})
	if err := c.worktree(context.Background(), []string{"bindings"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.last(); r != "GET /v1/worktree-bindings" || !strings.Contains(out.String(), b.Dir()) {
		t.Fatal(r, out)
	}
	if err := c.worktree(context.Background(), []string{"bindings", "--key", "oversire-1"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.last(); r != "GET /v1/worktree-bindings?key=OVERSIRE-1" {
		t.Fatal(r)
	}
	if err := c.worktree(context.Background(), []string{"bindings", "--dir", "/w/.wt/oversire-1/cli"}); err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs("/w/.wt/oversire-1/cli")
	if r, _ := d.last(); r != "GET /v1/worktree-bindings?dir="+url.QueryEscape(abs) {
		t.Fatal(r)
	}
	n := len(d.reqs)
	for _, args := range [][]string{{"bindings", "--key", "A-1", "--dir", "/x"}, {"bindings", "--key", "nope"}, {"bindings", "extra"}} {
		if err := c.worktree(context.Background(), args); codeOf(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(d.reqs) != n {
		t.Fatal("a usage error called the daemon")
	}
}

func TestWorktreeRm(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call appCall) coreapp.AppCallResult {
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "Removed 2 things of OVERSIRE-1."}
	}
	if err := c.worktree(context.Background(), []string{"rm", "oversire-1"}); err != nil {
		t.Fatal(err)
	}
	call := app.last(t)
	if call.Action != "worktree.remove" || string(call.Args) != `{"key":"OVERSIRE-1"}` {
		t.Fatalf("%s %s", call.Action, call.Args)
	}
	if !strings.Contains(out.String(), "Removed 2 things of OVERSIRE-1.") {
		t.Fatal(out)
	}
	if err := c.worktree(context.Background(), []string{"rm", "OVERSIRE-1", "--force", "--line", "a", "--line", "b"}); err != nil {
		t.Fatal(err)
	}
	if got := app.args(t); got["force"] != true || len(got["lines"].([]any)) != 2 {
		t.Fatalf("%v", got)
	}
	app.answer = func(call appCall) coreapp.AppCallResult {
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "2 cleanup lines of OVERSIRE-1.",
			Data: json.RawMessage(`{"items":{"OVERSIRE-1":[{"id":"card|c","kind":"card","title":"Orca card \"c\"","detail":"Folder workspace.","safe":true,"removable":true},` +
				`{"id":"pr|a/b#3","kind":"pr","title":"PR #3 is still open","detail":"a/b","safe":false,"removable":false}]}}`)}
	}
	out.Reset()
	if err := c.worktree(context.Background(), []string{"rm", "OVERSIRE-1", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "worktree.lines" || string(call.Args) != `{"key":"OVERSIRE-1"}` {
		t.Fatalf("%s %s", call.Action, call.Args)
	}
	for _, want := range []string{"2 cleanup lines of OVERSIRE-1.", "card|c   yes", "pr|a/b#3  stays"} {
		if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	answerWith(app, coreapp.AppCallOK, "", `{"items":{"A-5":[{"id":"e"}],"A-3":[{"id":"c"}],"A-1":[{"id":"a"}],"A-4":[{"id":"d"}],"A-2":[{"id":"b"}]}}`)
	for range 20 { // a random order can be right by chance
		out.Reset()
		if err := c.worktree(context.Background(), []string{"rm", "A-1", "--dry-run"}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(regexp.MustCompile(`(?m)^[a-e]\b`).FindAllString(out.String(), -1), ""); got != "abcde" {
			t.Fatalf("the order of the items is %q in:\n%s", got, out)
		}
	}
	n := app.count()
	for _, args := range [][]string{{"rm"}, {"rm", "nokey"}, {"rm", "A-1", "--line", ""}, {"rm", "A-1", "B-2"}, {"rm", "A-1", "--dry-run", "--force"}} {
		if err := c.worktree(context.Background(), args); codeOf(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestWorktreeRmForceHumanOnly(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call appCall) coreapp.AppCallResult {
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallNotAllowed, Summary: "An agent cannot run worktree.remove. Ask the user to run it."}
	}
	err := c.worktree(context.Background(), []string{"rm", "OVERSIRE-1", "--force", "--harness", "claude", "--session", "s1"})
	if codeOf(err) != 1 || !strings.Contains(err.Error(), "An agent cannot run worktree.remove") {
		t.Fatalf("%v", err)
	}
	if got := app.last(t); got.Agent != "claude s1" {
		t.Fatalf("agent %q", got.Agent)
	}
}

// OVERSIRE-1313: worktree ls --all runs worktree.list and names each machine that gives no worktrees.
func TestWorktreeListAll(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	data, err := json.Marshal(binding.GroupWorktrees{Machines: []binding.MachineWorktrees{
		{Machine: "mbp", Worktrees: []binding.WorktreeInfo{{Path: "/code/fake/.wt/fake-1", Repo: "fake", Branch: "fake-1", Ahead: 2}}},
		{Machine: "mini", Offline: true}, {Machine: "mba", TooOld: true}}})
	if err != nil {
		t.Fatal(err)
	}
	app.answer = func(call appCall) coreapp.AppCallResult {
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "Worktrees: 1. Machines: 3.", Data: data}
	}
	if err := c.dispatch(t.Context(), []string{"worktree", "ls", "--all"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "worktree.list" {
		t.Fatal(call.Action)
	}
	for _, want := range []string{"mbp ", "/code/fake/.wt/fake-1", "mini is offline.", "The daemon on mba is too old."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
}
