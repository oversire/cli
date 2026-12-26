package review

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func TestMergeFastForward(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	app := w.repo("app")
	remote := filepath.Join(t.TempDir(), "app.git")
	w.git(w.root, "init", "-q", "--bare", remote)
	w.git(app, "remote", "add", "origin", remote)
	w.git(app, "push", "-q", "-u", "origin", "main")
	g := w.group("app-1", "app")
	head := w.commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	r := newRig(t, w.root)

	res, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Merged || res.Removed || res.Error != "" || len(res.Repos) != 1 || res.Repos[0].Result != wire.MergeMerged || !strings.HasPrefix(head, res.Repos[0].Head) {
		t.Fatalf("%+v", res)
	}
	if got := w.git(app, "rev-parse", "main"); got != head {
		t.Fatal(got)
	}
	// The fast-forward leaves no merge commit: the reflog names the branch.
	if len(res.NotPushed) != 1 || !reflect.DeepEqual(res.NotPushed[0], wire.NotPushed{Root: w.root, Repo: "app", Base: "main", Ahead: 1, Items: []string{"APP-1"}}) {
		t.Fatalf("%+v", res.NotPushed)
	}
	// The group stays, with nothing to merge: the review is merged and leaves the list.
	if got := list(t, r); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	d, err := r.Get(context.Background(), "APP-1", "", Fold{})
	if err != nil || d.Summary.State != wire.ReviewMerged {
		t.Fatal(err, d.Summary.State)
	}
	if !slices.Contains(r.eventNames(), wire.EventReviewMerged) {
		t.Fatal(r.eventNames())
	}
	// The id is the one that the git watcher gives to the same merge.
	if m, ok := r.row(wire.KindGitMerge); !ok || m.ID != "git:"+head+":refs/heads/main" || m.Item != "APP-1" || m.ActorType != wire.ActorHuman {
		t.Fatalf("%+v", m)
	}
	if s, ok := r.row(wire.KindItemShipped); !ok || s.Summary != "Shipped app" {
		t.Fatalf("%+v", s)
	}
	// The daemon never pushes.
	if got := w.git(remote, "rev-parse", "main"); got == head {
		t.Fatal("pushed")
	}
}

func TestMergeRebasesFirst(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	app := w.repo("app")
	g := w.group("app-1", "app")
	w.commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	theirs := w.commit(app, "Other", map[string]string{"o.go": "package lib\n"})
	r := newRig(t, w.root)
	res, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{})
	if err != nil || !res.Merged || res.Repos[0].Result != wire.MergeRebased {
		t.Fatalf("%v %+v", err, res)
	}
	if w.git(app, "rev-parse", "main") != w.git(filepath.Join(g, "app"), "rev-parse", "HEAD") {
		t.Fatal("main is not the rebased branch")
	}
	w.git(app, "merge-base", "--is-ancestor", theirs, "main")
}

