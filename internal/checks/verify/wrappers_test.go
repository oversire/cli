package verify

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// wrapRepo makes a repo with a .git folder and a linked worktree. It gives the real paths.
func wrapRepo(t *testing.T) (main, linked, common string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main, linked = filepath.Join(base, "main"), filepath.Join(base, "linked")
	common = filepath.Join(main, ".git")
	wt := filepath.Join(common, "worktrees", "linked")
	for _, d := range []string{wt, linked, filepath.Join(main, "scripts"), filepath.Join(main, "internal"), filepath.Join(linked, "scripts")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(wt, "commondir"):                      "../..\n",
		filepath.Join(linked, ".git"):                       "gitdir: " + wt + "\n",
		filepath.Join(main, "scripts", "test.changed.sh"):   "#!/bin/sh\n",
		filepath.Join(linked, "scripts", "test.changed.sh"): "#!/bin/sh\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return main, linked, common
}

func TestGitRoot(t *testing.T) {
	main, linked, common := wrapRepo(t)
	root, c, ok := gitRoot(filepath.Join(main, "internal"))
	if !ok || root != main || c != common {
		t.Fatalf("folder: %q %q %v", root, c, ok)
	}
	root, c, ok = gitRoot(filepath.Join(linked, "scripts"))
	if !ok || root != linked || c != common {
		t.Fatalf("worktree: %q %q %v", root, c, ok)
	}
	if _, _, ok := gitRoot(t.TempDir()); ok {
		t.Fatal("a folder with no .git gave a root")
	}
}

func TestLoadWrappers(t *testing.T) {
	dir := t.TempDir()
	p := WrappersPath(dir)
	if w := LoadWrappers(p); len(w.Dirs) != 0 {
		t.Fatalf("missing: %+v", w)
	}
	if err := os.WriteFile(p, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := LoadWrappers(p); len(w.Dirs) != 0 {
		t.Fatalf("bad: %+v", w)
	}
	want := Wrappers{Dirs: map[string]WrapperRepo{"/a/.git": {Repo: "o/r", Paths: []string{"scripts/x.sh"}}}}
	if err := os.WriteFile(p, []byte(`{"dirs":{"/a/.git":{"repo":"o/r","paths":["scripts/x.sh"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadWrappers(p); !slices.Equal(got.For("/a/.git"), want.For("/a/.git")) || got.Dirs["/a/.git"].Repo != "o/r" {
		t.Fatalf("got %+v", got)
	}
}

// wrapGit answers "remote get-url origin" by folder.
type wrapGit map[string]string

func (g wrapGit) Run(_ context.Context, dir string, _ []string, args ...string) (string, error) {
	if r, ok := g[dir]; ok && strings.Join(args, " ") == "remote get-url origin" {
		return r, nil
	}
	return "", errors.New("no remote")
}

type fakeSettings struct {
	mu    sync.Mutex
	paths map[string][]string
	err   error
}

func (f *fakeSettings) get(_ context.Context, repo string) (checks.VerifyRepoSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return checks.VerifyRepoSettings{Repo: repo, Wrappers: f.paths[repo]}, f.err
}

func TestWrapperSyncWrites(t *testing.T) {
	_, _, common := wrapRepo(t)
	other := filepath.Join(filepath.Dir(common), "..", "other", ".git")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	other, _ = filepath.EvalSymlinks(other)
	file := WrappersPath(t.TempDir())
	set := &fakeSettings{paths: map[string][]string{"o/r": {"scripts/test.changed.sh"}, "o/empty": nil}}
	s := NewWrapperSync(wrapGit{common: "git@github.com:o/r.git", other: "https://github.com/o/empty.git"}, file, nil)
	ctx := context.Background()
	s.check(ctx, []string{common, other}, set.get)
	w := LoadWrappers(file)
	if len(w.Dirs) != 1 || !slices.Equal(w.For(common), []string{"scripts/test.changed.sh"}) || w.Dirs[common].Repo != "o/r" {
		t.Fatalf("written %+v", w)
	}
	if st, err := os.Stat(file); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatalf("mode %v %v", st, err)
	}
	set.mu.Lock()
	set.err = errors.New("home is down")
	set.paths["o/r"] = nil
	set.mu.Unlock()
	s.check(ctx, []string{common, other}, set.get)
	if w := LoadWrappers(file); !slices.Equal(w.For(common), []string{"scripts/test.changed.sh"}) {
		t.Fatalf("a home error dropped the entry: %+v", w)
	}
	set.mu.Lock()
	set.err = nil
	set.mu.Unlock()
	s.check(ctx, []string{common, other}, set.get)
	if w := LoadWrappers(file); len(w.Dirs) != 0 {
		t.Fatalf("an empty list stayed: %+v", w)
	}
}

func TestWrapperSyncPoke(t *testing.T) {
	_, _, common := wrapRepo(t)
	file := WrappersPath(t.TempDir())
	set := &fakeSettings{paths: map[string][]string{"o/r": {"scripts/test.changed.sh"}}}
	s := NewWrapperSync(wrapGit{common: "git@github.com:o/r.git"}, file, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx, func() []string { return []string{common} }, set.get); close(done) }()
	s.Poke()
	deadline := time.Now().Add(5 * time.Second)
	for len(LoadWrappers(file).Dirs) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if !slices.Equal(LoadWrappers(file).For(common), []string{"scripts/test.changed.sh"}) {
		t.Fatal("Poke did not run a check")
	}
}
