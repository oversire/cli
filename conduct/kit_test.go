package conduct

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/proc"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
)

// recordingGit runs the real git and keeps each call. mise refuses, as on a machine that has no mise.
type recordingGit struct {
	proc.Local
	calls []string
}

func (g *recordingGit) Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	g.calls = append(g.calls, exe+" "+strings.Join(args, " "))
	if exe == "mise" {
		return nil, []byte("no mise"), errors.New("exit status 1")
	}
	return g.Local.Run(ctx, exe, args, stdin)
}

// gitAt runs git in dir and gives its output.
func gitAt(t *testing.T, ctx context.Context, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitRoot makes a root with the git repos of the workspace, each on main with one commit. It reads no global git
// config, so a hook of the user does not refuse its commits.
func gitRoot(t *testing.T, ctx context.Context, repos ...string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	for _, repo := range repos {
		gitRepo(t, ctx, filepath.Join(root, repo))
	}
	return root
}

// gitRepo makes a real git repo on main with one commit.
func gitRepo(t *testing.T, ctx context.Context, dir string) {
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

func linkTarget(t *testing.T, p string) string {
	t.Helper()
	target, err := os.Readlink(p)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func TestKitReposListsTheGitFolders(t *testing.T) {
	ctx := context.Background()
	root := gitRoot(t, ctx, "cli", "oversire")
	if err := os.Mkdir(filepath.Join(root, "agent-binder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := NewKit(&recordingGit{}, verify.NewGit())
	repos, err := k.Repos(root)
	if err != nil || !reflect.DeepEqual(repos, []string{"cli", "oversire"}) {
		t.Fatalf("%q %v", repos, err)
	}
	if _, err := k.Repos(filepath.Join(root, "nope")); err == nil {
		t.Fatal("a root that is not there")
	}
}

func TestKitBranchMakesTheRunWorktree(t *testing.T) {
	ctx := context.Background()
	root := gitRoot(t, ctx, "cli", "oversire", "cloud")
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := &recordingGit{}
	k := NewKit(g, verify.NewGit())
	run := filepath.Join(root, ".wt", "epic-4a44bd")
	base, err := k.Branch(ctx, root, "epic-4a44bd", []string{"cli", "oversire"})
	if err != nil || !reflect.DeepEqual(base, map[string]string{"cli": gitAt(t, ctx, filepath.Join(root, "cli"), "rev-parse", "main"), "oversire": gitAt(t, ctx, filepath.Join(root, "oversire"), "rev-parse", "main")}) {
		t.Fatalf("%v %v", base, err)
	}
	if got := gitAt(t, ctx, filepath.Join(run, "cli"), "branch", "--show-current"); got != "epic-4a44bd" {
		t.Fatalf("the worktree of cli is on %s", got)
	}
	if got := linkTarget(t, filepath.Join(run, "AGENTS.md")); got != filepath.Join("..", "..", "AGENTS.md") {
		t.Fatalf("AGENTS.md links to %s", got)
	}
	// A run worktree that is there is used: no new worktree, the same base.
	g.calls = nil
	if base, err = k.Branch(ctx, root, "epic-4a44bd", []string{"cli", "oversire"}); err != nil || len(base) != 2 || slices.ContainsFunc(g.calls, func(c string) bool { return strings.Contains(c, "worktree add") }) {
		t.Fatalf("%v %v %q", base, err, g.calls)
	}
	// A repo with no main branch stops before anything is made.
	gitAt(t, ctx, filepath.Join(root, "cloud"), "branch", "-m", "main", "trunk")
	if _, err := k.Branch(ctx, root, "epic-x", []string{"cloud"}); err == nil || err.Error() != "The repo cloud has no main branch." {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".wt", "epic-x")); err == nil {
		t.Fatal("the group of a refused branch is there")
	}
}

func TestKitGroupForksFromTheRunBranch(t *testing.T) {
	ctx := context.Background()
	root := gitRoot(t, ctx, "cli", "oversire", "cloud")
	if err := os.MkdirAll(filepath.Join(root, "cloud", "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cli", "mise.toml"), []byte("[tools]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, ctx, filepath.Join(root, "cli"), "add", "mise.toml")
	gitAt(t, ctx, filepath.Join(root, "cli"), "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "-m", "mise")
	g := &recordingGit{}
	k := NewKit(g, verify.NewGit())
	if _, err := k.Branch(ctx, root, "epic-4a44bd", []string{"cli", "oversire", "cloud"}); err != nil {
		t.Fatal(err)
	}
	run := wire.ConductRun{ID: "r-4a44bd", Root: root, Branch: "epic-4a44bd", Worktree: filepath.Join(root, ".wt", "epic-4a44bd"), Repos: []string{"cli", "oversire", "cloud"}}
	// The run branch goes on after the fork: the worker branch starts there, not at main.
	gitAt(t, ctx, filepath.Join(run.Worktree, "cli"), "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "--allow-empty", "-m", "on the run branch")
	runHead := gitAt(t, ctx, filepath.Join(run.Worktree, "cli"), "rev-parse", "HEAD")
	// The run worktree trusts mise in the worktrees that have a mise.toml: cli, which the root commits.
	if !slices.Contains(g.calls, "mise trust -q "+filepath.Join(run.Worktree, "cli", "mise.toml")) {
		t.Fatalf("%q", g.calls)
	}
	g.calls = nil
	dir, err := k.Group(ctx, run, wire.ConductWorker{Key: "OVERSIRE-12", Repos: []string{"cli"}})
	if err != nil || dir != filepath.Join(root, ".wt", "oversire-12") {
		t.Fatalf("%s %v", dir, err)
	}
	if got := gitAt(t, ctx, filepath.Join(dir, "cli"), "branch", "--show-current"); got != "oversire-12" {
		t.Fatalf("the worktree of cli is on %s", got)
	}
	if got := gitAt(t, ctx, filepath.Join(dir, "cli"), "merge-base", "oversire-12", "epic-4a44bd"); got != runHead {
		t.Fatalf("the worker branch starts at %s, not at the head of the run branch %s", got, runHead)
	}
	if got := linkTarget(t, filepath.Join(dir, "oversire")); got != filepath.Join("..", "epic-4a44bd", "oversire") {
		t.Fatalf("oversire links to %s", got)
	}
	// A repo of the run that the ticket does not name is a link to the run worktree, even when it has a
	// node_modules: the group makes that link only in its own worktree.
	if got := linkTarget(t, filepath.Join(dir, "cloud")); got != filepath.Join("..", "epic-4a44bd", "cloud") {
		t.Fatalf("cloud links to %s", got)
	}
	if st, err := os.Lstat(filepath.Join(run.Worktree, "cloud")); err != nil || st.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the run worktree made a node_modules link or lost its worktree: %v", err)
	}
	// mise is trusted in the worktree that has a mise.toml. A mise that refuses is no error: the trust is a step
	// of the group, not a gate.
	if !slices.Contains(g.calls, "mise trust -q "+filepath.Join(dir, "cli", "mise.toml")) || len(g.calls) != 4 {
		t.Fatalf("%q", g.calls)
	}
	// With cloud in the repos of the ticket, its worktree gets the node_modules of the root. A worktree with no
	// mise.toml asks no trust.
	g.calls = nil
	dir, err = k.Group(ctx, run, wire.ConductWorker{Key: "OVERSIRE-13", Repos: []string{"cloud"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := linkTarget(t, filepath.Join(dir, "cloud", "node_modules")); got != filepath.Join("..", "..", "..", "cloud", "node_modules") || len(g.calls) != 3 {
		t.Fatalf("node_modules links to %s, calls %q", got, g.calls)
	}
	// A group that is there is used, with its worktrees and its links as they are.
	if _, err = k.Group(ctx, run, wire.ConductWorker{Key: "OVERSIRE-13", Repos: []string{"cli", "cloud"}}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(filepath.Join(dir, "cli")); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("a group that is there got a new worktree: %v %v", err, st)
	}
}

// recFetch is a verify.Git that keeps each call with its env, and answers a fixed commit for a rev-parse. It runs
// no git: the fetch of a test has no server.
type recFetch struct {
	calls, envs [][]string
}

func (g *recFetch) Run(_ context.Context, _ string, env []string, args ...string) (string, error) {
	g.calls, g.envs = append(g.calls, args), append(g.envs, env)
	if args[0] == "rev-parse" {
		return "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c", nil
	}
	return "", nil
}

// The copy of a branch between the daemons sends the group token in the env, never in argv (OVERSIRE-1158).
func TestKitFetchUsesTheTokenInTheEnv(t *testing.T) {
	g := &recFetch{}
	k := NewKit(&recordingGit{}, g)
	into := "refs/oversire/conduct/r-4a44bd/base"
	sha, err := k.Fetch(context.Background(), filepath.Join("w", "cli"), "http://mbp.tail.ts.net:7690", "tok-mba", "r-4a44bd", "cli", "epic-4a44bd", into)
	if err != nil || sha != "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c" {
		t.Fatalf("%s %v", sha, err)
	}
	fetch := []string{"fetch", "--no-tags", "http://mbp.tail.ts.net:7690/v1/conduct/git/r-4a44bd/cli.git", "+refs/heads/epic-4a44bd:" + into}
	if !slices.Equal(g.calls[0], fetch) || !slices.Equal(g.envs[0], []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Bearer tok-mba"}) {
		t.Fatalf("%q %q", g.calls[0], g.envs[0])
	}
	for _, a := range g.calls[0] {
		if strings.Contains(a, "tok-mba") {
			t.Fatalf("the token is in argv: %q", g.calls[0])
		}
	}
	// The commit of the new ref is read with no env.
	if !slices.Equal(g.calls[1], []string{"rev-parse", "--verify", into}) || len(g.envs[1]) != 0 {
		t.Fatalf("%q %q", g.calls[1], g.envs[1])
	}
	// A git failure gives its text.
	k = NewKit(&recordingGit{}, failGit{})
	if _, err := k.Fetch(context.Background(), "w", "http://mbp:7690", "t", "r-4a44bd", "cli", "main", into); err == nil || err.Error() != "fatal: unable to access" {
		t.Fatalf("%v", err)
	}
}

// failGit is a verify.Git whose fetch fails with the first line of stderr.
type failGit struct{}

func (failGit) Run(context.Context, string, []string, ...string) (string, error) {
	return "", errors.New("fatal: unable to access")
}

// The mirror run worktree of another machine is detached at the fetched run branch, with a link to each other
// entry of the root, and it moves when the run branch goes on (OVERSIRE-1158).
func TestKitMirrorMovesToANewRef(t *testing.T) {
	ctx := context.Background()
	root := gitRoot(t, ctx, "cli", "oversire")
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(root, "cli")
	gitAt(t, ctx, cli, "branch", "epic-4a44bd")
	refs := map[string]string{"cli": gitAt(t, ctx, cli, "rev-parse", "main"), "oversire": gitAt(t, ctx, filepath.Join(root, "oversire"), "rev-parse", "main")}
	k := NewKit(&recordingGit{}, verify.NewGit())
	if err := k.Mirror(ctx, root, "epic-4a44bd", refs); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(root, ".wt", "epic-4a44bd")
	if got := gitAt(t, ctx, filepath.Join(mirror, "cli"), "rev-parse", "HEAD"); got != refs["cli"] || gitAt(t, ctx, filepath.Join(mirror, "cli"), "branch", "--show-current") != "" {
		t.Fatalf("the mirror is at %s on %q", got, gitAt(t, ctx, filepath.Join(mirror, "cli"), "branch", "--show-current"))
	}
	if got := linkTarget(t, filepath.Join(mirror, "AGENTS.md")); got != filepath.Join("..", "..", "AGENTS.md") {
		t.Fatalf("AGENTS.md links to %s", got)
	}
	if _, err := os.Lstat(filepath.Join(mirror, "cli", "node_modules")); err == nil {
		t.Fatal("the mirror made a link for a repo that is not there")
	}
	// The run branch goes on: the mirror moves to the new commit, in a mirror that is there.
	gitAt(t, ctx, cli, "checkout", "-q", "epic-4a44bd")
	if err := os.WriteFile(filepath.Join(cli, "feat.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, ctx, cli, "add", "feat.txt")
	gitAt(t, ctx, cli, "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "-m", "on the run branch")
	refs["cli"] = gitAt(t, ctx, cli, "rev-parse", "HEAD")
	gitAt(t, ctx, cli, "checkout", "-q", "main")
	if err := k.Mirror(ctx, root, "epic-4a44bd", refs); err != nil {
		t.Fatal(err)
	}
	if got := gitAt(t, ctx, filepath.Join(mirror, "cli"), "rev-parse", "HEAD"); got != refs["cli"] {
		t.Fatalf("the mirror is at %s, not at %s", got, refs["cli"])
	}
	// A repo that the root does not have fails the mirror, and the half-made mirror goes.
	if err := k.Mirror(ctx, root, "epic-other", map[string]string{"cloud": refs["cli"]}); err == nil || !strings.HasPrefix(err.Error(), "git worktree") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".wt", "epic-other")); err == nil {
		t.Fatal("a failed mirror left its folder")
	}
}
