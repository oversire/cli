package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coreapp "github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/review/reviewtest"
)

// boundRig gives a rig whose engine has the bindings.
func boundRig(t *testing.T, bs reviewtest.Bindings, roots ...string) *rig {
	t.Helper()
	r := newRig(t, roots...)
	r.Bindings = bs
	r.Engine = r.engine(roots...)
	return r
}

func TestGroupOfUsesBinding(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	dir := filepath.Join(w.Root, "other", "grp")
	_ = os.MkdirAll(dir, 0o755)
	w.Git(app, "worktree", "add", "-q", "-b", "x-1", filepath.Join(dir, "app"), "main")
	w.Commit(filepath.Join(dir, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	r := boundRig(t, reviewtest.Bindings{"X-1": reviewtest.Bound("X-1", w.Root, "other/grp")}, w.Root)

	d, err := r.Get(context.Background(), "X-1", "", Fold{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Summary.Group != "other/grp" || d.Summary.Key != "X-1" || len(d.Files) != 1 {
		t.Fatalf("%+v %+v", d.Summary, d.Files)
	}
}

func TestGroupOfFallsBackToWt(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("x-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	r := boundRig(t, reviewtest.Bindings{"X-1": {Key: "X-1", Machine: "mini", Root: w.Root, Group: "elsewhere", Mode: binding.WorktreeOwn}}, w.Root)

	d, err := r.Get(context.Background(), "X-1", "", Fold{})
	if err != nil || d.Summary.Group != ".wt/x-1" {
		t.Fatal(err, d.Summary.Group)
	}
}

func TestSingleWorktreeGroup(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	dir := filepath.Join(t.TempDir(), "quick-fix")
	w.Git(app, "worktree", "add", "-q", "-b", "quick-fix", dir, "main")
	w.Commit(dir, "Fix\n\nItem: X-2", map[string]string{"n.go": "package lib\n"})
	r := boundRig(t, reviewtest.Bindings{"X-2": reviewtest.Bound("X-2", w.Root, dir)}, w.Root)
	ctx := context.Background()

	g, ok := r.groupOf(ctx, "X-2")
	if !ok || !g.single || len(g.Repos) != 1 || g.Repos[0] != "app" || g.Root != w.Root || g.worktree("app") != dir || g.Rel() != dir {
		t.Fatalf("%+v", g)
	}
	res, err := r.Merge(ctx, "X-2", MergeRequest{RemoveGroup: true})
	if err != nil || !res.Merged || !res.Removed || res.Error != "" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the worktree stays", err)
	}
}

// A .wt/<key> folder in a repo that is itself one worktree is a single group with no binding (OVERSIRE-824).
func TestUnboundSingleWorktreeGroup(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	dir := filepath.Join(app, ".wt", "x-3")
	w.Git(app, "worktree", "add", "-q", "-b", "x-3/fix", dir, "main")
	w.Commit(dir, "Fix\n\nItem: X-3", map[string]string{"n.go": "package lib\n"})
	r := newRig(t, app)
	ctx := context.Background()

	g, ok := r.groupOf(ctx, "X-3")
	if !ok || !g.single || !slices.Equal(g.Repos, []string{"app"}) || g.Root != w.Root || g.Dir() != dir || g.Rel() != "app/.wt/x-3" {
		t.Fatalf("%+v", g)
	}
	page, err := r.List(ctx, ReviewCode, Fold{})
	if err != nil || len(page.Reviews) != 1 || page.Reviews[0].Key != "X-3" || len(page.Reviews[0].Repos) != 1 || page.Reviews[0].Repos[0].Ahead != 1 {
		t.Fatalf("%v %+v", err, page.Reviews)
	}
	res, err := r.Merge(ctx, "X-3", MergeRequest{RemoveGroup: true})
	if err != nil || !res.Merged || !res.Removed || res.Error != "" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the worktree stays", err)
	}
}

func TestParentModeUsesParentGroup(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("p-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work\n\nItem: P-2", map[string]string{"n.go": "package lib\n"})
	sub := reviewtest.Bound("P-2", w.Root, ".wt/p-1")
	sub.Mode, sub.Parent = binding.WorktreeParent, "P-1"
	r := boundRig(t, reviewtest.Bindings{"P-1": reviewtest.Bound("P-1", w.Root, ".wt/p-1"), "P-2": sub}, w.Root)
	ctx := context.Background()

	got, ok := r.groupOf(ctx, "P-2")
	if !ok || got.Dir() != g || got.Key() != "P-1" {
		t.Fatalf("%+v", got)
	}
	if page := list(t, r); len(page) != 1 || page[0].Key != "P-1" {
		t.Fatalf("%+v", page)
	}
}

func TestListAddsBoundGroups(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := w.Group("x-1", "app")
	w.Commit(filepath.Join(g, "app"), "One", map[string]string{"a.go": "package lib\n"})
	dir := filepath.Join(w.Root, "elsewhere", "x-2")
	_ = os.MkdirAll(dir, 0o755)
	w.Git(app, "worktree", "add", "-q", "-b", "x-2", filepath.Join(dir, "app"), "main")
	w.Commit(filepath.Join(dir, "app"), "Two", map[string]string{"b.go": "package lib\n"})
	r := boundRig(t, reviewtest.Bindings{"X-1": reviewtest.Bound("X-1", w.Root, ".wt/x-1"), "X-2": reviewtest.Bound("X-2", w.Root, "elsewhere/x-2")}, w.Root)

	page := list(t, r)
	got := map[string]string{}
	for _, s := range page {
		got[s.Key] = s.Group
	}
	if len(page) != 2 || got["X-1"] != ".wt/x-1" || got["X-2"] != "elsewhere/x-2" {
		t.Fatalf("%+v", got)
	}
}

func TestReadyRefusalNamesBind(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	r := newRig(t, w.Root)
	_, err := r.Ready(context.Background(), "APP-7", ReviewReady{})
	if !kindIs(err, coreapp.NotFound) || !strings.Contains(err.Error(), "oversire item bind APP-7 --worktree here, or make .wt/app-7") {
		t.Fatal(err)
	}
}
