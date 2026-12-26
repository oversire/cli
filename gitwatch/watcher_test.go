package gitwatch

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/wire"
)

type rows struct {
	mu  sync.Mutex
	got []wire.EventDraft
	ses []string
}

func (r *rows) AddSession(_ context.Context, session string, d wire.EventDraft) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got, r.ses = append(r.got, d), append(r.ses, session)
}

func (r *rows) take() []wire.EventDraft {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.got
	r.got, r.ses = nil, nil
	return out
}

type book []wire.DaemonSession

func (b book) All() []wire.DaemonSession { return b }

func script(t *testing.T, root, step string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fixture script needs sh")
	}
	if out, err := exec.Command("sh", "testdata/make-repo.sh", root, step).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", step, err, out)
	}
}

// testGit runs git. The package review reaches this package, so the test cannot import it.
type testGit struct{}

func (testGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	return strings.TrimRight(string(out), "\n"), err
}

func setup(t *testing.T, sessions Sessions) (string, *rows, func() *Watcher) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script(t, root, "base")
	out := &rows{}
	cursors := filepath.Join(t.TempDir(), "gitwatch.json")
	mk := func() *Watcher {
		return NewWatcher(testGit{}, sessions, out, events.NewResolver(nil, nil),
			func(context.Context) []string { return []string{root} }, cursors, nil)
	}
	return root, out, mk
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-C", dir}, args...)...)
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Dev", "GIT_AUTHOR_EMAIL=dev@example.com", "GIT_COMMITTER_NAME=Dev", "GIT_COMMITTER_EMAIL=dev@example.com")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func byKind(got []wire.EventDraft) map[string][]wire.EventDraft {
	m := map[string][]wire.EventDraft{}
	for _, d := range got {
		m[d.Kind] = append(m[d.Kind], d)
	}
	return m
}

func TestReflogRows(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	w := mk()
	if n := w.Scan(ctx); n != 0 {
		t.Fatalf("the first read gives %d rows", n)
	}
	script(t, root, "work")
	w.Scan(ctx)
	got := out.take()
	var kinds []string
	for _, d := range got {
		kinds = append(kinds, d.Kind)
	}
	sort.Strings(kinds)
	want := []string{"git.commit", "git.commit", "git.commit", "git.merge", "git.push", "git.rebase", "git.reset", "worktree.added"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds %v, want %v", kinds, want)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, d := range got {
		if p := cat.Problems(d); len(p) > 0 {
			t.Errorf("%s: %v", d.ID, p)
		}
		if ids[d.ID] {
			t.Errorf("same id %s", d.ID)
		}
		ids[d.ID] = true
	}
	k := byKind(got)
	wt := filepath.Join(root, ".wt", "app-7", "app")
	var add wire.EventDraft
	for _, d := range k["git.commit"] {
		if d.Summary == "Add b" {
			add = d
		}
	}
	var p map[string]any
	json.Unmarshal(add.Payload, &p)
	if add.Item != "APP-7" || add.ActorType != wire.ActorHuman || add.Actor != "dev@example.com" || p["worktree"] != wt ||
		p["files"] != 1.0 || p["add"] != 2.0 || p["del"] != 0.0 {
		t.Errorf("commit %+v %s", add, add.Payload)
	}
	m := k["git.merge"][0]
	json.Unmarshal(m.Payload, &p)
	if m.Summary != "Merged app-7 into main" || m.Item != "APP-7" || p["mode"] != "fastForward" || p["commits"] != 2.0 || p["from"] == nil || m.ID != "git:"+p["sha"].(string)+":refs/heads/main" {
		t.Errorf("merge %+v %s", m, m.Payload)
	}
	if push := k["git.push"][0]; push.ID != "git:"+p["sha"].(string)+":refs/remotes/origin/main" || push.Summary != "Pushed main to origin" {
		t.Errorf("push %+v", push)
	}
	if r := k["git.rebase"][0]; r.Item != "APP-7" {
		t.Errorf("rebase %+v", r)
	}
	if r := k["git.reset"][0]; r.Summary != "Reset app-7 to HEAD~1" {
		t.Errorf("reset %+v", r)
	}
	if a := k["worktree.added"][0]; a.Item != "APP-7" || a.Summary != "Added worktree app on app-7" {
		t.Errorf("worktree %+v", a)
	}

	// A second read, and a new watcher on the same cursors, give no rows.
	if n := w.Scan(ctx); n != 0 {
		t.Fatalf("second read: %d rows", n)
	}
	if n := mk().Scan(ctx); n != 0 {
		t.Fatalf("restart: %d rows", n)
	}

	if out, err := exec.Command("git", "-C", filepath.Join(root, "app"), "worktree", "remove", "--force", wt).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w.Scan(ctx)
	if got := out.take(); len(got) != 1 || got[0].Kind != wire.KindWorktreeRemoved || got[0].Item != "APP-7" {
		t.Fatalf("%+v", got)
	}
}

