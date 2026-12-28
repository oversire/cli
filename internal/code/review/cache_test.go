package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/internal/tracker/work"

	"github.com/oversire/cli/internal/core/proc"
)

// countRunner counts the git calls and the most calls at the same time.
type countRunner struct {
	delay     time.Duration
	hold      chan struct{} // when set, a call waits until it closes
	calls     atomic.Int64
	now, most atomic.Int64
}

func (c *countRunner) Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	c.calls.Add(1)
	n := c.now.Add(1)
	defer c.now.Add(-1)
	for {
		m := c.most.Load()
		if n <= m || c.most.CompareAndSwap(m, n) {
			break
		}
	}
	time.Sleep(c.delay)
	if c.hold != nil {
		<-c.hold
	}
	return proc.Local{}.Run(ctx, exe, args, stdin)
}

func countRig(t *testing.T, root string) (*rig, *countRunner) {
	t.Helper()
	run := &countRunner{}
	r := &rig{Fakes: reviewtest.NewFakes(t)}
	r.Runner = run
	r.Engine = r.engine(root)
	return r, run
}

func TestCacheReadMakesNoGitCall(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"new.go": "package lib\n"})
	r, run := countRig(t, w.Root)
	if len(list(t, r)) != 1 || run.calls.Load() == 0 {
		t.Fatal("first read")
	}
	n := run.calls.Load()
	if len(list(t, r)) != 1 || run.calls.Load() != n {
		t.Fatalf("second read made %d git calls", run.calls.Load()-n)
	}
}

// The bug of OVERSIRE-421: a conflict that the agent fixed must not stay in the list.
func TestCacheLiveAfterRefChange(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := w.Group("app-1", "app")
	wt := filepath.Join(g, "app")
	w.Commit(wt, "Mine", map[string]string{"lib.go": "package lib\n\nfunc Mine() {}\n"})
	w.Commit(app, "Theirs", map[string]string{"lib.go": "package lib\n\nfunc Theirs() {}\n"})
	r, _ := countRig(t, w.Root)
	if s := list(t, r)[0]; s.Repos[0].Merge != MergeConflict {
		t.Fatalf("%+v", s.Repos[0])
	}
	w.Git(wt, "rebase", "-q", "-X", "theirs", "main")
	// No time passes: the read is in the settle time, and it is live.
	s := list(t, r)[0]
	if s.Repos[0].Merge != MergeFastForward || s.Repos[0].Behind != 0 || s.Repos[0].Ahead != 1 {
		t.Fatalf("%+v", s.Repos[0])
	}
}

func TestCacheLoopSettles(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	wt := filepath.Join(g, "app")
	w.Commit(wt, "Work", map[string]string{"new.go": "package lib\n"})
	r, run := countRig(t, w.Root)
	list(t, r)
	var mu sync.Mutex
	var keys []string
	changed := func(k string) { mu.Lock(); keys = append(keys, k); mu.Unlock() }
	ctx := context.Background()

	w.Commit(wt, "More", map[string]string{"more.go": "package lib\n"})
	n := run.calls.Load()
	r.cache.step(ctx, changed)
	if run.calls.Load() != n || len(keys) != 0 {
		t.Fatal("the change has not settled yet")
	}
	r.Clock.Add(settle)
	r.cache.step(ctx, changed)
	if run.calls.Load() == n || !slices.Equal(keys, []string{"APP-1"}) {
		t.Fatalf("calls %d, keys %v", run.calls.Load()-n, keys)
	}
	// The loop kept the new state: a read makes no git call.
	n = run.calls.Load()
	if s := list(t, r)[0]; s.Repos[0].Ahead != 2 || run.calls.Load() != n {
		t.Fatalf("%+v, %d calls", s.Repos[0], run.calls.Load()-n)
	}
	// The sweep computes an old state again, and tells nothing when it did not change.
	r.Clock.Add(sweepEvery)
	r.cache.step(ctx, changed)
	if run.calls.Load() == n || len(keys) != 1 {
		t.Fatalf("calls %d, keys %v", run.calls.Load()-n, keys)
	}
}

func TestCacheSettleMax(t *testing.T) {
	t.Parallel()
	m := mark{}
	start := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	m.done(start, nil)
	m.seen, m.stale, m.last = "x", start, start.Add(settleMax-time.Second)
	if !m.due(start.Add(settleMax)) {
		t.Fatal("a change that goes on is due after settleMax")
	}
	m.stale = start.Add(time.Minute)
	if m.due(start.Add(settleMax)) {
		t.Fatal("not due")
	}
}

func TestCacheGoneGroup(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"new.go": "package lib\n"})
	r, _ := countRig(t, w.Root)
	list(t, r)
	w.Git(app, "worktree", "remove", "--force", filepath.Join(g, "app"))
	if err := os.Remove(g); err != nil {
		t.Fatal(err)
	}
	if s := list(t, r); len(s) != 0 {
		t.Fatalf("%+v", s)
	}
	if len(r.cache.groups) != 0 {
		t.Fatal("the cache keeps a gone group")
	}
}

func TestCacheStoppedRequestKeepsResult(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"new.go": "package lib\n"})
	r, run := countRig(t, w.Root)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	page, err := r.List(ctx, ReviewCode, Fold{})
	if err != nil || len(page.Reviews) != 1 {
		t.Fatal(err, page.Reviews)
	}
	n := run.calls.Load()
	list(t, r)
	if run.calls.Load() != n {
		t.Fatal("the stopped read did not keep its result")
	}
}

