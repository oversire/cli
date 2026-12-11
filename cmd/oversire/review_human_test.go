package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/reviews/{key}", "review show")
	coverRoute("GET /v1/reviews/{key}/diff", "review diff")
	coverRoute("POST /v1/reviews/{key}/comments", "review comment")
	coverRoute("PATCH /v1/reviews/{key}/comments/{id}", "review comment edit")
	coverRoute("DELETE /v1/reviews/{key}/comments/{id}", "review comment rm")
	coverRoute("POST /v1/reviews/{key}/submit", "review submit")
	coverRoute("POST /v1/reviews/{key}/fix", "review fix")
	coverRoute("DELETE /v1/reviews/{key}/approval", "review unapprove")
}

// reviewReadyGroup makes the group APP-1 and hands it off, so that the daemon knows its review.
func reviewReadyGroup(t *testing.T, c *cli) {
	t.Helper()
	reviewDaemon(t, c)
	_, wt := gitGroup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--note", "Adds N."}); err != nil {
		t.Fatal(err)
	}
}

func reviewRun(t *testing.T, c *cli, out interface{ Reset() }, args ...string) error {
	t.Helper()
	out.Reset()
	return c.dispatch(context.Background(), append([]string{"review"}, args...))
}

func TestReviewShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	reviewReadyGroup(t, c)
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "show", "app-1"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"APP-1  code  ready  round 0", "app/n.go", "REPO", "Note: Adds N."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "show", "APP-1", "--kind", "code", "--json"}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, `"summary"`) || !strings.Contains(s, `"files"`) {
		t.Fatal(s)
	}
	for _, args := range [][]string{{"show"}, {"show", "APP-1", "--kind", "x"}, {"show", "APP-1", "APP-2"}, {"show", "bad key"}} {
		var e *exitError
		if err := reviewRun(t, c, out, args...); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := reviewRun(t, c, out, "show", "APP-9"); err == nil {
		t.Error("an unknown review shows")
	}
}

