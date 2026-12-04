package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverAction("pr.list", "pr ls")
	coverAction("pr.get", "pr show")
	coverAction("pr.approve", "pr approve")
	coverAction("pr.requestChanges", "pr request-changes")
	coverAction("pr.comment", "pr comment")
	coverAction("pr.merge", "pr merge")
	coverAction("pr.close", "pr close")
	coverAction("pr.deleteBranch", "pr delete-branch")
}

func prRun(t *testing.T, c *cli, args ...string) error {
	t.Helper()
	return c.dispatch(context.Background(), append([]string{"pr"}, args...))
}

func TestPRMergeMethod(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "o/r#5 is merged (rebase).", `null`)
	if err := prRun(t, c, "merge", "5", "--repo", "o/r", "--method", "rebase"); err != nil {
		t.Fatal(err)
	}
	if got := app.last(t).Action; got != "pr.merge" {
		t.Fatal(got)
	}
	a := app.args(t)
	if a["repo"] != "o/r" || a["number"] != float64(5) || a["method"] != "rebase" {
		t.Fatalf("%v", a)
	}
	if strings.TrimSpace(out.String()) != "o/r#5 is merged (rebase)." {
		t.Fatal(out.String())
	}

	// No --method sends no method: the app takes squash.
	if err := prRun(t, c, "merge", "#6", "--repo", "o/r"); err != nil {
		t.Fatal(err)
	}
	if a := app.args(t); a["number"] != float64(6) || a["method"] != nil {
		t.Fatalf("%v", a)
	}

	n := app.count()
	for _, bad := range [][]string{
		{"merge", "5", "--repo", "o/r", "--method", "fast"},
		{"merge", "x", "--repo", "o/r"},
		{"merge", "--repo", "o/r"},
		{"merge", "5", "--repo", "nope"},
	} {
		if err := prRun(t, c, bad...); exitCode(err) != 2 {
			t.Fatalf("%v: exit %d", bad, exitCode(err))
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestPRAgentRefusal(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallNotAllowed, "Agents may not merge pull requests. Turn it on in Settings › Agents › Pull requests.", `null`)
	err := prRun(t, c, "merge", "5", "--repo", "o/r", "--harness", "codex", "--session", "s1")
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Agents may not merge") {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	if app.last(t).Agent != "codex s1" {
		t.Fatalf("%+v", app.last(t))
	}
}

func TestPRCommentBodyFile(t *testing.T) {
	c, _, _ := testCLI(t, "Looks good.\n\nShip it.\n")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Comment added to o/r#5.", `null`)
	if err := prRun(t, c, "comment", "5", "--repo", "o/r", "--body-file", "-"); err != nil {
		t.Fatal(err)
	}
	a := app.args(t)
	if app.last(t).Action != "pr.comment" || a["body"] != "Looks good.\n\nShip it.\n" {
		t.Fatalf("%s", app.last(t).Args)
	}

	file := writeTemp(t, "c.md", "Fix the test.")
	if err := prRun(t, c, "request-changes", "5", "--repo", "o/r", "--body-file", file); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "pr.requestChanges" || app.args(t)["body"] != "Fix the test." {
		t.Fatalf("%s", app.last(t).Args)
	}

	// A comment needs a body. An approval may have none.
	n := app.count()
	for _, bad := range [][]string{{"comment", "5", "--repo", "o/r"}, {"request-changes", "5", "--repo", "o/r"}} {
		if err := prRun(t, c, bad...); exitCode(err) != 2 {
			t.Fatalf("%v: exit %d", bad, exitCode(err))
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
	if err := prRun(t, c, "approve", "5", "--repo", "o/r"); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "pr.approve" || app.args(t)["body"] != nil {
		t.Fatalf("%s", app.last(t).Args)
	}
}

func TestPRCloseAndDeleteBranch(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Done.", `null`)
	for sub, action := range map[string]string{"close": "pr.close", "delete-branch": "pr.deleteBranch"} {
		if err := prRun(t, c, sub, "9", "--repo", "o/r"); err != nil {
			t.Fatal(err)
		}
		if app.last(t).Action != action || app.args(t)["number"] != float64(9) {
			t.Fatalf("%s: %s", sub, app.last(t).Args)
		}
	}
}

func TestPRDefaultRepoFromGit(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.git = gitFake("git@github.com:ocral/app.git", "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Done.", `null`)
	if err := prRun(t, c, "close", "3"); err != nil {
		t.Fatal(err)
	}
	if app.args(t)["repo"] != "ocral/app" {
		t.Fatalf("%s", app.last(t).Args)
	}

	// Without an origin, a write is a usage error and ls lists all repos.
	c.git = func(context.Context, string, ...string) (string, error) { return "", errors.New("no git") }
	n := app.count()
	if err := prRun(t, c, "close", "3"); exitCode(err) != 2 || app.count() != n {
		t.Fatalf("exit %d", exitCode(err))
	}
	if err := prRun(t, c, "ls"); err != nil {
		t.Fatal(err)
	}
	if a := app.args(t); app.last(t).Action != "pr.list" || a["repo"] != nil {
		t.Fatalf("%s", app.last(t).Args)
	}
}

func TestPRLsAndShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "2 PRs.", `{"total":2,"prs":[
		{"repo":"o/r","number":5,"title":"Add pr","state":"OPEN","review":"APPROVED","draft":false,"author":"me","key":"OVERSIRE-660"},
		{"repo":"o/r","number":4,"title":"Wip","state":"OPEN","review":"","draft":true,"author":"me","key":null}]}`)
	if err := prRun(t, c, "ls", "--repo", "o/r", "--state", "open", "--mine", "--limit", "10"); err != nil {
		t.Fatal(err)
	}
	a := app.args(t)
	if a["repo"] != "o/r" || a["state"] != "open" || a["mine"] != true || a["limit"] != float64(10) {
		t.Fatalf("%v", a)
	}
	want := "2 PRs. REPO PR STATE REVIEW ITEM AUTHOR TITLE o/r #5 open approved OVERSIRE-660 me Add pr o/r #4 open draft - - me Wip"
	if got := strings.Join(strings.Fields(out.String()), " "); got != want {
		t.Fatalf("got\n%s", out)
	}

	out.Reset()
	answerWith(app, wire.AppCallOK, "o/r#5 Add pr (open).", `{"url":"https://github.com/o/r/pull/5","head":"OVERSIRE-660/pr","base":"main","review":"APPROVED",
		"author":"me","key":"OVERSIRE-660","additions":10,"deletions":2,"labels":["agent"],"body":"The text.",
		"runs":[{"workflow":"CI","status":"completed","conclusion":"success"}]}`)
	if err := prRun(t, c, "show", "5", "--repo", "o/r"); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "pr.get" || app.args(t)["number"] != float64(5) {
		t.Fatalf("%s", app.last(t).Args)
	}
	for _, w := range []string{"Item: OVERSIRE-660", "OVERSIRE-660/pr into main", "+10 -2", "Labels: agent", "CI        success", "The text."} {
		if !strings.Contains(out.String(), w) {
			t.Fatalf("no %q in\n%s", w, out)
		}
	}

	out.Reset()
	if err := prRun(t, c, "show", "5", "--repo", "o/r", "--json"); err != nil || !strings.Contains(out.String(), `"status": "ok"`) {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestPRUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{{}, {"nope"}, {"ls", "extra"}, {"ls", "--state", "x"}, {"show"}} {
		if err := prRun(t, c, args...); exitCode(err) != 2 {
			t.Fatalf("%v: exit %d", args, exitCode(err))
		}
	}
}