func TestCacheParallel(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	w.Repo("cli")
	for _, k := range []string{"app-1", "app-2", "app-3"} {
		g := w.Group(k, "app", "cli")
		w.Commit(filepath.Join(g, "app"), "Work", map[string]string{k + ".go": "package lib\n"})
	}
	r, run := countRig(t, w.Root)
	run.delay = 20 * time.Millisecond
	if len(list(t, r)) != 3 {
		t.Fatal("three groups")
	}
	if run.most.Load() < 4 {
		t.Fatalf("at most %d git calls at the same time", run.most.Load())
	}
}

func TestCacheNotPushed(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	remote := filepath.Join(t.TempDir(), "app.git")
	w.Git(w.Root, "init", "-q", "--bare", remote)
	w.Git(app, "remote", "add", "origin", remote)
	w.Git(app, "push", "-q", "-u", "origin", "main")
	r, run := countRig(t, w.Root)
	notPushed := func() []work.NotPushed {
		page, err := r.List(context.Background(), "", Fold{})
		if err != nil {
			t.Fatal(err)
		}
		return page.NotPushed
	}
	if np := notPushed(); len(np) != 0 {
		t.Fatalf("%+v", np)
	}
	w.Commit(app, "Fix", map[string]string{"a.md": "a\n"})
	if np := notPushed(); len(np) != 1 || np[0].Ahead != 1 {
		t.Fatalf("%+v", np)
	}
	n := run.calls.Load()
	notPushed()
	if run.calls.Load() != n {
		t.Fatal("an unchanged base made git calls")
	}
	w.Git(app, "push", "-q")
	if np := notPushed(); len(np) != 0 {
		t.Fatalf("pushed: %+v", np)
	}
}

func TestCacheReadWaitIsBounded(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	wt := filepath.Join(g, "app")
	w.Commit(wt, "Work", map[string]string{"new.go": "package lib\n"})
	r, run := countRig(t, w.Root)
	if s := list(t, r); len(s) != 1 || s[0].Repos[0].Ahead != 1 {
		t.Fatalf("%+v", s)
	}
	w.Commit(wt, "More", map[string]string{"more.go": "package lib\n"})
	g2 := w.Group("app-2", "app")
	w.Commit(filepath.Join(g2, "app"), "Work", map[string]string{"two.go": "package lib\n"})
	run.hold = make(chan struct{})
	release := sync.OnceFunc(func() { close(run.hold) })
	defer release()
	time.AfterFunc(30*time.Second, release) // a read with no limit then gives the new state and fails
	r.cache.readWait = 20 * time.Millisecond

	s := list(t, r)
	release()
	if len(s) != 1 || s[0].Repos[0].Ahead != 1 {
		t.Fatalf("the first read must give the kept state and skip the new group: %+v", s)
	}
	// Each group refreshes on its own, so the new group can show before APP-1 has its new state.
	fresh := func() bool {
		if len(s) != 2 {
			return false
		}
		for _, row := range s {
			if row.Key == "APP-1" && row.Repos[0].Ahead != 2 {
				return false
			}
		}
		return true
	}
	for range 300 {
		if s = list(t, r); fresh() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !fresh() {
		t.Fatalf("a later read must give the new group and the new state of APP-1: %+v", s)
	}
}

func TestCacheOneComputePerGroup(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	wt := filepath.Join(g, "app")
	w.Commit(wt, "Work", map[string]string{"new.go": "package lib\n"})
	r, run := countRig(t, w.Root)
	list(t, r)
	run.delay = 20 * time.Millisecond

	w.Commit(wt, "One", map[string]string{"one.go": "package lib\n"})
	n := run.calls.Load()
	list(t, r)
	one := run.calls.Load() - n

	w.Commit(wt, "Two", map[string]string{"two.go": "package lib\n"})
	n = run.calls.Load()
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			list(t, r)
		}()
	}
	wg.Wait()
	if got := run.calls.Load() - n; got != one {
		t.Fatalf("%d git calls for two reads, %d for one", got, one)
	}
}

func TestCacheRecomputesAfterFetch(t *testing.T) {
	t.Parallel()
	w, _, wt, bare := staleRig(t)
	r, _ := countRig(t, w.Root)
	pr := prOf("app", "app-1", w.Git(wt, "rev-parse", "HEAD"), 7, PROpen)
	if _, err := r.Ready(context.Background(), "APP-1", ReviewReady{Mode: ReviewModePR, PRs: []ReviewPR{pr}}); err != nil {
		t.Fatal(err)
	}
	if s := list(t, r)[0]; s.Repos[0].Behind != 0 {
		t.Fatalf("%+v", s.Repos[0])
	}
	w.OriginCommit(bare, "Third", map[string]string{"third.go": "package lib\n"})
	w.Git(filepath.Join(w.Root, "app"), "fetch", "-q", "origin")
	if s := list(t, r)[0]; s.Repos[0].Behind != 1 {
		t.Fatalf("a fetch must make the entry stale: %+v", s.Repos[0])
	}
}

func TestCacheRecomputesOnModeChange(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"new.go": "package lib\n"})
	_, run := countRig(t, w.Root)
	c := NewCache(NewGit(run), nil, time.Now)
	ctx := context.Background()
	gr, _ := readGroup(w.Root, "app-1")
	c.states(ctx, []group{gr})
	n := run.calls.Load()
	c.states(ctx, []group{gr})
	if run.calls.Load() != n {
		t.Fatal("no change must make no git call")
	}
	gr.pr = true
	c.states(ctx, []group{gr})
	if run.calls.Load() == n {
		t.Fatal("a new mode must compute again")
	}
	n = run.calls.Load()
	c.states(ctx, []group{gr})
	if run.calls.Load() != n {
		t.Fatal("the same mode must make no git call")
	}
	gr.prBase = map[string]string{"app": "dev"}
	c.states(ctx, []group{gr})
	if run.calls.Load() == n {
		t.Fatal("a new base must compute again")
	}
}