func TestMergeConflict(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	app := w.repo("app")
	g := w.group("app-1", "app")
	wt := filepath.Join(g, "app")
	mine := w.commit(wt, "Mine", map[string]string{"lib.go": "package lib\n\nfunc Mine() {}\n"})
	theirs := w.commit(app, "Theirs", map[string]string{"lib.go": "package lib\n\nfunc Theirs() {}\n"})
	r := newRig(t, w.root)
	res, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{RemoveGroup: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || res.Removed || res.Repos[0].Result != wire.MergeStopped || !slices.Equal(res.Repos[0].ConflictFiles, []string{"lib.go"}) ||
		!strings.Contains(res.Error, "conflict") {
		t.Fatalf("%+v", res)
	}
	// The rebase went back: the branch and the base are as before, and no rebase is open.
	if w.git(wt, "rev-parse", "HEAD") != mine || w.git(app, "rev-parse", "main") != theirs || w.git(wt, "status", "--porcelain") != "" {
		t.Fatal("not back")
	}
	if s := list(t, r)[0]; s.State != wire.ReviewConflict {
		t.Fatal(s.State)
	}
	if !slices.Contains(r.eventNames(), wire.EventReviewConflict) {
		t.Fatal(r.eventNames())
	}
}

func TestMergeAllOrNone(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	ov, cli := w.repo("oversire"), w.repo("cli")
	g := w.group("os-5", "cli", "oversire")
	w.commit(filepath.Join(g, "oversire"), "App part", map[string]string{"a.swift": "let a = 1\n"})
	w.commit(filepath.Join(g, "cli"), "CLI part", map[string]string{"x.txt": "mine\n"})
	// An untracked file in the primary checkout of cli stops its fast-forward.
	w.write(filepath.Join(cli, "x.txt"), "local\n")
	old := w.git(ov, "rev-parse", "main")
	r := newRig(t, w.root)
	res, err := r.Merge(context.Background(), "OS-5", wire.MergeRequest{RemoveGroup: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || res.Removed || len(res.Repos) != 2 || res.Repos[0].Name != "oversire" || res.Repos[0].Result != wire.MergeSkipped || res.Repos[0].Head != "" ||
		res.Repos[1].Name != "cli" || res.Repos[1].Result != wire.MergeStopped || !strings.HasPrefix(res.Error, "cli: ") {
		t.Fatalf("%+v", res)
	}
	if got := w.git(ov, "rev-parse", "main"); got != old {
		t.Fatal("the base of oversire did not go back")
	}
	if _, err := os.Stat(g); err != nil {
		t.Fatal(err)
	}
}

func TestMergeChecks(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	app := w.repo("app")
	g := w.group("app-1", "app")
	wt := filepath.Join(g, "app")
	r := newRig(t, w.root)
	ctx := context.Background()
	if _, err := r.Merge(ctx, "APP-1", wire.MergeRequest{}); !kindIs(err, server.Conflict) {
		t.Fatal("no commits:", err)
	}
	w.commit(wt, "Work", map[string]string{"n.go": "package lib\n", "README.md": "branch\n"})
	w.write(filepath.Join(wt, "wip.go"), "package lib\n")
	if _, err := r.Merge(ctx, "APP-1", wire.MergeRequest{}); !kindIs(err, server.Conflict) {
		t.Fatal("dirty worktree:", err)
	}
	os.Remove(filepath.Join(wt, "wip.go"))
	w.write(filepath.Join(app, "README.md"), "changed\n")
	_, err := r.Merge(ctx, "APP-1", wire.MergeRequest{})
	if !kindIs(err, server.Conflict) || !strings.Contains(err.Error(), "primary checkout") || !strings.Contains(err.Error(), "README.md") {
		t.Fatal("dirty primary:", err)
	}
	w.git(app, "checkout", "-q", "README.md")
	r.book.put(session("s1", wire.PhaseWorking, r.clock.now(), wt))
	if _, err := r.Merge(ctx, "APP-1", wire.MergeRequest{}); !kindIs(err, server.Conflict) {
		t.Fatal("working session:", err)
	}
	if _, err := r.Merge(ctx, "APP-2", wire.MergeRequest{}); !kindIs(err, server.NotFound) {
		t.Fatal(err)
	}
	if w.git(app, "rev-parse", "main") == w.git(wt, "rev-parse", "HEAD") {
		t.Fatal("merged after a failed check")
	}
}

func TestMergeRemovesGroup(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	for _, n := range []string{"cli", "cloud", "oversire"} {
		w.repo(n)
	}
	w.write(filepath.Join(w.root, "CLAUDE.md"), "rules\n")
	g := w.group("os-5", "cli", "cloud", "oversire")
	if err := os.Symlink("../../CLAUDE.md", filepath.Join(g, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	w.commit(filepath.Join(g, "cli"), "CLI part", map[string]string{"c.go": "package c\n"})
	w.commit(filepath.Join(g, "oversire"), "App part", map[string]string{"a.swift": "let a = 1\n"})
	r := newRig(t, w.root)
	res, err := r.Merge(context.Background(), "OS-5", wire.MergeRequest{RemoveGroup: true})
	if err != nil || !res.Merged || !res.Removed || res.Error != "" {
		t.Fatalf("%v %+v", err, res)
	}
	results := map[string]wire.MergeOutcome{}
	for _, x := range res.Repos {
		results[x.Name] = x.Result
	}
	if results["cloud"] != wire.MergeSkipped || results["cli"] != wire.MergeMerged || results["oversire"] != wire.MergeMerged {
		t.Fatalf("%+v", res.Repos)
	}
	if _, err := os.Lstat(g); !os.IsNotExist(err) {
		t.Fatal("the group stays", err)
	}
	for _, n := range []string{"cli", "cloud", "oversire"} {
		dir := filepath.Join(w.root, n)
		if _, err := os.Stat(filepath.Join(dir, "README.md")); err != nil {
			t.Fatal(err)
		}
		if w.git(dir, "status", "--porcelain") != "" || w.git(dir, "branch", "--list", "os-5") != "" || strings.Count(w.git(dir, "worktree", "list"), "\n") != 0 {
			t.Fatalf("%s is not clean", n)
		}
	}
	if _, err := os.Stat(filepath.Join(w.root, "CLAUDE.md")); err != nil {
		t.Fatal("the target of the link is gone")
	}
	// The review of the removed group is merged.
	d, err := r.Get(context.Background(), "OS-5", "", Fold{})
	if err != nil || d.Summary.State != wire.ReviewMerged {
		t.Fatal(err, d.Summary)
	}
}

// A change in the primary checkout in a file that the branch does not change stays through the merge.
func TestMergeKeepsPrimaryChanges(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	app := w.repo("app")
	g := w.group("app-1", "app")
	head := w.commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	w.write(filepath.Join(app, "README.md"), "changed\n")
	r := newRig(t, w.root)
	res, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{})
	if err != nil || !res.Merged || res.Error != "" {
		t.Fatalf("%v %+v", err, res)
	}
	if got := w.git(app, "rev-parse", "main"); got != head {
		t.Fatal(got)
	}
	if data, err := os.ReadFile(filepath.Join(app, "README.md")); err != nil || string(data) != "changed\n" {
		t.Fatal("the change is gone", err)
	}
}

func TestMergeKeepsUnknownFiles(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.repo("app")
	g := w.group("app-1", "app")
	w.commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	w.write(filepath.Join(g, "notes.txt"), "keep me\n")
	r := newRig(t, w.root)
	res, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{RemoveGroup: true})
	if err != nil || !res.Merged || res.Removed || !strings.Contains(res.Error, "the group stays") {
		t.Fatalf("%v %+v", err, res)
	}
	if data, err := os.ReadFile(filepath.Join(g, "notes.txt")); err != nil || string(data) != "keep me\n" {
		t.Fatal("the file is gone", err)
	}
}

// TestRemoveGroup removes a group by its folder, with the base branch as the proof that no work gets lost.
func TestRemoveGroup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		folder string // the name of the group; empty: os-5
		change func(w *ws, r *rig, g string)
		kept   string // empty: the group goes
		fails  bool
	}{
		{name: "clean, with a link"},
		{name: "a name that is not a key", folder: "spike.old"},
		{name: "a file of the Finder", change: func(w *ws, _ *rig, g string) { w.write(filepath.Join(g, ".DS_Store"), "x") }},
		{name: "an unknown file", change: func(w *ws, _ *rig, g string) { w.write(filepath.Join(g, "notes.txt"), "keep me\n") },
			kept: "the folder keeps notes.txt"},
		{name: "a changed file", change: func(w *ws, _ *rig, g string) { w.write(filepath.Join(g, "cli", "README.md"), "more\n") },
			kept: "dirty"},
		{name: "a new file", change: func(w *ws, _ *rig, g string) { w.write(filepath.Join(g, "cli", "new.go"), "package n\n") },
			kept: "dirty"},
		{name: "a commit that is not in the base", change: func(w *ws, _ *rig, g string) {
			w.commit(filepath.Join(g, "cli"), "Work", map[string]string{"c.go": "package c\n"})
		}, kept: "unmerged"},
		{name: "no base branch", change: func(w *ws, _ *rig, _ string) { w.git(filepath.Join(w.root, "cli"), "branch", "-m", "main", "trunk") },
			kept: "unmerged"},
		{name: "a session that works", change: func(_ *ws, r *rig, g string) {
			r.book.put(wire.DaemonSession{ID: "s1", Cwd: filepath.Join(g, "cli"), State: wire.PhaseWorking})
		}, kept: "working"},
		{name: "a folder with no group", change: func(w *ws, _ *rig, g string) {
			w.git(filepath.Join(w.root, "cli"), "worktree", "remove", filepath.Join(g, "cli"))
		},
			fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWS(t)
			w.repo("cli")
			w.write(filepath.Join(w.root, "CLAUDE.md"), "rules\n")
			g := w.group(cmp.Or(tc.folder, "os-5"), "cli")
			if err := os.Symlink("../../CLAUDE.md", filepath.Join(g, "CLAUDE.md")); err != nil {
				t.Fatal(err)
			}
			r := newRig(t, w.root)
			if tc.change != nil {
				tc.change(w, r, g)
			}
			before := files(t, g)
			kept, err := r.RemoveGroup(t.Context(), g)
			if kept != tc.kept || (err != nil) != tc.fails {
				t.Fatalf("kept %q, err %v", kept, err)
			}
			_, gone := os.Stat(g)
			if tc.kept == "" && !tc.fails {
				if !os.IsNotExist(gone) {
					t.Fatal("the group stays", files(t, g))
				}
				return
			}
			if after := files(t, g); !slices.Equal(after, before) {
				t.Fatalf("files %v, want %v", after, before)
			}
		})
	}
}

