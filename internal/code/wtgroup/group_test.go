package wtgroup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/internal/core/proc"
)

// fakeGit keeps the calls. branches are the branches that the root has. fail makes worktree add fail with stderr.
type fakeGit struct {
	mu       sync.Mutex
	calls    [][]string
	branches []string
	fail     bool
	stderr   string
}

func (g *fakeGit) Run(_ context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, append([]string{exe}, args...))
	last := args[len(args)-1]
	switch {
	case args[2] == "rev-parse" && args[3] == "--verify":
		if slices.Contains(g.branches, last) {
			return []byte(last + "\n"), nil, nil
		}
		return nil, nil, errors.New("exit status 1")
	case args[2] == "rev-parse":
		return []byte("main\n"), nil, nil
	case args[2] == "worktree":
		if g.fail {
			return nil, []byte(g.stderr), errors.New("exit status 128")
		}
		return nil, nil, nil
	}
	return nil, nil, fmt.Errorf("unexpected call %q", args)
}

func (g *fakeGit) gitCalls() [][]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

// root makes a root with the entries. git gives it a .git folder.
func root(t *testing.T, git bool, entries ...string) string {
	t.Helper()
	dir := t.TempDir()
	if git {
		entries = append(entries, ".git")
	}
	for _, e := range entries {
		if err := os.Mkdir(filepath.Join(dir, e), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestEnsureMakesAGitWorktree(t *testing.T) {
	git := &fakeGit{}
	m := New(git)
	ctx := context.Background()
	r := root(t, true)
	dir := filepath.Join(r, ".wt", "car-146")

	made, err := m.Ensure(ctx, r, dir, "car-146", "main")
	if err != nil || !made {
		t.Fatalf("made %v, %v", made, err)
	}
	want := [][]string{
		{"git", "-C", r, "rev-parse", "--verify", "--quiet", "refs/heads/car-146"},
		{"git", "-C", r, "worktree", "add", dir, "-b", "car-146", "main"},
	}
	if got := git.gitCalls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}

	// An empty branch is the lower-case name, and an empty base is the current branch of the root.
	git.calls = nil
	if made, err = m.Ensure(ctx, r, dir, "", ""); err != nil || !made {
		t.Fatalf("made %v, %v", made, err)
	}
	want = [][]string{
		{"git", "-C", r, "rev-parse", "--verify", "--quiet", "refs/heads/car-146"},
		{"git", "-C", r, "rev-parse", "--abbrev-ref", "HEAD"},
		{"git", "-C", r, "worktree", "add", dir, "-b", "car-146", "main"},
	}
	if got := git.gitCalls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}
}

func TestEnsureUsesAnExistingBranch(t *testing.T) {
	git := &fakeGit{branches: []string{"refs/heads/car-146"}}
	m := New(git)
	r := root(t, true)
	dir := filepath.Join(r, ".wt", "car-146")
	if made, err := m.Ensure(context.Background(), r, dir, "car-146", "main"); err != nil || !made {
		t.Fatalf("made %v, %v", made, err)
	}
	calls := git.gitCalls()
	if len(calls) != 2 || slices.Contains(calls[1], "-b") {
		t.Fatalf("calls %q", calls)
	}
	if got := calls[1]; !slices.Equal(got, []string{"git", "-C", r, "worktree", "add", dir, "car-146"}) {
		t.Fatalf("worktree add %q", got)
	}
}

func TestEnsureReportsAGitFailure(t *testing.T) {
	git := &fakeGit{fail: true, stderr: "fatal: not a valid object name: main"}
	m := New(git)
	r := root(t, true)
	if made, err := m.Ensure(context.Background(), r, filepath.Join(r, ".wt", "car-146"), "car-146", "main"); made || err == nil || err.Error() != "git worktree add: fatal: not a valid object name: main" {
		t.Fatalf("made %v, err %v", made, err)
	}
}

// gitRepo makes a real git repo on main with one commit. It reads no global git config, so a hook of the user
// does not refuse its commit.
func gitRepo(ctx context.Context, t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", dir},
		{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		if _, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v", args, err)
		}
	}
}