func TestAgentCommit(t *testing.T) {
	t.Parallel()
	var sessions book
	root, out, mk := setup(t, &sessions)
	ctx := context.Background()
	w := mk()
	w.Scan(ctx)
	wt := filepath.Join(root, ".wt", "app-7", "app")
	sessions = book{{ID: "s1", Key: "work:APP-7", Harness: "claude", State: wire.PhaseWorking, Cwd: wt}}
	script(t, root, "work")
	w.Scan(ctx)
	out.mu.Lock()
	defer out.mu.Unlock()
	agent := 0
	for i, d := range out.got {
		if d.Kind == wire.KindGitCommit && d.Summary == "Add b" && (d.ActorType != wire.ActorAgent || out.ses[i] != "s1" || d.Actor != "") {
			t.Errorf("%+v %q", d, out.ses[i])
		}
		if d.ActorType == wire.ActorAgent {
			agent++
		}
	}
	// The worktree rows: commits, rebase and reset. The main rows stay human.
	if agent != 4 {
		t.Errorf("agent rows %d", agent)
	}
}

// A turn that ends before the scan still owns its commit. A commit after the turn is human.
func TestCommitBeforeTheTurnEnded(t *testing.T) {
	t.Parallel()
	var sessions book
	root, out, mk := setup(t, &sessions)
	ctx := context.Background()
	w := mk()
	w.Scan(ctx)
	wt := filepath.Join(root, ".wt", "app-7", "app")
	git(t, filepath.Join(root, "app"), "worktree", "add", "-q", wt, "-b", "app-7")
	w.Scan(ctx)
	git(t, wt, "commit", "--allow-empty", "-qm", "In the turn")
	sessions = book{{ID: "s1", Harness: "claude", State: wire.PhaseWaiting, StateSince: time.Now().Add(time.Second), Cwd: wt}}
	w.Scan(ctx)
	sessions[0].StateSince = time.Now().Add(-time.Hour)
	git(t, wt, "commit", "--allow-empty", "-qm", "After the turn")
	w.Scan(ctx)
	out.mu.Lock()
	defer out.mu.Unlock()
	got := map[string]wire.ActorType{}
	for _, d := range out.got {
		if d.Kind == wire.KindGitCommit {
			got[d.Summary] = d.ActorType
		}
	}
	if got["In the turn"] != wire.ActorAgent || got["After the turn"] != wire.ActorHuman {
		t.Errorf("%v", got)
	}
}

func TestWatcherWorktrees(t *testing.T) {
	t.Parallel()
	root, _, mk := setup(t, nil)
	ctx := context.Background()
	git(t, filepath.Join(root, "app"), "worktree", "add", "-q", "-b", "quick", filepath.Join(root, "quick"))
	w := mk()
	w.Scan(ctx)
	got := w.Worktrees()
	if len(got) != 1 || got[0] != (Worktree{Path: filepath.Join(root, "quick"), Branch: "quick", Repo: filepath.Join(root, "app"), Base: "main"}) {
		t.Fatalf("%+v", got)
	}
}

// TestExpectedRemoval gives the row of a removal the actor that was told before it.
func TestExpectedRemoval(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	app, w := filepath.Join(root, "app"), mk()
	for _, tc := range []struct {
		name   string
		expect bool
		fails  bool // the folder stays at the first try, and a person removes it by hand
		actor  wire.ActorType
		who    string
	}{
		{name: "expected", expect: true, actor: wire.ActorSystem, who: "cleanup"},
		{name: "not expected", actor: wire.ActorHuman},
		{name: "cancelled", expect: true, fails: true, actor: wire.ActorHuman},
	} {
		dir := filepath.Join(root, "quick")
		git(t, app, "worktree", "add", "-q", "-B", "quick", dir)
		w.Refresh(ctx)
		w.Scan(ctx)
		out.take()
		if tc.expect {
			cancel := w.Expect(dir, wire.ActorSystem, "cleanup")
			if tc.fails {
				cancel()
			}
		}
		git(t, app, "worktree", "remove", dir)
		w.Scan(ctx)
		got := byKind(out.take())[wire.KindWorktreeRemoved]
		if len(got) != 1 || got[0].ActorType != tc.actor || got[0].Actor != tc.who {
			t.Fatalf("%s: %+v", tc.name, got)
		}
	}
}