// files gives each path below dir.
func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		out = append(out, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNotPushedItems(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	app := w.repo("app")
	remote := filepath.Join(t.TempDir(), "app.git")
	w.git(w.root, "init", "-q", "--bare", remote)
	w.git(app, "remote", "add", "origin", remote)
	w.git(app, "push", "-q", "-u", "origin", "main")
	gt := NewGit(proc.Local{})
	ctx := context.Background()

	w.commit(app, "Fix the docs", map[string]string{"a.md": "a\n"})
	if st := gt.baseState(ctx, w.root, "app"); !st.Ahead || st.NotPushed.Items != nil || st.Upstream != "refs/remotes/origin/main" {
		t.Fatalf("%+v", st)
	}
	w.commit(app, "Status card (OVERSIRE-383, mcpq-2)\n\nItem: SLING-9", map[string]string{"b.md": "b\n"})
	w.git(app, "checkout", "-q", "-b", "web-12")
	w.commit(app, "Page", map[string]string{"c.md": "c\n"})
	w.git(app, "checkout", "-q", "main")
	w.git(app, "merge", "-q", "--ff-only", "web-12")
	st := gt.baseState(ctx, w.root, "app")
	np, ok := st.NotPushed, st.Ahead
	if !ok || np.Ahead != 3 || !reflect.DeepEqual(np.Items, []string{"OVERSIRE-383", "SLING-9", "WEB-12"}) {
		t.Fatalf("%+v", np)
	}
	w.git(app, "push", "-q")
	if gt.baseState(ctx, w.root, "app").Ahead {
		t.Fatal("pushed")
	}
}

// landRig is codeRig with the working session s-land of the merging agent.
func landRig(t *testing.T) (*ws, *rig, string) {
	t.Helper()
	w, r, g := codeRig(t)
	s := session("s-land", wire.PhaseWorking, r.clock.now(), w.root)
	s.Key, s.HarnessSession = "work:APP-1", "h-land"
	r.book.put(s)
	return w, r, g
}

func TestMergeSkipsCallerSession(t *testing.T) {
	t.Parallel()
	w, r, g := landRig(t)
	ctx := context.Background()
	_, err := r.Merge(ctx, "APP-1", wire.MergeRequest{})
	if !kindIs(err, server.Conflict) || !strings.Contains(err.Error(), "The session of APP-1 works") {
		t.Fatal(err)
	}
	res, err := r.Merge(ctx, "APP-1", wire.MergeRequest{Caller: &wire.MergeCaller{HarnessSession: "h-land"}})
	if err != nil || !res.Merged {
		t.Fatalf("%v %+v", err, res)
	}
	if w.git(filepath.Join(w.root, "app"), "rev-parse", "main") != w.git(filepath.Join(g, "app"), "rev-parse", "HEAD") {
		t.Fatal("main is not the branch head")
	}
}

func TestMergeCallerStillWaitsForOthers(t *testing.T) {
	t.Parallel()
	w, r, g := landRig(t)
	old := w.git(filepath.Join(w.root, "app"), "rev-parse", "main")
	r.book.put(session("s-worker", wire.PhaseWorking, r.clock.now(), filepath.Join(g, "app")))
	_, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{Caller: &wire.MergeCaller{HarnessSession: "h-land"}})
	if !kindIs(err, server.Conflict) || !strings.Contains(err.Error(), "works") || !strings.Contains(err.Error(), "Do not stop it.") {
		t.Fatal(err)
	}
	if w.git(filepath.Join(w.root, "app"), "rev-parse", "main") != old {
		t.Fatal("merged")
	}
}

