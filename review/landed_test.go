package review

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/code/review/reviewtest"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// landedCase is a merged review APP-1 of the repo app with two commits.
type landedCase struct {
	w        *reviewtest.WS
	r        *rig
	app, wt  string
	old, new string
}

// mergeApp makes the repo app and the group app-1 with two commits, and merges it. The origin is optional.
func mergeApp(t *testing.T, remove, origin bool) landedCase {
	t.Helper()
	w := reviewtest.NewWS(t)
	c := landedCase{w: w, app: w.Repo("app")}
	if origin {
		w.Origin("app")
	}
	c.old = w.Git(c.app, "rev-parse", "main")
	g := w.Group("app-1", "app")
	c.wt = filepath.Join(g, "app")
	w.Commit(c.wt, "One", map[string]string{"n.go": "package app\n"})
	c.new = w.Commit(c.wt, "Two", map[string]string{"m.go": "package app\n\nfunc M() {}\n"})
	c.r = newRig(t, w.Root)
	res, err := c.r.Merge(context.Background(), "APP-1", wire.MergeRequest{RemoveGroup: remove})
	if err != nil || !res.Merged || res.Error != "" {
		t.Fatalf("%v %+v", err, res)
	}
	return c
}

// rec gives a copy of the code record of key.
func (r *rig) rec_(key string) record {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Engine.mu.Lock()
	defer r.Engine.mu.Unlock()
	return *r.Engine.recs[id(wire.ReviewCode, key)]
}

func TestMergeKeepsLandedRange(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, false, false)
	rec := c.r.rec_("APP-1")
	want := wire.LandedRepo{Name: "app", Path: c.app, Base: "main", Branch: "app-1", From: c.old, To: c.new, Commits: 2, Files: 2, Added: 4, Mode: "fastForward",
		Source: wire.LandedMerge, Ref: "refs/oversire/landed/app-1/app"}
	if len(rec.Landed) != 1 || rec.Landed[0] != want || !rec.Backfilled {
		t.Fatalf("%+v", rec.Landed)
	}
	if got := c.w.Git(c.app, "rev-parse", "refs/oversire/landed/app-1/app"); got != c.new {
		t.Fatal(got)
	}
	row, ok := c.r.Row(wire.KindGitMerge)
	var p map[string]any
	if err := json.Unmarshal(row.Payload, &p); !ok || err != nil || p["from"] != c.old {
		t.Fatalf("%v %s", err, row.Payload)
	}
	// The record on disk has the range too.
	recs, err := NewStore(c.r.Store).load()
	if err != nil || len(recs) != 1 || len(recs[0].Landed) != 1 {
		t.Fatal(err, recs)
	}
}

func TestMergeRebaseLandedRange(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	theirs := w.Commit(app, "Other", map[string]string{"o.go": "package lib\n"})
	r := newRig(t, w.Root)
	if res, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{}); err != nil || !res.Merged {
		t.Fatalf("%v %+v", err, res)
	}
	l := r.rec_("APP-1").Landed[0]
	if l.From != theirs || l.To != w.Git(app, "rev-parse", "main") || l.Mode != "rebase" || l.Commits != 1 {
		t.Fatalf("%+v", l)
	}
}

func TestMergeManyPartsLandedRanges(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400", "oversire-401", "oversire-402")
	r := boundRig(t, family(w.Root), w.Root)
	res, err := r.Merge(context.Background(), "OVERSIRE-400", wire.MergeRequest{Items: []string{"OVERSIRE-400", "OVERSIRE-402", "OVERSIRE-401"}})
	if err != nil || !res.Merged {
		t.Fatalf("%v %+v", err, res)
	}
	a, b, c := r.rec_("OVERSIRE-401").Landed[0], r.rec_("OVERSIRE-402").Landed[0], r.rec_("OVERSIRE-400").Landed[0]
	if b.From != a.To || c.From != b.To || c.To != w.Git(filepath.Join(w.Root, "app"), "rev-parse", "main") {
		t.Fatalf("%+v %+v %+v", a, b, c)
	}
}

func TestMergedDiffAfterGroupRemoved(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	ctx := context.Background()
	d, err := c.r.Get(ctx, "APP-1", "", Fold{})
	if err != nil {
		t.Fatal(err)
	}
	s := d.Summary
	if s.State != wire.ReviewMerged || s.MergedAt == nil || len(s.Landed) != 1 || s.Landed[0].To != c.new ||
		len(s.Repos) != 1 || s.Repos[0].Ahead != 2 || s.Repos[0].Files != 2 {
		t.Fatalf("%+v", s)
	}
	var paths []string
	for _, f := range d.Files {
		paths = append(paths, f.Repo+"/"+f.Path)
	}
	if len(paths) != 2 || !strings.Contains(strings.Join(paths, " "), "app/m.go") {
		t.Fatal(paths)
	}
	diff, err := c.r.Diff(ctx, "APP-1", "app", "m.go", false)
	if err != nil || diff.Repo != "app" || len(diff.Hunks) != 1 || diff.Hunks[0].Lines[len(diff.Hunks[0].Lines)-1].Text != "func M() {}" {
		t.Fatalf("%v %+v", err, diff)
	}
}