func TestFetchFastForwardIsAMerge(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	app := filepath.Join(root, "app")
	clone := filepath.Join(t.TempDir(), "clone") // outside the root: the watcher does not scan it
	git(t, app, "clone", "-q", "-b", "main", filepath.Join(root, "remote.git"), clone)
	git(t, clone, "commit", "--allow-empty", "-qm", "Other item", "-m", "Item: APP-9")
	git(t, clone, "push", "-q", "origin", "main")
	git(t, app, "checkout", "-q", "-b", "dev")
	w := mk()
	w.Scan(ctx)
	out.take()

	// A plain fetch moves origin/main only: no row.
	git(t, app, "fetch", "-q", "origin")
	w.Scan(ctx)
	if got := out.take(); len(got) != 0 {
		t.Fatalf("a plain fetch gave %+v", got)
	}

	// The command of the base sync of review merge. Git writes it into the reflog of main.
	git(t, clone, "commit", "--allow-empty", "-qm", "Next")
	git(t, clone, "push", "-q", "origin", "main")
	git(t, app, "fetch", "--quiet", "origin", "main:main")
	log, err := os.ReadFile(filepath.Join(app, ".git", "logs", "refs", "heads", "main"))
	if err != nil || !strings.Contains(string(log), "\tfetch --quiet origin main:main: fast-forward\n") {
		t.Fatalf("%v: the reflog of main is\n%s", err, log)
	}
	w.Scan(ctx)
	got := out.take()
	if len(got) != 1 || got[0].Kind != wire.KindGitMerge {
		t.Fatalf("%+v", got)
	}
	var p map[string]any
	json.Unmarshal(got[0].Payload, &p)
	if got[0].Summary != "Merged origin/main into main" || p["mode"] != "fastForward" || p["branch"] != "origin/main" || p["ref"] != "refs/heads/main" || p["commits"] != 2.0 {
		t.Fatalf("%+v %s", got[0], got[0].Payload)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if probs := cat.Problems(got[0]); len(probs) > 0 {
		t.Fatal(probs)
	}
}

func TestFetchFF(t *testing.T) {
	for msg, want := range map[string]string{
		"fetch --quiet origin main:main: fast-forward":                        "origin/main",
		"fetch origin main:main: fast-forward":                                "origin/main",
		"fetch -q --no-tags up +refs/heads/dev:refs/heads/main: fast-forward": "up/dev",
		"fetch origin main:other: fast-forward":                               "",
		"fetch origin main: fast-forward":                                     "",
		"fetch origin main:main: forced-update":                               "",
		"merge origin/main: Fast-forward":                                     "",
	} {
		if got := fetchFF(msg, "main"); got != want {
			t.Errorf("%q: got %q, want %q", msg, got, want)
		}
	}
}

func pushes(w *Watcher) func() []Push {
	var mu sync.Mutex
	var got []Push
	w.OnPush(func(_ context.Context, p Push) {
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
	})
	return func() []Push {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func TestOnPushCallsListeners(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	app := filepath.Join(root, "app")
	w := mk()
	got := pushes(w)
	w.Scan(ctx)
	git(t, app, "commit", "--allow-empty", "-qm", "Next")
	git(t, app, "push", "-q", "origin", "main")
	w.Scan(ctx)
	sha := strings.TrimSpace(gitOut(t, app, "rev-parse", "HEAD"))
	p := got()
	if len(p) != 1 || p[0].SHA != sha || p[0].Remote != "origin" || p[0].Branch != "main" || p[0].Ref != "refs/remotes/origin/main" ||
		p[0].Dir != app || p[0].Email != "dev@example.com" || p[0].Agent {
		t.Fatalf("%+v", p)
	}
	k := byKind(out.take())
	if len(k["git.push"]) != 1 || k["git.push"][0].ID != "git:"+sha+":refs/remotes/origin/main" {
		t.Fatalf("%+v", k["git.push"])
	}
	if dirs := w.GitDirs(); len(dirs) != 1 || dirs[0] != filepath.Join(app, ".git") {
		t.Fatalf("git dirs %v", dirs)
	}
}

func TestOnPushNotForCommit(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	w := mk()
	got := pushes(w)
	w.Scan(ctx)
	git(t, filepath.Join(root, "app"), "commit", "--allow-empty", "-qm", "Next")
	w.Scan(ctx)
	if p := got(); len(p) != 0 {
		t.Fatalf("%+v", p)
	}
	if k := byKind(out.take()); len(k["git.commit"]) != 1 {
		t.Fatalf("%+v", k)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	b, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