// The OpenCode service books its hooks on the pane that started it, with the harness session of the agent.
func TestMergeSkipsEachEntryOfCallerSession(t *testing.T) {
	t.Parallel()
	w, r, g := landRig(t)
	svc := session("p-service", wire.PhaseWorking, r.clock.now(), t.TempDir())
	svc.HarnessSession = "h-land"
	r.book.put(svc)
	ctx := context.Background()
	res, err := r.Merge(ctx, "APP-1", wire.MergeRequest{Caller: &wire.MergeCaller{PaneKey: "p-service", HarnessSession: "h-land"}})
	if err != nil || !res.Merged {
		t.Fatalf("%v %+v", err, res)
	}
	if w.git(filepath.Join(w.root, "app"), "rev-parse", "main") != w.git(filepath.Join(g, "app"), "rev-parse", "HEAD") {
		t.Fatal("main is not the branch head")
	}
}

// The OpenCode service holds the pane key of the caller, and its book entry holds the caller's harness session id.
func TestUpdatePRSkipsEachEntryOfCallerSession(t *testing.T) {
	t.Parallel()
	_, r, g, pr := prRig(t)
	ctx := context.Background()
	r.book.put(session("s-worker", wire.PhaseWaiting, r.clock.now(), filepath.Join(g, "app")))
	caller := session("s-land", wire.PhaseWorking, r.clock.now(), r.Engine.allRoots(ctx)[0])
	caller.Key, caller.HarnessSession = "work:APP-1", "h-land"
	r.book.put(caller)
	svc := session("p-service", wire.PhaseWorking, r.clock.now(), filepath.Join(g, "app"))
	svc.HarnessSession = "h-land"
	r.book.put(svc)
	pr.State = wire.PRMerged
	res, err := r.UpdatePR(ctx, "APP-1", wire.PRUpdate{PRs: []wire.ReviewPR{pr}, Cleanup: true, Caller: &wire.MergeCaller{PaneKey: "p-service", HarnessSession: "h-land"}})
	if err != nil || !res.Removed {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestMergePaneCallerWithoutSessionIsHuman(t *testing.T) {
	t.Parallel()
	_, r, _ := codeRig(t)
	ctx := context.Background()
	if _, err := r.AddComment(ctx, "APP-1", wire.CommentDraft{Anchor: wire.Anchor{Repo: "app", Path: "n.go", Line: 3}, Text: "Rename N."}); err != nil {
		t.Fatal(err)
	}
	res, err := r.Merge(ctx, "APP-1", wire.MergeRequest{Caller: &wire.MergeCaller{PaneKey: "p-human"}})
	if err != nil || !res.Merged {
		t.Fatalf("%v %+v", err, res)
	}
	sh, ok := r.row(wire.KindItemShipped)
	if !ok || sh.ActorType != wire.ActorHuman {
		t.Fatalf("%+v", sh)
	}
}

func TestMergeByAgentRows(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.repo("app")
	g := w.group("app-1", "app")
	head := w.commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	r := newRig(t, w.root)
	s := session("s-land", wire.PhaseWorking, r.clock.now(), w.root)
	s.HarnessSession = "h-land"
	r.book.put(s)
	res, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{Caller: &wire.MergeCaller{HarnessSession: "h-land"}})
	if err != nil || !res.Merged {
		t.Fatalf("%v %+v", err, res)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := r.row(wire.KindGitMerge)
	if !ok || m.ID != "git:"+head+":refs/heads/main" {
		t.Fatalf("%+v", m)
	}
	sh, ok := r.row(wire.KindItemShipped)
	if !ok {
		t.Fatal("no item.shipped row")
	}
	for _, d := range []wire.EventDraft{m, sh} {
		if d.ActorType != wire.ActorAgent || d.Via != "cli" || r.from[d.ID] != "s-land" {
			t.Fatalf("%s: %+v from %q", d.Kind, d, r.from[d.ID])
		}
		if p := cat.Problems(d); len(p) > 0 {
			t.Fatalf("%s: %v", d.Kind, p)
		}
	}
}

func TestMergeEmptyCaller(t *testing.T) {
	t.Parallel()
	_, r, _ := codeRig(t)
	if _, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{Caller: &wire.MergeCaller{}}); !kindIs(err, server.Invalid) {
		t.Fatal(err)
	}
}

func TestMergeByAgentRefusesUserComments(t *testing.T) {
	t.Parallel()
	_, r, _ := codeRig(t)
	ctx := context.Background()
	if _, err := r.AddComment(ctx, "APP-1", wire.CommentDraft{Anchor: wire.Anchor{Repo: "app", Path: "n.go", Line: 3}, Text: "Rename N."}); err != nil {
		t.Fatal(err)
	}
	_, err := r.Merge(ctx, "APP-1", wire.MergeRequest{Caller: &wire.MergeCaller{HarnessSession: "h-none"}})
	if !kindIs(err, server.Conflict) || !strings.Contains(err.Error(), "The user reviews APP-1 now") {
		t.Fatal(err)
	}
	res, err := r.Merge(ctx, "APP-1", wire.MergeRequest{})
	if err != nil || !res.Merged {
		t.Fatalf("%v %+v", err, res)
	}
}

// prRig is codeRig after a PR hand-off: the group app-1 with one open PR at the branch head.
func prRig(t *testing.T) (*ws, *rig, string, wire.ReviewPR) {
	t.Helper()
	w, r, g := codeRig(t)
	wt := filepath.Join(g, "app")
	pr := prOf("app", w.git(wt, "branch", "--show-current"), w.git(wt, "rev-parse", "HEAD"), 7, wire.PROpen)
	if _, err := r.Ready(context.Background(), "APP-1", wire.ReviewReady{Mode: wire.ReviewModePR, PRs: []wire.ReviewPR{pr}}); err != nil {
		t.Fatal(err)
	}
	return w, r, g, pr
}

func TestMergeRefusesPRMode(t *testing.T) {
	t.Parallel()
	w, r, _, _ := prRig(t)
	old := w.git(filepath.Join(w.root, "app"), "rev-parse", "main")
	_, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{})
	if !kindIs(err, server.Conflict) || !strings.Contains(err.Error(), "This review is a pull request") {
		t.Fatal(err)
	}
	if w.git(filepath.Join(w.root, "app"), "rev-parse", "main") != old {
		t.Fatal("merged")
	}
}