// gitAt runs git in dir and gives its output.
func gitAt(ctx context.Context, t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// linkTarget gives the target of the link p.
func linkTarget(t *testing.T, p string) string {
	t.Helper()
	target, err := os.Readlink(p)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// TestEnsureMakesARealWorktree runs git: the worktree is on a new branch, and a second call uses the branch.
func TestEnsureMakesARealWorktree(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	m := New(proc.Local{})
	ctx := context.Background()
	r := t.TempDir()
	gitRepo(ctx, t, r)
	dir := filepath.Join(r, ".wt", "car-146")
	made, err := m.Ensure(ctx, r, dir, "car-146", "")
	if err != nil || !made {
		t.Fatalf("made %v, %v", made, err)
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", dir, "branch", "--show-current").Output(); err != nil || strings.TrimSpace(string(out)) != "car-146" {
		t.Fatalf("branch %q %v", out, err)
	}
	if made, err := m.Ensure(ctx, r, dir, "car-146", ""); err != nil || made {
		t.Fatalf("the second call made the group again: %v %v", made, err)
	}
	// A second group of the same root gets its own branch.
	other := filepath.Join(r, ".wt", "other")
	if made, err := m.Ensure(ctx, r, other, "", ""); err != nil || !made {
		t.Fatalf("the second group: made %v, %v", made, err)
	}
}

func TestEnsureLinksTheRootEntries(t *testing.T) {
	git := &fakeGit{}
	m := New(git)
	r := root(t, false, "cli", "oversire", ".wt")
	if err := os.WriteFile(filepath.Join(r, "AGENTS.md"), []byte("# rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r, ".DS_Store"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r, ".wt", "oversire-12")
	made, err := m.Ensure(context.Background(), r, dir, "", "")
	if err != nil || !made {
		t.Fatalf("made %v, %v", made, err)
	}
	if len(git.calls) != 0 {
		t.Fatalf("a folder root runs no git: %q", git.calls)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"AGENTS.md", "cli", "oversire"}) {
		t.Fatalf("entries %q", names)
	}
	for _, n := range names {
		target, err := os.Readlink(filepath.Join(dir, n))
		if err != nil || target != filepath.Join("..", "..", n) {
			t.Fatalf("link %s: %q %v", n, target, err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "AGENTS.md")); err != nil || string(b) != "# rules" {
			t.Fatalf("the link does not reach the root entry: %q %v", b, err)
		}
	}
}

func TestEnsureKeepsAnExistingGroup(t *testing.T) {
	git := &fakeGit{}
	m := New(git)
	for _, isGit := range []bool{false, true} {
		r := root(t, isGit)
		dir := filepath.Join(r, ".wt", "car-146")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if made, err := m.Ensure(context.Background(), r, dir, "car-146", "main"); err != nil || made {
			t.Fatalf("git %v: made %v, %v", isGit, made, err)
		}
		if len(git.calls) != 0 {
			t.Fatalf("git %v: a group that is there runs git: %q", isGit, git.calls)
		}
		if _, err := os.Stat(filepath.Join(dir, "cli")); err == nil {
			t.Fatal("a group that is there got a link")
		}
	}
}

func TestEnsureRefusesAFolderOutsideWt(t *testing.T) {
	git := &fakeGit{}
	m := New(git)
	r := root(t, true)
	ctx := context.Background()
	for _, dir := range []string{filepath.Join(r, "car-146"), filepath.Join(r, ".wt"), filepath.Join(r, ".wt", "a", "b"), filepath.Join(r, "..", "elsewhere")} {
		made, err := m.Ensure(ctx, r, dir, "car-146", "main")
		if made || !errors.Is(err, ErrOutside) {
			t.Fatalf("%s: made %v, err %v", dir, made, err)
		}
		if !strings.Contains(err.Error(), "The folder "+dir+" is missing, and it is not in "+r+"/.wt.") {
			t.Fatalf("text %q", err)
		}
	}
	if len(git.calls) != 0 {
		t.Fatalf("a refused folder runs git: %q", git.calls)
	}
	if _, err := os.Stat(filepath.Join(r, ".wt")); err == nil {
		t.Fatal("a refused call made a folder")
	}
}

func TestEnsureMixedMakesWorktreesAndLinks(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	m := New(proc.Local{})
	ctx := context.Background()
	r := t.TempDir()
	for _, repo := range []string{"cli", "oversire"} {
		gitRepo(ctx, t, filepath.Join(r, repo))
	}
	if err := os.MkdirAll(filepath.Join(r, "cloud", "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r, "AGENTS.md"), []byte("# rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The run worktree: a worktree for each repo from main, and the other entries as links to the root.
	run := filepath.Join(r, ".wt", "epic-4a44bd")
	made, err := m.EnsureMixed(ctx, r, run, map[string]string{"cli": "main", "oversire": "main"}, "epic-4a44bd", "")
	if err != nil || !made {
		t.Fatalf("run worktree: made %v, %v", made, err)
	}
	if got := gitAt(ctx, t, filepath.Join(run, "cli"), "branch", "--show-current"); got != "epic-4a44bd" {
		t.Fatalf("the worktree of cli is on %s", got)
	}
	if got := linkTarget(t, filepath.Join(run, "AGENTS.md")); got != filepath.Join("..", "..", "AGENTS.md") {
		t.Fatalf("AGENTS.md links to %s", got)
	}
	if _, err := os.Lstat(filepath.Join(run, "cloud")); err != nil {
		t.Fatalf("a repo that is not in the list is not a link: %v", err)
	}

	// A worker group: a worktree for cli from the run branch; a link to the run worktree for oversire, and to the
	// root for the other entries. A second call makes nothing.
	work := filepath.Join(r, ".wt", "oversire-12")
	made, err = m.EnsureMixed(ctx, r, work, map[string]string{"cli": "epic-4a44bd"}, "oversire-12", run)
	if err != nil || !made {
		t.Fatalf("worker group: made %v, %v", made, err)
	}
	if got := gitAt(ctx, t, filepath.Join(work, "cli"), "branch", "--show-current"); got != "oversire-12" {
		t.Fatalf("the worktree of cli is on %s", got)
	}
	if got := gitAt(ctx, t, filepath.Join(work, "cli"), "merge-base", "oversire-12", "epic-4a44bd"); got != gitAt(ctx, t, filepath.Join(r, "cli"), "rev-parse", "main") {
		t.Fatalf("the branch of the worker starts at %s, not the run branch", got)
	}
	for link, want := range map[string]string{"oversire": filepath.Join("..", "epic-4a44bd", "oversire"), "AGENTS.md": filepath.Join("..", "..", "AGENTS.md")} {
		if got := linkTarget(t, filepath.Join(work, link)); got != want {
			t.Errorf("%s links to %s, want %s", link, got, want)
		}
	}
	if made, err = m.EnsureMixed(ctx, r, work, map[string]string{"cli": "epic-4a44bd"}, "oversire-12", run); err != nil || made {
		t.Fatalf("the second call: made %v, %v", made, err)
	}
}

func TestEnsureMixedKeepsAnExistingGroup(t *testing.T) {
	git := &fakeGit{}
	m := New(git)
	r := root(t, false, "cli")
	dir := filepath.Join(r, ".wt", "oversire-12")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	made, err := m.EnsureMixed(context.Background(), r, dir, map[string]string{"cli": "main"}, "oversire-12", "")
	if err != nil || made {
		t.Fatalf("made %v, %v", made, err)
	}
	if len(git.calls) != 0 {
		t.Fatalf("a group that is there runs git: %q", git.calls)
	}
	if _, err := os.Lstat(filepath.Join(dir, "cli")); err == nil {
		t.Fatal("a group that is there got an entry")
	}
	if made, err := m.EnsureMixed(context.Background(), r, filepath.Join(r, "elsewhere"), nil, "x", ""); made || !errors.Is(err, ErrOutside) {
		t.Fatalf("a folder outside .wt: made %v, %v", made, err)
	}
}

// TestRemoveMixedKeepsAnUnmergedBranch runs git: a branch with a commit that into does not hold stays, a merged
// branch goes, the links and the empty folder go, and the worktrees of the repos are pruned.
func TestRemoveMixedKeepsAnUnmergedBranch(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	m := New(proc.Local{})
	ctx := context.Background()
	r := t.TempDir()
	for _, repo := range []string{"a", "b"} {
		gitRepo(ctx, t, filepath.Join(r, repo))
	}
	if err := os.WriteFile(filepath.Join(r, "AGENTS.md"), []byte("# rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r, ".wt", "car-146")
	if made, err := m.EnsureMixed(ctx, r, dir, map[string]string{"a": "main", "b": "main"}, "car-146", ""); err != nil || !made {
		t.Fatalf("made %v, %v", made, err)
	}
	gitAt(ctx, t, filepath.Join(dir, "a"), "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "--allow-empty", "-m", "work")
	stay, err := m.RemoveMixed(ctx, r, dir, []string{"a", "b"}, "car-146", "main")
	if err != nil || !slices.Equal(stay, []string{"a"}) {
		t.Fatalf("stay %q, %v", stay, err)
	}
	if got := gitAt(ctx, t, filepath.Join(r, "a"), "branch", "--list", "car-146"); got != "car-146" {
		t.Errorf("the branch of a is gone or moved: %q", got)
	}
	if got := gitAt(ctx, t, filepath.Join(r, "b"), "branch", "--list", "car-146"); got != "" {
		t.Errorf("the branch of b stays: %q", got)
	}
	if _, err := os.Lstat(dir); err == nil {
		t.Error("the group folder is still there")
	}
	for _, repo := range []string{"a", "b"} {
		if got := gitAt(ctx, t, filepath.Join(r, repo), "worktree", "list", "--porcelain"); strings.Contains(got, dir) {
			t.Errorf("%s still lists the worktree: %s", repo, got)
		}
	}
	// A folder with a file that is not a link stays, with its name in the error.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RemoveMixed(ctx, r, dir, []string{"a", "b"}, "car-146", "main"); err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("a folder that is not empty: %v", err)
	}
}