func TestReviewDiff(t *testing.T) {
	c, out, _ := testCLI(t, "")
	reviewReadyGroup(t, c)
	if err := reviewRun(t, c, out, "diff", "APP-1"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"+++ b/app/n.go", "@@ -0,0 +1,3 @@", "+package app", "+func N() {}"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if err := reviewRun(t, c, out, "diff", "APP-1", "--repo", "app", "--path", "n.go", "--full", "--json"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, `"path": "n.go"`) || !strings.Contains(s, `"full": true`) {
		t.Fatal(s)
	}
	if err := reviewRun(t, c, out, "diff", "APP-1", "--repo", "other"); err != nil || !strings.Contains(out.String(), "no changed files") {
		t.Fatal(err, out)
	}
}

func TestReviewCommentAddEditRm(t *testing.T) {
	c, out, _ := testCLI(t, "Rename N.\n")
	reviewReadyGroup(t, c)
	ctx := context.Background()
	d, _ := c.daemonClient()
	detail := func() wire.ReviewDetail {
		var det wire.ReviewDetail
		if err := d.call(ctx, "GET", "/v1/reviews/APP-1", nil, &det); err != nil {
			t.Fatal(err)
		}
		return det
	}

	// The only repo is the default. The text comes from stdin.
	if err := reviewRun(t, c, out, "comment", "APP-1", "--file", "n.go", "--line", "3", "--body-file", "-"); err != nil {
		t.Fatal(err)
	}
	cms := detail().Comments
	if len(cms) != 1 || cms[0].Text != "Rename N.\n" && cms[0].Text != "Rename N." || cms[0].Anchor != (wire.Anchor{Repo: "app", Path: "n.go", Line: 3}) || cms[0].State != wire.CommentPending {
		t.Fatalf("%+v", cms)
	}
	id := cms[0].ID
	if want := "Comment " + id + " of APP-1: added to the pending batch.\n"; out.String() != want {
		t.Fatal(out.String())
	}

	file := filepath.Join(t.TempDir(), "b.md")
	os.WriteFile(file, []byte("Rename it to New."), 0o644)
	if err := reviewRun(t, c, out, "comment", "edit", "APP-1", id, "--body-file", file); err != nil {
		t.Fatal(err)
	}
	if got := detail().Comments[0].Text; got != "Rename it to New." {
		t.Fatal(got)
	}
	if err := reviewRun(t, c, out, "comment", "--repo", "app", "--file", "n.go", "--line", "3", "--from", "1", "--side", "new", "--body-file", file, "APP-1"); err != nil {
		t.Fatal(err)
	}
	if got := detail().Comments[1].Anchor; got.From != 1 || got.Side != "new" {
		t.Fatalf("%+v", got)
	}
	if err := reviewRun(t, c, out, "comment", "rm", "APP-1", id); err != nil || out.String() != "Comment "+id+" of APP-1: deleted.\n" {
		t.Fatal(err, out)
	}
	if n := len(detail().Comments); n != 1 {
		t.Fatalf("%d comments", n)
	}
	if err := reviewRun(t, c, out, "comment", "rm", "APP-1", id); err == nil {
		t.Error("a deleted comment is deleted twice")
	}

	for _, args := range [][]string{
		{"comment", "APP-1", "--line", "3", "--body-file", file},
		{"comment", "APP-1", "--file", "n.go", "--body-file", file},
		{"comment", "APP-1", "--file", "n.go", "--line", "3"},
		{"comment", "APP-1", "--file", "n.go", "--line", "3", "--from", "5", "--body-file", file},
		{"comment", "APP-1", "--file", "n.go", "--line", "3", "--side", "left", "--body-file", file},
		{"comment", "APP-1", "--kind", "plan", "--file", "n.go", "--body-file", file},
		{"comment", "APP-1", "--block", "goal", "--line", "3", "--body-file", file},
		{"comment", "edit", "APP-1", id},
		{"comment", "edit", "APP-1", "--body-file", file},
		{"comment", "rm", "APP-1"},
	} {
		var e *exitError
		if err := reviewRun(t, c, out, args...); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestReviewCommentPlan(t *testing.T) {
	c, out, _ := testCLI(t, "")
	reviewDaemon(t, c)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".oversire", "plans"), 0o755)
	os.WriteFile(filepath.Join(root, ".oversire", "plans", "APP-2.md"), []byte("# P\n\n## Goal\n\nShip it.\n"), 0o644)
	c.wd = root
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--key", "APP-2", "--kind", "plan", "--plan", ".oversire/plans/APP-2.md"}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "b.md")
	os.WriteFile(file, []byte("Say why."), 0o644)
	if err := reviewRun(t, c, out, "comment", "APP-2", "--block", "goal", "--body-file", file); err != nil {
		t.Fatal(err)
	}
	if err := reviewRun(t, c, out, "show", "APP-2", "--kind", "plan"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "block goal") || !strings.Contains(s, "Say why.") || !strings.Contains(s, "goal   Goal") {
		t.Fatal(s)
	}
}

func TestReviewSubmitVerdict(t *testing.T) {
	c, out, _ := testCLI(t, "")
	reviewReadyGroup(t, c)
	file := filepath.Join(t.TempDir(), "b.md")
	os.WriteFile(file, []byte("Looks wrong."), 0o644)
	ctx := context.Background()
	d, _ := c.daemonClient()

	// Changes with no comment and no summary is refused. A summary alone is enough.
	if err := reviewRun(t, c, out, "submit", "APP-1", "--verdict", "changes"); err == nil || !strings.Contains(err.Error(), "no comments and no summary") {
		t.Fatal(err)
	}
	if err := reviewRun(t, c, out, "submit", "APP-1", "--verdict", "changes", "--body-file", file); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.HasPrefix(s, "Round 1 of APP-1: requestChanges, 0 comments, delivery ") {
		t.Fatal(s)
	}
	var det wire.ReviewDetail
	d.call(ctx, "GET", "/v1/reviews/APP-1", nil, &det)
	if len(det.Rounds) != 1 || det.Rounds[0].Summary != "Looks wrong." {
		t.Fatalf("%+v", det.Rounds)
	}

	if err := reviewRun(t, c, out, "submit", "APP-1", "--verdict", "approve", "--kind", "code"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.HasPrefix(s, "Round 2 of APP-1: approve, 0 comments") {
		t.Fatal(s)
	}

	for _, args := range [][]string{
		{"submit", "APP-1"},
		{"submit", "APP-1", "--verdict", "merge"},
		{"submit", "APP-1", "--verdict", "approve", "--kind", "x"},
		{"submit", "--verdict", "approve"},
	} {
		var e *exitError
		if err := reviewRun(t, c, out, args...); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestReviewUnapprove(t *testing.T) {
	c, out, _ := testCLI(t, "")
	reviewReadyGroup(t, c)
	if err := reviewRun(t, c, out, "submit", "APP-1", "--verdict", "approve"); err != nil {
		t.Fatal(err)
	}
	if err := reviewRun(t, c, out, "show", "APP-1"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "Approved: round 1 at ") || strings.Contains(s, "Changed since approval") {
		t.Fatal(s)
	}
	if err := reviewRun(t, c, out, "unapprove", "APP-1"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); s != "Approval of APP-1 withdrawn.\n" {
		t.Fatal(s)
	}
	var e *exitError
	if err := reviewRun(t, c, out, "unapprove", "APP-1"); err == nil || !strings.Contains(err.Error(), "APP-1 has no approval.") || errors.As(err, &e) && e.code != 1 {
		t.Fatal(err)
	}
	if err := reviewRun(t, c, out, "unapprove"); !errors.As(err, &e) || e.code != 2 {
		t.Fatal(err)
	}
	if err := reviewRun(t, c, out, "show", "APP-1"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Contains(s, "Approved:") {
		t.Fatal(s)
	}
}

func TestReviewFix(t *testing.T) {
	c, out, _ := testCLI(t, "")
	reviewReadyGroup(t, c)
	if err := reviewRun(t, c, out, "fix", "APP-1"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.HasPrefix(s, "Round 1 of APP-1: requestChanges, 0 comments") {
		t.Fatal(s)
	}
	var e *exitError
	if err := reviewRun(t, c, out, "fix"); !errors.As(err, &e) || e.code != 2 {
		t.Fatal(err)
	}
	if err := reviewRun(t, c, out, "fix", "APP-9"); err == nil {
		t.Fatal("an unknown review is fixed")
	}
}
