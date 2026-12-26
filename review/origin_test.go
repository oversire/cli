package review

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/code/review/reviewtest"

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/wire"
)

// staleRig is a primary checkout whose origin/main is one commit ahead of main, and a group on origin/main with one
// commit "Work".
func staleRig(t *testing.T) (*reviewtest.WS, *rig, string, string) {
	t.Helper()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	bare := w.Origin("app")
	g := w.Group("app-1", "app")
	wt := filepath.Join(g, "app")
	w.OriginCommit(bare, "Other item\n\nItem: APP-9", map[string]string{"other.go": "package lib\n"})
	w.Git(app, "fetch", "-q", "origin")
	w.Git(wt, "reset", "-q", "--hard", "origin/main")
	w.Commit(wt, "Work", map[string]string{"n.go": "package lib\n"})
	return w, newRig(t, w.Root), wt, bare
}

func readyPR(t *testing.T, r *rig, w *reviewtest.WS, wt string) wire.ReviewSummary {
	t.Helper()
	pr := prOf("app", w.Git(wt, "branch", "--show-current"), w.Git(wt, "rev-parse", "HEAD"), 7, wire.PROpen)
	s, err := r.Ready(context.Background(), "APP-1", wire.ReviewReady{Mode: wire.ReviewModePR, PRs: []wire.ReviewPR{pr}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPRModeComparesWithOrigin(t *testing.T) {
	t.Parallel()
	w, r, wt, _ := staleRig(t)
	s := readyPR(t, r, w, wt)
	if s.Title != "Work" || len(s.Subitems) != 0 || s.Repos[0].Ahead != 1 || s.Repos[0].Behind != 0 || len(s.Repos[0].Commits) != 1 {
		t.Fatalf("%q %v %+v", s.Title, s.Subitems, s.Repos[0])
	}
	if s.Repos[0].Base != "main" {
		t.Fatalf("base is %q: it stays the branch of the primary checkout", s.Repos[0].Base)
	}
	d, err := r.Get(context.Background(), "APP-1", "", Fold{})
	if err != nil || len(d.Files) != 1 || d.Files[0].Path != "n.go" {
		t.Fatalf("%v %+v", err, d.Files)
	}
}

func TestLocalModeStillUsesLocalBase(t *testing.T) {
	t.Parallel()
	_, r, _, _ := staleRig(t)
	s := list(t, r)[0]
	if s.Repos[0].Ahead != 2 || !slices.Contains(s.Subitems, "APP-9") {
		t.Fatalf("%v %+v", s.Subitems, s.Repos[0])
	}
}

func TestPRModeFallsBackToUpstreamThenLocal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	git := NewGit(proc.Local{})
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := group{Root: w.Root, Name: "app-1", Repos: []string{"app"}, pr: true}
	repo := wire.ReviewRepo{Name: "app", Base: "main"}
	if got := git.baseOf(ctx, g, repo); got != "main" {
		t.Fatalf("no remote: %q", got)
	}
	bare := filepath.Join(t.TempDir(), "up.git")
	w.Git(w.Root, "init", "-q", "--bare", "-b", "main", bare)
	w.Git(app, "remote", "add", "up", bare)
	w.Git(app, "push", "-q", "-u", "up", "main")
	if got := git.baseOf(ctx, g, repo); got != "refs/remotes/up/main" {
		t.Fatalf("upstream: %q", got)
	}
	w.Git(app, "remote", "add", "origin", bare)
	w.Git(app, "fetch", "-q", "origin")
	if got := git.baseOf(ctx, g, repo); got != "refs/remotes/origin/main" {
		t.Fatalf("origin: %q", got)
	}
	g.pr = false
	if got := git.baseOf(ctx, g, repo); got != "main" {
		t.Fatalf("local mode: %q", got)
	}
}

func TestPRModeWithNoRemoteEqualsLocalMode(t *testing.T) {
	t.Parallel()
	w, r, g := codeRig(t)
	local := list(t, r)[0].Repos[0]
	wt := filepath.Join(g, "app")
	pr := prOf("app", "app-1", w.Git(wt, "rev-parse", "HEAD"), 7, wire.PROpen)
	s, err := r.Ready(context.Background(), "APP-1", wire.ReviewReady{Mode: wire.ReviewModePR, PRs: []wire.ReviewPR{pr}})
	if err != nil || s.Repos[0].Ahead != local.Ahead || s.Repos[0].Behind != local.Behind || s.Repos[0].Files != local.Files {
		t.Fatalf("%v %+v %+v", err, s.Repos[0], local)
	}
}

func TestPRModeBehindAndConflictUseOrigin(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	bare := w.Origin("app")
	g := w.Group("app-1", "app")
	wt := filepath.Join(g, "app")
	w.Commit(wt, "Mine", map[string]string{"lib.go": "package lib\n\nfunc Mine() {}\n"})
	w.OriginCommit(bare, "Theirs", map[string]string{"lib.go": "package lib\n\nfunc Theirs() {}\n"})
	w.Git(app, "fetch", "-q", "origin")
	r := newRig(t, w.Root)
	if s := list(t, r)[0]; s.Repos[0].Behind != 0 || s.Repos[0].Merge != wire.MergeFastForward {
		t.Fatalf("local mode sees the local base: %+v", s.Repos[0])
	}
	s := readyPR(t, r, w, wt)
	if s.Repos[0].Behind != 1 || s.Repos[0].Merge != wire.MergeConflict || s.State != wire.ReviewConflict {
		t.Fatalf("%s %+v", s.State, s.Repos[0])
	}
}

func TestFixPromptNamesTheRemoteBase(t *testing.T) {
	t.Parallel()
	repos := []wire.ReviewRepo{{Name: "app", Branch: "app-1", Base: "main", ConflictFiles: []string{"lib.go"}}, {Name: "cli", Branch: "app-1", Base: "main"}}
	got := fixPrompt("APP-1", "/g", repos, map[string]string{"app": "refs/remotes/origin/main"})
	for _, want := range []string{"Run git fetch origin in each repo.", "app: rebase app-1 on refs/remotes/origin/main (conflicts: lib.go)", "cli: rebase app-1 on main\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
	got = fixPrompt("APP-1", "/g", repos, nil)
	if strings.Contains(got, "fetch") || !strings.Contains(got, "app: rebase app-1 on main (conflicts") {
		t.Fatal(got)
	}
}

func TestParentModeSubItemUsesPRMode(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	bare := w.Origin("app")
	g := w.Group("p-1", "app")
	wt := filepath.Join(g, "app")
	w.OriginCommit(bare, "Other item\n\nItem: APP-9", map[string]string{"other.go": "package lib\n"})
	w.Git(app, "fetch", "-q", "origin")
	w.Git(wt, "reset", "-q", "--hard", "origin/main")
	w.Commit(wt, "Work\n\nItem: P-2", map[string]string{"n.go": "package lib\n"})
	sub := reviewtest.Bound("P-2", w.Root, ".wt/p-1")
	sub.Mode, sub.Parent = wire.WorktreeParent, "P-1"
	r := boundRig(t, reviewtest.Bindings{"P-1": reviewtest.Bound("P-1", w.Root, ".wt/p-1"), "P-2": sub}, w.Root)
	pr := prOf("app", "p-1", w.Git(wt, "rev-parse", "HEAD"), 7, wire.PROpen)
	s, err := r.Ready(context.Background(), "P-2", wire.ReviewReady{Mode: wire.ReviewModePR, PRs: []wire.ReviewPR{pr}})
	if err != nil || s.Repos[0].Ahead != 1 || s.Title != "Work" {
		t.Fatalf("%v %+v", err, s.Repos[0])
	}
	g2, ok := r.groupOf(context.Background(), "P-2")
	if !ok || !g2.pr || g2.prBase["app"] != "main" {
		t.Fatalf("%+v", g2)
	}
}