func TestUpdatePRMergedRemovesGroup(t *testing.T) {
	t.Parallel()
	w, r, g, pr := prRig(t)
	ctx := context.Background()
	branch := pr.Branch
	pr.State = wire.PRMerged
	res, err := r.UpdatePR(ctx, "APP-1", wire.PRUpdate{PRs: []wire.ReviewPR{pr}, Cleanup: true})
	if err != nil || !res.Merged || !res.Removed || res.Kept != "" {
		t.Fatalf("%v %+v", err, res)
	}
	if _, err := os.Stat(g); !os.IsNotExist(err) {
		t.Fatal("the group stays", err)
	}
	// The branch is ahead of its base, so only -D removes it.
	if got := w.git(filepath.Join(w.root, "app"), "branch", "--list", branch); got != "" {
		t.Fatalf("the branch stays: %q", got)
	}
	sh, ok := r.row(wire.KindItemShipped)
	if !ok || sh.ActorType != wire.ActorSystem || sh.Item != "APP-1" || !strings.HasPrefix(sh.ID, "review:code:APP-1:shipped:") {
		t.Fatalf("%+v", sh)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if p := cat.Problems(sh); len(p) > 0 {
		t.Fatal(p)
	}
	if !slices.Contains(r.eventNames(), wire.EventReviewMerged) {
		t.Fatal(r.eventNames())
	}
	d, err := r.Get(ctx, "APP-1", "", Fold{})
	if err != nil || d.Summary.State != wire.ReviewMerged || d.Summary.Mode != wire.ReviewModePR || d.Summary.PRs[0].State != wire.PRMerged {
		t.Fatalf("%v %+v", err, d.Summary)
	}
	// A second call is quiet: no second item.shipped row.
	n := len(r.rows)
	if res, err = r.UpdatePR(ctx, "APP-1", wire.PRUpdate{PRs: []wire.ReviewPR{pr}, Cleanup: true}); err != nil || !res.Merged || !res.Removed || len(r.rows) != n {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestUpdatePRKeepsMovedBranch(t *testing.T) {
	t.Parallel()
	w, r, g, pr := prRig(t)
	w.commit(filepath.Join(g, "app"), "More", map[string]string{"m.go": "package lib\n"})
	pr.State = wire.PRMerged
	res, err := r.UpdatePR(context.Background(), "APP-1", wire.PRUpdate{PRs: []wire.ReviewPR{pr}, Cleanup: true})
	if err != nil || !res.Merged || res.Removed || res.Kept != "moved" {
		t.Fatalf("%v %+v", err, res)
	}
	if _, err := os.Stat(g); err != nil {
		t.Fatal(err)
	}
}

func TestUpdatePRKeepsDirtyGroup(t *testing.T) {
	t.Parallel()
	w, r, g, pr := prRig(t)
	w.write(filepath.Join(g, "app", "n.go"), "changed\n")
	pr.State = wire.PRMerged
	res, err := r.UpdatePR(context.Background(), "APP-1", wire.PRUpdate{PRs: []wire.ReviewPR{pr}, Cleanup: true})
	if err != nil || res.Removed || res.Kept != "dirty" {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestUpdatePRKeepsWorkingSession(t *testing.T) {
	t.Parallel()
	_, r, g, pr := prRig(t)
	ctx := context.Background()
	r.book.put(session("s-worker", wire.PhaseWorking, r.clock.now(), filepath.Join(g, "app")))
	caller := session("s-land", wire.PhaseWorking, r.clock.now(), r.Engine.allRoots(ctx)[0])
	caller.Key, caller.HarnessSession = "work:APP-1", "h-land"
	r.book.put(caller)
	pr.State = wire.PRMerged
	res, err := r.UpdatePR(ctx, "APP-1", wire.PRUpdate{PRs: []wire.ReviewPR{pr}, Cleanup: true, Caller: &wire.MergeCaller{HarnessSession: "h-land"}})
	if err != nil || res.Removed || res.Kept != "working" {
		t.Fatalf("%v %+v", err, res)
	}
	// Only the caller works: the group goes.
	r.book.put(session("s-worker", wire.PhaseWaiting, r.clock.now(), filepath.Join(g, "app")))
	if res, err = r.UpdatePR(ctx, "APP-1", wire.PRUpdate{PRs: []wire.ReviewPR{pr}, Cleanup: true, Caller: &wire.MergeCaller{HarnessSession: "h-land"}}); err != nil || !res.Removed {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestUpdatePRPartial(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.repo("oversire")
	w.repo("cli")
	g := w.group("os-5", "cli", "oversire")
	var prs []wire.ReviewPR
	for i, name := range []string{"oversire", "cli"} {
		wt := filepath.Join(g, name)
		w.commit(wt, "Part", map[string]string{"x.txt": name + "\n"})
		prs = append(prs, prOf(name, w.git(wt, "branch", "--show-current"), w.git(wt, "rev-parse", "HEAD"), i+1, wire.PROpen))
	}
	r := newRig(t, w.root)
	ctx := context.Background()
	if _, err := r.Ready(ctx, "OS-5", wire.ReviewReady{Mode: wire.ReviewModePR, PRs: prs}); err != nil {
		t.Fatal(err)
	}
	prs[0].State = wire.PRMerged
	res, err := r.UpdatePR(ctx, "OS-5", wire.PRUpdate{PRs: prs[:1], Cleanup: true})
	if err != nil || res.Merged || res.Removed {
		t.Fatalf("%v %+v", err, res)
	}
	if _, ok := r.row(wire.KindItemShipped); ok {
		t.Fatal("shipped too early")
	}
	if d, err := r.Get(ctx, "OS-5", "", Fold{}); err != nil || d.Summary.State == wire.ReviewMerged {
		t.Fatalf("%v %+v", err, d.Summary)
	}
	prs[1].State = wire.PRMerged
	if res, err = r.UpdatePR(ctx, "OS-5", wire.PRUpdate{PRs: prs[1:], Cleanup: true}); err != nil || !res.Merged || !res.Removed {
		t.Fatalf("%v %+v", err, res)
	}
}

// stopRunner runs git, and calls hit before the first command that has the word at.
type stopRunner struct {
	at   string
	hit  func()
	once sync.Once
}

func (r *stopRunner) Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	if slices.Contains(args, r.at) {
		r.once.Do(r.hit)
	}
	return proc.Local{}.Run(ctx, exe, args, stdin)
}

func TestMergeCallerGone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		at    string // the git command where the caller goes away; empty is before the merge
		block bool   // the fast-forward of cli fails
		want  bool
	}{
		{"in the first merge", "merge", false, true},
		{"in a merge that goes back", "merge", true, false},
		{"before the merge", "", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWS(t)
			ov, cli := w.repo("oversire"), w.repo("cli")
			g := w.group("os-5", "cli", "oversire")
			old := []string{w.git(ov, "rev-parse", "main"), w.git(cli, "rev-parse", "main")}
			head := []string{
				w.commit(filepath.Join(g, "oversire"), "App part", map[string]string{"a.swift": "let a = 1\n"}),
				w.commit(filepath.Join(g, "cli"), "CLI part", map[string]string{"x.txt": "mine\n"}),
			}
			if c.block {
				w.write(filepath.Join(cli, "x.txt"), "local\n")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := newRig(t, w.root)
			if c.at == "" {
				cancel()
			} else {
				r.run = &stopRunner{at: c.at, hit: cancel}
				r.Engine = r.engine(w.root)
			}
			res, err := r.Merge(ctx, "OS-5", wire.MergeRequest{})
			if res.Merged != c.want || (c.at == "") != errors.Is(err, context.Canceled) {
				t.Fatalf("%+v %v", res, err)
			}
			want := old
			if c.want {
				want = head
			}
			if got := []string{w.git(ov, "rev-parse", "main"), w.git(cli, "rev-parse", "main")}; !slices.Equal(got, want) {
				t.Fatalf("%v, want %v", got, want)
			}
		})
	}
}

func TestCloseWaitsForMerge(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	app := w.repo("app")
	g := w.group("app-1", "app")
	head := w.commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	started, goOn := make(chan struct{}), make(chan struct{})
	r := newRig(t, w.root)
	r.run = &stopRunner{at: "merge", hit: func() { close(started); <-goOn }}
	r.Engine = r.engine(w.root)
	go func() { _, _ = r.Merge(context.Background(), "APP-1", wire.MergeRequest{}) }()
	<-started
	closed := make(chan bool)
	go func() { closed <- r.Close(20 * time.Second) }()
	select {
	case <-closed:
		t.Fatal("closed in the middle of a merge")
	case <-time.After(50 * time.Millisecond):
	}
	close(goOn)
	if !<-closed || w.git(app, "rev-parse", "main") != head {
		t.Fatal("the merge did not end")
	}
}