func TestMergedDiffAfterBaseRewrite(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	c.w.Git(c.app, "reset", "-q", "--hard", c.old)
	c.w.Git(c.app, "reflog", "expire", "--expire=now", "--all")
	c.w.Git(c.app, "gc", "-q", "--prune=now")
	diff, err := c.r.Diff(context.Background(), "APP-1", "app", "n.go", false)
	if err != nil || len(diff.Hunks) != 1 {
		t.Fatalf("%v %+v", err, diff)
	}
}

func TestMergedCommitsGone(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	c.w.Git(c.app, "reset", "-q", "--hard", c.old)
	c.w.Git(c.app, "update-ref", "-d", "refs/oversire/landed/app-1/app")
	c.w.Git(c.app, "reflog", "expire", "--expire=now", "--all")
	c.w.Git(c.app, "gc", "-q", "--prune=now")
	ctx := context.Background()
	_, err := c.r.Diff(ctx, "APP-1", "app", "n.go", false)
	if !kindIs(err, server.NotFound) || !strings.Contains(err.Error(), "are gone from") {
		t.Fatal(err)
	}
	// The detail still works, with the counts and no files.
	d, err := c.r.Get(ctx, "APP-1", "", Fold{})
	if err != nil || len(d.Files) != 0 || d.Summary.Landed[0].Commits != 2 {
		t.Fatalf("%v %+v", err, d)
	}
}

func TestMergedListNeedsParam(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	if got := list(t, c.r); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	loop, _ := serve(t, c.r.Engine)
	code, body := send(t, "GET", loop+"/v1/reviews", "")
	if code != 200 || len(decodeAs[wire.ReviewsPage](t, body).Reviews) != 0 {
		t.Fatal(code, body)
	}
	code, body = send(t, "GET", loop+"/v1/reviews?merged=1", "")
	page := decodeAs[wire.ReviewsPage](t, body)
	if code != 200 || len(page.Reviews) != 1 || page.Reviews[0].MergedAt == nil || len(page.Reviews[0].Landed) != 1 || page.Reviews[0].State != wire.ReviewMerged {
		t.Fatal(code, body)
	}
}

func TestMergedPushedState(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, true)
	ctx := context.Background()
	d, err := c.r.Get(ctx, "APP-1", "", Fold{})
	if err != nil || d.Summary.Landed[0].Pushed {
		t.Fatalf("%v %+v", err, d.Summary.Landed)
	}
	c.w.Git(c.app, "push", "-q", "origin", "main")
	d, err = c.r.Get(ctx, "APP-1", "", Fold{})
	if err != nil || !d.Summary.Landed[0].Pushed {
		t.Fatalf("%v %+v", err, d.Summary.Landed)
	}
	recs, err := NewStore(c.r.Store).load()
	if err != nil || !recs[0].Landed[0].Pushed {
		t.Fatal(err, recs)
	}
}

func TestMergedReviewIsReadOnly(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	ctx := context.Background()
	_, err := c.r.AddComment(ctx, "APP-1", wire.CommentDraft{Anchor: wire.Anchor{Repo: "app", Path: "n.go", Line: 1}, Text: "x"})
	if !kindIs(err, server.Conflict) {
		t.Errorf("comment: %v", err)
	}
	if _, err := c.r.Submit(ctx, "APP-1", wire.SubmitReview{Verdict: wire.VerdictApprove}); !kindIs(err, server.Conflict) {
		t.Errorf("submit: %v", err)
	}
	if err := c.r.MarkViewed(ctx, "APP-1", wire.ViewedMark{Repo: "app", Path: "n.go", Viewed: true}); !kindIs(err, server.Conflict) {
		t.Errorf("viewed: %v", err)
	}
}

func TestLandedRefName(t *testing.T) {
	t.Parallel()
	if ref, ok := landedRef("APP-1", "app"); !ok || ref != "refs/oversire/landed/app-1/app" {
		t.Fatal(ref, ok)
	}
	for _, repo := range []string{"my app", "a..b", ".hidden", "x.lock", "a~b", "a:b", "end."} {
		if _, ok := landedRef("APP-1", repo); ok {
			t.Errorf("%q is valid", repo)
		}
	}
}

func TestWebOf(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	r := newRig(t, w.Root)
	w.Git(app, "remote", "add", "origin", "x")
	for url, want := range map[string]string{
		"git@github.com:acme/app.git":                "https://github.com/acme/app",
		"https://github.com/acme/app.git":            "https://github.com/acme/app",
		"https://tok@github.com/acme/app":            "https://github.com/acme/app",
		"ssh://git@github.com/acme/app.git":          "https://github.com/acme/app",
		"git@gitlab.com:acme/app.git":                "",
		"https://github.example.com/acme/app.git":    "",
		"/srv/git/app.git":                           "",
		"https://github.com/acme/app/extra/deep.git": "",
	} {
		w.Git(app, "remote", "set-url", "origin", url)
		if got := r.d.Git.webOf(context.Background(), app); got != want {
			t.Errorf("%s: %q", url, got)
		}
	}
	w.Git(app, "remote", "remove", "origin")
	if got := r.d.Git.webOf(context.Background(), app); got != "" {
		t.Error(got)
	}
}
