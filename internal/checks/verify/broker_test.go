package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/session"
)

// fakeGit answers the git calls of a Keyer. The folder of a call is its own root.
type fakeGit struct {
	mu       sync.Mutex
	tree     string
	notRepo  bool
	treeRuns int
	branch   string
}

func (g *fakeGit) Run(_ context.Context, dir string, _ []string, args ...string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.notRepo:
		return "", errors.New("fatal: not a git repository")
	case args[0] == "rev-parse" && args[1] == "--show-toplevel":
		return dir, nil
	case args[0] == "rev-parse" && args[1] == "HEAD":
		return "head1\nheadtree", nil
	case args[0] == "rev-parse":
		return "no-index", nil
	case args[0] == "write-tree":
		g.treeRuns++
		return g.tree, nil
	case args[0] == "add", args[0] == "ls-files":
		return "", nil
	case args[0] == "branch" && g.branch != "":
		return g.branch, nil
	}
	return "", errors.New("no remote")
}

func (g *fakeGit) setTree(t string) { g.mu.Lock(); g.tree = t; g.mu.Unlock() }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeRunner runs no process. A run waits for release when block is set.
// With pid set, it reports pid to Spec.Started, plus one for each earlier call.
type fakeRunner struct {
	mu      sync.Mutex
	specs   []proc.Spec
	result  proc.Result
	output  string
	early   string // written before the run waits
	block   chan struct{}
	started chan struct{}
	pid     int
}

func newFakeRunner() *fakeRunner { return &fakeRunner{started: make(chan struct{}, 16)} }

func (f *fakeRunner) Run(ctx context.Context, s proc.Spec) proc.Result {
	f.mu.Lock()
	f.specs = append(f.specs, s)
	res, out, block, pid := f.result, f.output, f.block, f.pid
	early := f.early
	if pid > 0 {
		pid += len(f.specs) - 1
	}
	f.mu.Unlock()
	if pid > 0 && s.Started != nil {
		s.Started(pid)
	}
	_, _ = io.WriteString(s.Out, early)
	f.started <- struct{}{}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return proc.Result{Exit: 143, Cancelled: true}
		}
	}
	_, _ = io.WriteString(s.Out, out)
	return res
}

func (f *fakeRunner) calls() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.specs) }

// envCount gives how many entries of env have the name.
func envCount(env []string, name string) int {
	n := 0
	for _, e := range env {
		if strings.HasPrefix(e, name+"=") {
			n++
		}
	}
	return n
}

type toolRow struct {
	run     checks.VerifyRun
	machine string
	tool    checks.VerifyToolchain
}

// endRows also has OnToolInstalled: the broker finds it with a type check (ToolRows).
type endRows struct {
	mu    sync.Mutex
	runs  []checks.VerifyRun
	sess  []session.DaemonSession
	tools []toolRow
	deps  []string // manager and folder of each install: "npm web"
	stall []stallRow
}

type stallRow struct {
	run     checks.VerifyRun
	episode int
	idle    time.Duration
}

func (e *endRows) OnStalled(_ context.Context, r checks.VerifyRun, _ session.DaemonSession, episode int, idle time.Duration) {
	e.mu.Lock()
	e.stall = append(e.stall, stallRow{r, episode, idle})
	e.mu.Unlock()
}

func (e *endRows) stalls() []stallRow { e.mu.Lock(); defer e.mu.Unlock(); return slices.Clone(e.stall) }

func (e *endRows) OnDepsInstalled(_ context.Context, _ checks.VerifyRun, _, repo, path, manager, _ string, _ time.Duration) {
	e.mu.Lock()
	e.deps = append(e.deps, manager+" "+repo+"/"+path)
	e.mu.Unlock()
}

func (e *endRows) OnToolInstalled(_ context.Context, r checks.VerifyRun, machine string, tool checks.VerifyToolchain, _ time.Duration) {
	e.mu.Lock()
	e.tools = append(e.tools, toolRow{r, machine, tool})
	e.mu.Unlock()
}

func (e *endRows) EndRow(_ context.Context, r checks.VerifyRun, s session.DaemonSession) (event.Draft, bool) {
	e.mu.Lock()
	e.runs, e.sess = append(e.runs, r), append(e.sess, s)
	e.mu.Unlock()
	return event.Draft{}, false
}

type fakeSessions []session.DaemonSession

func (f fakeSessions) All() []session.DaemonSession { return f }

type rig struct {
	b      *Broker
	git    *fakeGit
	runner *fakeRunner
	clock  *clock
	ledger *Ledger
	logs   *Logs
	rows   *endRows
	frames []any
	mu     sync.Mutex
	dir    string
}

func newRig(t *testing.T, mod func(*Options)) *rig {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{git: &fakeGit{tree: "tree1"}, runner: newFakeRunner(), clock: &clock{t: t0}, rows: &endRows{}, dir: dir}
	r.ledger = NewLedger(testDB(t, dir), r.clock.Now)
	r.logs = NewLogs(filepath.Join(t.TempDir(), "logs"), MaxLog)
	o := Options{Machine: "mbp", Slots: 2, Background: true, Timeout: time.Hour, EnvNames: func() []string { return []string{"MODE"} }}
	if mod != nil {
		mod(&o)
	}
	k := NewKeyer(r.git, nil, t.TempDir())
	r.ledger.OnChange = func(run checks.VerifyRun) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.frames = append(r.frames, run.Summary())
	}
	r.b = NewBroker(o, k, r.ledger, r.logs, NewQueue(o.Slots), r.runner, r.rows, fakeSessions{{ID: "s1", Key: "work:X-1", State: session.PhaseWorking, Cwd: filepath.Join(dir, "sub")}},
		r.clock.Now, slog.New(slog.DiscardHandler), nil, nil, nil)
	// Registered last, so it runs first: no run writes a file after the folders go.
	t.Cleanup(r.b.Close)
	return r
}

func (r *rig) req(argv ...string) checks.VerifyRequest {
	return checks.VerifyRequest{Argv: argv, Dir: r.dir, Env: map[string]string{"PATH": "/usr/bin"}}
}

func (r *rig) request(t *testing.T, req checks.VerifyRequest) checks.VerifyRunAnswer {
	t.Helper()
	a, err := r.b.Request(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// finish waits for the end of a run.
func (r *rig) finish(t *testing.T, id string) checks.VerifyRun {
	t.Helper()
	run, err := waitEnd(context.Background(), r.b, id, time.Minute)
	if err != nil || !run.State.Done() {
		t.Fatalf("run %+v %v", run, err)
	}
	return run
}

// homeRun waits until the ledger of n has the run in a state.
func homeRun(t *testing.T, n *node, id string, state checks.VerifyRunState) checks.VerifyRun {
	t.Helper()
	var r checks.VerifyRun
	for range 500 {
		if r, _ = n.ledger.Get(context.Background(), id); r.State == state {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return r
}

func waitRun(t *testing.T, n *node, id string) checks.VerifyRun {
	t.Helper()
	r, err := waitEnd(context.Background(), n.b, id, 30*time.Second)
	if err != nil || !r.State.Done() {
		t.Fatalf("%v %+v", err, r)
	}
	return r
}

// waitEnd waits for the end of a run that is live here: an end or a hand back, with its rows. Wait gives a run also
// when it starts or stalls. For another run it is one Wait.
func waitEnd(ctx context.Context, b *Broker, id string, max time.Duration) (checks.VerifyRun, error) {
	b.mu.Lock()
	l := b.live[id]
	b.mu.Unlock()
	if l == nil {
		return b.Wait(ctx, id, max)
	}
	select {
	case <-l.done:
	case <-time.After(max):
	case <-ctx.Done():
	}
	return b.Get(ctx, id)
}

func TestCachedPass(t *testing.T) {
	r := newRig(t, nil)
	a := r.request(t, r.req("go", "test", "./..."))
	if a.Answer != checks.VerifyRan || a.Waiter == "" || a.Run.Tool != "go test" || !a.Run.Full || a.Run.Machine != "mbp" {
		t.Fatalf("first %+v", a)
	}
	done := r.finish(t, a.Run.ID)
	if done.State != checks.VerifyPassed || done.Exit == nil || *done.Exit != 0 || done.EndedAt == nil || done.Command != "go test ./..." {
		t.Fatalf("done %+v", done)
	}
	b := r.request(t, r.req("go", "test", "./..."))
	if b.Answer != checks.VerifyCached || b.Run.ID != a.Run.ID || b.Waiter != "" || b.Run.Answers == nil || b.Run.Answers.Cached != 1 {
		t.Fatalf("second %+v", b)
	}
	if r.runner.calls() != 1 {
		t.Fatalf("runner calls %d", r.runner.calls())
	}
	// An edit changes the key: a new run.
	r.git.setTree("tree2")
	if c := r.request(t, r.req("go", "test", "./...")); c.Answer != checks.VerifyRan {
		t.Fatalf("after an edit %+v", c)
	}
}

func TestSharedRun(t *testing.T) {
	r := newRig(t, nil)
	r.runner.block = make(chan struct{})
	a := r.request(t, r.req("go", "test"))
	<-r.runner.started
	b := r.request(t, r.req("go", "test"))
	if b.Answer != checks.VerifyShared || b.Run.ID != a.Run.ID || b.Waiter == a.Waiter || b.Waiter == "" || b.Run.Waiters != 2 {
		t.Fatalf("shared %+v", b)
	}
	close(r.runner.block)
	run := r.finish(t, a.Run.ID)
	if r.runner.calls() != 1 || run.State != checks.VerifyPassed || run.Answers == nil || run.Answers.Ran != 1 || run.Answers.Shared != 1 {
		t.Fatalf("calls %d run %+v", r.runner.calls(), run)
	}
}

func TestFreshRunsAgain(t *testing.T) {
	r := newRig(t, nil)
	r.finish(t, r.request(t, r.req("go", "test")).Run.ID)
	req := r.req("go", "test")
	req.Fresh = true
	a := r.request(t, req)
	if a.Answer != checks.VerifyRan {
		t.Fatalf("fresh %+v", a)
	}
	r.finish(t, a.Run.ID)
	if r.runner.calls() != 2 {
		t.Fatalf("calls %d", r.runner.calls())
	}
}

func TestFailedIsNotCached(t *testing.T) {
	r := newRig(t, nil)
	r.runner.result = proc.Result{Exit: 1}
	r.runner.output = "--- FAIL: TestA (0.00s)\nFAIL\n"
	a := r.request(t, r.req("go", "test"))
	run := r.finish(t, a.Run.ID)
	if run.State != checks.VerifyFailed || run.Exit == nil || *run.Exit != 1 || len(run.FailedTests) != 1 || run.FailedTests[0] != "TestA" {
		t.Fatalf("run %+v", run)
	}
	b := r.request(t, r.req("go", "test"))
	if b.Answer != checks.VerifyRan || b.Run.ID == a.Run.ID {
		t.Fatalf("second %+v", b)
	}
	r.finish(t, b.Run.ID)
	// The failed record stays in the ledger.
	if got, err := r.ledger.Get(context.Background(), a.Run.ID); err != nil || len(got.FailedTests) != 1 {
		t.Fatalf("ledger %+v %v", got, err)
	}
}

func TestHiddenExitIsNotTrusted(t *testing.T) {
	r := newRig(t, nil)
	req := r.req("sh", "-c", "go test ./... | grep -v ok; echo EXIT=$?")
	first := r.finish(t, r.request(t, req).Run.ID)
	if first.State != checks.VerifyPassed || first.Full {
		t.Fatalf("clean output %+v", first)
	}
	r.runner.output = "--- FAIL: TestA (0.01s)\nFAIL\tdemo/a\t0.1s\nEXIT=0\n"
	again := r.request(t, req)
	if again.Answer != checks.VerifyRan {
		t.Fatalf("second answer %+v", again)
	}
	got := r.finish(t, again.Run.ID)
	if got.State != checks.VerifyFailed || !slices.Equal(got.FailedTests, []string{"TestA"}) || !strings.Contains(got.Reason, "TestA") {
		t.Fatalf("hidden failure %+v", got)
	}
}

func TestBuildCachedOnlyInTheSameFolder(t *testing.T) {
	for _, c := range []struct {
		target string
		other  checks.VerifyAnswer
	}{
		{".", checks.VerifyRan},
		{"./...", checks.VerifyCached}, // a compile check leaves no product
	} {
		t.Run(c.target, func(t *testing.T) {
			r := newRig(t, nil)
			a := r.request(t, r.req("go", "build", c.target))
			r.finish(t, a.Run.ID)
			if b := r.request(t, r.req("go", "build", c.target)); b.Answer != checks.VerifyCached {
				t.Fatalf("same folder %+v", b)
			}
			other := r.req("go", "build", c.target)
			other.Dir = filepath.Join(r.dir, "other", filepath.Base(r.dir)) // the same repo name, so the same key
			if err := os.MkdirAll(other.Dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if got := r.request(t, other); got.Answer != c.other {
				t.Fatalf("other folder %+v", got)
			}
		})
	}
}

func TestRunGetsItsItem(t *testing.T) {
	r := newRig(t, nil)
	wt := filepath.Join(r.dir, ".wt", "demo-7", "cli")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	req := r.req("go", "test")
	req.Dir, req.Item = wt, "OTHER-1"
	if a := r.request(t, req); a.Run.Item != "DEMO-7" {
		t.Fatalf("folder: item %q", a.Run.Item)
	}
	r.git.branch = "demo-8/fix"
	if a := r.request(t, r.req("go", "vet")); a.Run.Item != "DEMO-8" {
		t.Fatalf("branch: item %q", a.Run.Item)
	}
	r.git.branch = "main"
	req = r.req("go", "build")
	req.Item = "DEMO-9"
	if a := r.request(t, req); a.Run.Item != "DEMO-9" {
		t.Fatalf("session: item %q", a.Run.Item)
	}
}

func TestNotARepoRunsWithNoCache(t *testing.T) {
	r := newRig(t, nil)
	r.git.notRepo = true
	a := r.request(t, r.req("make", "test"))
	if a.Answer != checks.VerifyRan || a.Run.Key != "" || a.Run.Repo != filepath.Base(r.dir) {
		t.Fatalf("first %+v", a)
	}
	r.finish(t, a.Run.ID)
	if b := r.request(t, r.req("make", "test")); b.Answer != checks.VerifyRan || b.Run.ID == a.Run.ID {
		t.Fatalf("second %+v", b)
	}
}

func TestRequestErrors(t *testing.T) {
	r := newRig(t, nil)
	if _, err := r.b.Request(context.Background(), checks.VerifyRequest{Dir: r.dir}); err == nil || err.Error() != "Give the test command after --." {
		t.Fatalf("err %v", err)
	}
	if _, err := r.b.Request(context.Background(), checks.VerifyRequest{Argv: []string{"x"}, Dir: filepath.Join(r.dir, "none")}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err %v", err)
	}
	if r.runner.calls() != 0 {
		t.Fatal("the runner ran")
	}
}

func TestLastWaiterLeavesThenGrace(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Grace = 5 * time.Minute })
	r.runner.block = make(chan struct{})
	a := r.request(t, r.req("go", "test"))
	<-r.runner.started
	r.b.Leave(a.Run.ID, a.Waiter)
	r.clock.Advance(time.Minute)
	r.b.sweep()
	r.b.mu.Lock()
	cancelled := r.b.live[a.Run.ID].reason != ""
	r.b.mu.Unlock()
	if cancelled {
		t.Fatal("the run stopped inside the grace time")
	}
	// A request in the grace time joins the run.
	b := r.request(t, r.req("go", "test"))
	if b.Answer != checks.VerifyShared || b.Run.ID != a.Run.ID {
		t.Fatalf("join %+v", b)
	}
	r.clock.Advance(10 * time.Minute)
	r.b.sweep()
	r.b.mu.Lock()
	cancelled = r.b.live[a.Run.ID].reason != ""
	r.b.mu.Unlock()
	if cancelled {
		t.Fatal("the run stopped with a waiter")
	}
	// No waiter, and the grace time is over.
	r.b.Leave(a.Run.ID, b.Waiter)
	r.clock.Advance(6 * time.Minute)
	r.b.sweep()
	run := r.finish(t, a.Run.ID)
	if run.State != checks.VerifyCancelled || run.Reason == "" {
		t.Fatalf("run %+v", run)
	}
	if c := r.request(t, r.req("go", "test")); c.Answer != checks.VerifyRan {
		t.Fatalf("a cancelled run must not answer: %+v", c)
	}
}

func TestCancel(t *testing.T) {
	r := newRig(t, nil)
	r.runner.block = make(chan struct{})
	a := r.request(t, r.req("go", "test"))
	<-r.runner.started
	if err := r.b.Cancel(a.Run.ID); err != nil {
		t.Fatal(err)
	}
	if run := r.finish(t, a.Run.ID); run.State != checks.VerifyCancelled || run.Reason != "A user cancelled the run." {
		t.Fatalf("run %+v", run)
	}
	if err := r.b.Cancel(a.Run.ID); err != nil {
		t.Fatalf("a run that is over: %v", err)
	}
	if err := r.b.Cancel("none"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err %v", err)
	}
}

func TestQueuedRunWaitsForASlot(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Slots = 1 })
	r.runner.block = make(chan struct{})
	a := r.request(t, r.req("go", "test"))
	<-r.runner.started
	r.git.setTree("tree2")
	b := r.request(t, r.req("go", "test"))
	if b.Answer != checks.VerifyRan || b.Run.State != checks.VerifyQueued {
		t.Fatalf("second %+v", b)
	}
	if l := r.b.Load(); l.Slots != 1 || l.Running != 1 || l.Machine != "mbp" {
		t.Fatalf("load %+v", l)
	}
	waitFor(t, func() bool { return r.b.Load().Queued == 1 })
	close(r.runner.block)
	r.finish(t, a.Run.ID)
	r.finish(t, b.Run.ID)
	if r.runner.calls() != 2 {
		t.Fatalf("calls %d", r.runner.calls())
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 100000; i++ {
		if ok() {
			return
		}
		time.Sleep(100 * time.Microsecond)
	}
	t.Fatal("the condition did not come true")
}

func TestTimeout(t *testing.T) {
	r := newRig(t, nil)
	r.runner.result = proc.Result{Exit: 143, TimedOut: true}
	run := r.finish(t, r.request(t, r.req("go", "test")).Run.ID)
	if run.State != checks.VerifyTimedOut || !strings.Contains(run.Reason, "60 min") {
		t.Fatalf("run %+v", run)
	}
	if b := r.request(t, r.req("go", "test")); b.Answer != checks.VerifyRan {
		t.Fatalf("a timeout must not answer: %+v", b)
	}
}

func TestStartErrorIsAnError(t *testing.T) {
	r := newRig(t, nil)
	r.runner.result = proc.Result{Exit: 127, Err: errors.New("not found")}
	run := r.finish(t, r.request(t, r.req("nope")).Run.ID)
	if run.State != checks.VerifyError || run.Exit != nil || !strings.Contains(run.Reason, "not found") {
		t.Fatalf("run %+v", run)
	}
}

func TestRestartMarksError(t *testing.T) {
	r := newRig(t, nil)
	old := checks.VerifyRun{ID: "vr_old", Key: "k", Repo: "o/r", State: checks.VerifyRunning, QueuedAt: t0.Add(-time.Hour)}
	if err := r.ledger.Add(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.b.Run(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := r.ledger.Get(context.Background(), "vr_old")
	if err != nil || got.State != checks.VerifyError || got.Reason != "The daemon stopped." {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestRunStopsLiveRuns(t *testing.T) {
	r := newRig(t, nil)
	r.runner.block = make(chan struct{})
	a := r.request(t, r.req("go", "test"))
	<-r.runner.started
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = r.b.Run(ctx); close(done) }()
	cancel()
	<-done
	got, _ := r.ledger.Get(context.Background(), a.Run.ID)
	if got.State != checks.VerifyCancelled || got.Reason != "The daemon stopped." {
		t.Fatalf("got %+v", got)
	}
}

func TestEndWritesTheRow(t *testing.T) {
	r := newRig(t, nil)
	req := r.req("go", "test")
	req.Session = "other"
	a := r.request(t, req)
	r.finish(t, a.Run.ID)
	waitFor(t, func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.frames) == 3 }) // queued, running, passed
	r.rows.mu.Lock()
	defer r.rows.mu.Unlock()
	if len(r.rows.runs) != 1 || r.rows.runs[0].ID != a.Run.ID || r.rows.runs[0].Command == "" {
		t.Fatalf("rows %+v", r.rows.runs)
	}
	f, ok := r.frames[2].(checks.VerifyRun)
	if !ok || f.ID != a.Run.ID || f.Command != "" || f.State != checks.VerifyPassed {
		t.Fatalf("frame %+v", r.frames[2])
	}
	// The working session of the repo folder wins over the named one.
	if r.rows.sess[0].ID != "s1" {
		t.Fatalf("session %+v", r.rows.sess[0])
	}
}

func TestEndFindsTheSession(t *testing.T) {
	r := newRig(t, nil)
	req := r.req("go", "test")
	req.Dir = filepath.Join(r.dir, "sub")
	if err := os.Mkdir(req.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.git.tree = "tree-s"
	r.finish(t, r.request(t, req).Run.ID)
	// The fake git gives each folder as its own root, so the session cwd is the root itself.
	r.rows.mu.Lock()
	defer r.rows.mu.Unlock()
	if len(r.rows.sess) != 1 || r.rows.sess[0].ID != "s1" {
		t.Fatalf("session %+v", r.rows.sess)
	}
	// A named session is the fallback.
	r2 := newRig(t, nil)
	req2 := r2.req("go", "test")
	req2.Session = "work:X-1"
	r2.finish(t, r2.request(t, req2).Run.ID)
	if s := r2.rows.sess[0]; s.ID != "s1" {
		t.Fatalf("named session %+v", s)
	}
}

func TestEnvNotStored(t *testing.T) {
	r := newRig(t, nil)
	r.runner.output = "no secret here\n"
	req := r.req("go", "test")
	req.Env = map[string]string{"PATH": "/usr/bin", "MODE": "s3cr3t-mode", "TOKEN": "s3cr3t-token"}
	a := r.request(t, req)
	r.finish(t, a.Run.ID)
	spec := r.runner.specs[0]
	got := strings.Join(spec.Env, "\n")
	if !strings.Contains(got, "TOKEN=s3cr3t-token") || !strings.Contains(got, "OVERSIRE_VERIFY_RUN="+a.Run.ID) {
		t.Fatalf("the command env %v", spec.Env)
	}
	if !spec.Background || spec.Timeout != time.Hour || spec.Dir != r.dir {
		t.Fatalf("spec %+v", spec)
	}
	rows, err := r.ledger.db.Read(t.Context()).QueryContext(t.Context(), `SELECT body FROM verify_runs UNION ALL SELECT answer FROM verify_answers`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var body string
		_ = rows.Scan(&body)
		if strings.Contains(body, "s3cr3t") {
			t.Fatalf("env value in the ledger: %s", body)
		}
	}
	lg, _ := r.logs.Read(a.Run.ID, 0, 1000)
	if strings.Contains(lg.Data, "s3cr3t") {
		t.Fatalf("env value in the log: %q", lg.Data)
	}
	b, _ := json.Marshal(a)
	if strings.Contains(string(b), "s3cr3t") {
		t.Fatal("env value in the answer")
	}
	// A listed var changes the key; an unlisted one does not.
	req.Env["MODE"] = "other"
	if c := r.request(t, req); c.Answer != checks.VerifyRan {
		t.Fatalf("a new MODE value must run again: %+v", c)
	}
}

func TestRunEnvSetsNoRestart(t *testing.T) {
	r := newRig(t, nil)
	req := r.req("go", "test")
	req.Env = map[string]string{"NO_RESTART": "0", "TOKEN": "x"}
	a := r.request(t, req)
	r.finish(t, a.Run.ID)
	env := r.runner.specs[0].Env
	// A request that sets NO_RESTART gives one entry, and its value is 1.
	if n := envCount(env, "NO_RESTART"); n != 1 || proc.EnvValue(env, "NO_RESTART") != "1" {
		t.Fatalf("NO_RESTART entries %d in the env of the run %v", n, env)
	}
	if n := envCount(env, "OVERSIRE_VERIFY_RUN"); n != 1 || proc.EnvValue(env, "OVERSIRE_VERIFY_RUN") != a.Run.ID {
		t.Fatalf("OVERSIRE_VERIFY_RUN entries %d in the env of the run %v", n, env)
	}
	if proc.EnvValue(env, "TOKEN") != "x" {
		t.Fatalf("the env of the request is not in the run %v", env)
	}
}

func TestRunEnvWithNoRequestEnv(t *testing.T) {
	// A daemon that a Verify run starts has the two names in its env.
	t.Setenv("NO_RESTART", "0")
	t.Setenv("OVERSIRE_VERIFY_RUN", "vr_old")
	want := slices.DeleteFunc(slices.Clone(os.Environ()), func(e string) bool {
		return strings.HasPrefix(e, "NO_RESTART=") || strings.HasPrefix(e, "OVERSIRE_VERIFY_RUN=")
	})
	want = append(want, "OVERSIRE_VERIFY_RUN=vr_env", "NO_RESTART=1")
	if got := envList(nil, "vr_env"); !slices.Equal(got, want) {
		t.Fatalf("the env of the run is not the env of the daemon plus the two entries: %v", got)
	}
}

func TestReadLogFollowsTheRun(t *testing.T) {
	r := newRig(t, nil)
	r.runner.output = "line one\n"
	r.runner.block = make(chan struct{})
	a := r.request(t, r.req("go", "test"))
	<-r.runner.started
	// Nothing yet, no wait.
	lg, err := r.b.ReadLog(context.Background(), a.Run.ID, 0, 0, 0)
	if err != nil || lg.Data != "" || lg.Done {
		t.Fatalf("log %+v %v", lg, err)
	}
	got := make(chan checks.VerifyLog, 1)
	go func() {
		l, _ := r.b.ReadLog(context.Background(), a.Run.ID, 0, 0, time.Minute)
		got <- l
	}()
	close(r.runner.block)
	l := <-got
	if l.Data != "line one\n" || l.Done {
		t.Fatalf("log %+v", l)
	}
	r.finish(t, a.Run.ID)
	end, err := r.b.ReadLog(context.Background(), a.Run.ID, l.Next, 0, time.Minute)
	if err != nil || end.Data != "" || !end.Done {
		t.Fatalf("end %+v %v", end, err)
	}
	if _, err := r.b.ReadLog(context.Background(), "none", 0, 0, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err %v", err)
	}
}

// homeStub is a home that counts the writes of a member. It claims each key.
type homeStub struct {
	*httptest.Server
	mu   sync.Mutex
	puts []checks.VerifyRun
	post int

	placement *checks.VerifyPlacement // the placement in a claimed answer; nil is an old home
	loads     atomic.Int32            // the load calls that the stub got
	full      atomic.Bool             // the load has no free slot
	hang      atomic.Bool             // the stub gives no answer to a follow call
	claims    atomic.Int32
	cancels   atomic.Int32
}

func newHomeStub(t *testing.T, remote http.HandlerFunc) *homeStub {
	t.Helper()
	h := &homeStub{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/verify/ledger/claim", func(w http.ResponseWriter, r *http.Request) {
		id := fmt.Sprintf("vr_stub%d", h.claims.Add(1))
		_ = json.NewEncoder(w).Encode(checks.VerifyClaimAnswer{State: checks.VerifyClaimClaimed, Run: &checks.VerifyRun{ID: id}, Placement: h.placement})
	})
	mux.HandleFunc("PUT /v1/verify/ledger/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		var run checks.VerifyRun
		_ = json.NewDecoder(r.Body).Decode(&run)
		h.mu.Lock()
		h.puts = append(h.puts, run)
		h.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/verify/load", func(w http.ResponseWriter, r *http.Request) {
		h.loads.Add(1)
		l := checks.VerifyLoad{Machine: "mbt", Slots: 2, TakeRemote: true}
		if h.full.Load() {
			l.Running = l.Slots
		}
		_ = json.NewEncoder(w).Encode(l)
	})
	if remote != nil {
		mux.HandleFunc("POST /v1/verify/remote", func(w http.ResponseWriter, r *http.Request) {
			h.mu.Lock()
			h.post++
			h.mu.Unlock()
			remote(w, r)
		})
		mux.HandleFunc("GET /v1/verify/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
			if h.hang.Load() {
				<-r.Context().Done()
				return
			}
			_ = json.NewEncoder(w).Encode(checks.VerifyRun{ID: r.PathValue("id"), State: checks.VerifyPassed, Machine: "mbt"})
		})
		mux.HandleFunc("POST /v1/verify/remote/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
			h.cancels.Add(1)
		})
	}
	h.Server = httptest.NewServer(mux)
	t.Cleanup(h.Close)
	return h
}

func (h *homeStub) postCount() int { h.mu.Lock(); defer h.mu.Unlock(); return h.post }

func (h *homeStub) putCount() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.puts) }

// gitOK passes a fake git, and says yes to the commands of a push and of the file list.
type gitOK struct{ *fakeGit }

func (g gitOK) Run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	switch args[0] {
	case "push", "diff", "ls-files":
		return "", nil
	}
	return g.fakeGit.Run(ctx, dir, env, args...)
}

func TestHomeCachedAnswersOnAMember(t *testing.T) {
	hs, ms := newLateServer(t), newLateServer(t)
	hg := &fakeGroup{self: "A", home: "A"}
	mg := &fakeGroup{self: "B", home: "A", homeBase: hs.URL, homeToken: "tok-B"}
	runner := newFakeRunner()
	gf := &fakeGit{tree: "tree1"}
	home := newNode(t, "A", hs, hg, runner, gf, nil)
	member := newNode(t, "B", ms, mg, runner, gf, nil)
	dir := t.TempDir()
	a := home.request(t, dir, false, "go", "test", "./...")
	if _, err := waitEnd(context.Background(), home.b, a.Run.ID, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	b := member.request(t, dir, false, "go", "test", "./...")
	if b.Answer != checks.VerifyCached || b.Run.ID != a.Run.ID || b.Run.Machine != "A" || runner.calls() != 1 {
		t.Fatalf("%+v calls=%d", b, runner.calls())
	}
	// The member has no copy of the run: it reads it from home.
	if got, err := member.b.Get(context.Background(), a.Run.ID); err != nil || got.State != checks.VerifyPassed {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestHomeOfflineRunsLocally(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	base := dead.URL
	dead.Close()
	empty := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(empty.Close)
	for _, c := range []struct {
		name, home string
		pending    int // the records that wait for home
	}{{"no connection", base, 1}, {"claim answer with no body", empty.URL, 0}} {
		t.Run(c.name, func(t *testing.T) {
			ms := newLateServer(t)
			g := &fakeGroup{self: "B", home: "A", homeBase: c.home, homeToken: "tok-B"}
			runner := newFakeRunner()
			n := newNode(t, "B", ms, g, runner, &fakeGit{tree: "tree1"}, nil)
			a := n.request(t, t.TempDir(), false, "go", "test", "./...")
			r, err := waitEnd(context.Background(), n.b, a.Run.ID, 10*time.Second)
			if err != nil || r.State != checks.VerifyPassed || r.Machine != "B" {
				t.Fatalf("%v %+v", err, r)
			}
			pending, _ := n.ledger.Pending(context.Background(), 10)
			if len(pending) != c.pending || c.pending == 1 && pending[0].ID != a.Run.ID {
				t.Fatalf("%+v", pending)
			}
		})
	}
}

func TestHeartbeatEach30s(t *testing.T) {
	stub := newHomeStub(t, nil)
	ms := newLateServer(t)
	g := &fakeGroup{self: "B", home: "A", homeBase: stub.URL, homeToken: "tok-B"}
	runner := newFakeRunner()
	runner.block = make(chan struct{})
	n := newNode(t, "B", ms, g, runner, &fakeGit{tree: "tree1"}, nil)
	waits, ticks := make(chan time.Duration), make(chan time.Time)
	n.b.after = func(d time.Duration) <-chan time.Time { waits <- d; return ticks }
	a := n.request(t, t.TempDir(), false, "go", "test", "./...")
	<-runner.started
	if d := <-waits; d != beatEvery {
		t.Fatalf("%v", d)
	}
	n0 := stub.putCount()
	for i := 1; i <= 2; i++ {
		ticks <- time.Time{}
		<-waits
		if got := stub.putCount(); got != n0+i {
			t.Fatalf("after %d s: %d writes, want %d", 30*i, got, n0+i)
		}
	}
	close(runner.block)
	if _, err := waitEnd(context.Background(), n.b, a.Run.ID, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteFallsBackOnce(t *testing.T) {
	stub := newHomeStub(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"The toolchain differs."}`))
	})
	ms := newLateServer(t)
	g := &fakeGroup{self: "B", home: "A", homeBase: stub.URL, homeToken: "tok-B"}
	g.addMember("mbt", stub.URL)
	runner := newFakeRunner()
	fixed, _ := fixedClock(t0)
	n := newNode(t, "B", ms, g, runner, gitOK{&fakeGit{tree: "tree1"}}, fixed)
	a := n.request(t, t.TempDir(), true, "go", "test", "./...")
	r, err := waitEnd(context.Background(), n.b, a.Run.ID, 10*time.Second)
	if err != nil || r.State != checks.VerifyPassed || r.Machine != "B" || !strings.Contains(r.Reason, "The toolchain differs.") {
		t.Fatalf("%v %+v", err, r)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if stub.post != 1 || runner.calls() != 1 {
		t.Fatalf("%d remote posts, %d local runs", stub.post, runner.calls())
	}
}

func TestHeavyRunRecordsWhyItStaysHere(t *testing.T) {
	stub := newHomeStub(t, nil)
	ms := newLateServer(t)
	g := &fakeGroup{self: "B", home: "A", homeBase: stub.URL, homeToken: "tok-B"}
	g.addMember("mbt", stub.URL)
	runner := newFakeRunner()
	fixed, _ := fixedClock(t0)
	n := newNode(t, "B", ms, g, runner, gitOK{&fakeGit{tree: "tree1"}}, fixed)
	n.b.keyer.tools = (&fakeTools{}).toolchains()
	dir := t.TempDir()
	write(t, dir, "go.mod", "module x\n")
	a := n.request(t, dir, true, "go", "test", "./...")
	r, err := waitEnd(context.Background(), n.b, a.Run.ID, 10*time.Second)
	if err != nil || r.State != checks.VerifyPassed || r.Machine != "B" {
		t.Fatalf("%v %+v", err, r)
	}
	if !strings.HasPrefix(r.Reason, "Ran here. No machine can take it. mbt: the toolchain differs: ") {
		t.Fatalf("reason: %q", r.Reason)
	}
}

// moveRig is a node B with one slot that the test holds, and a member mbt (the stub) that each run can go to.
type moveRig struct {
	*node
	stub   *homeStub
	runner *fakeRunner
	git    *fakeGit
	dir    string
	free   func() // gives the slot of B back
}

func newMoveRig(t *testing.T, post http.HandlerFunc) *moveRig {
	t.Helper()
	stub := newHomeStub(t, post)
	stub.placement = &checks.VerifyPlacement{Place: checks.VerifyPlaceAll}
	g := &fakeGroup{self: "B", home: "A", homeBase: stub.URL, homeToken: "tok-B"}
	g.addMember("mbt", stub.URL)
	r := &moveRig{stub: stub, runner: newFakeRunner(), git: &fakeGit{tree: "headtree"}, dir: t.TempDir()}
	fixed, _ := fixedClock(t0)
	r.node = newNode(t, "B", newLateServer(t), g, r.runner, gitOK{r.git}, fixed)
	r.b.queue.SetSlots(1)
	r.free = r.b.queue.Join(false).Release
	return r
}

// waiting starts a run and waits until it is in the queue of B and can move.
func (r *moveRig) waiting(t *testing.T) string {
	t.Helper()
	_, _, before := r.b.queue.Load()
	id := r.request(t, r.dir, false, "go", "test", "./...").Run.ID
	r.queued(t, before+1)
	waitFor(t, func() bool { return r.movable(id) })
	return id
}

func (r *moveRig) movable(id string) bool {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	l := r.b.live[id]
	return l != nil && l.movable
}

func (r *moveRig) queued(t *testing.T, n int) {
	t.Helper()
	waitFor(t, func() bool { return r.b.Load().Queued == n })
}

func (r *moveRig) ended(t *testing.T, id string) checks.VerifyRun {
	t.Helper()
	run, err := waitEnd(context.Background(), r.b, id, 10*time.Second)
	if err != nil || !run.State.Done() {
		t.Fatalf("%v %+v", err, run)
	}
	return run
}

func accept(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte(`{}`))
}

func refuse(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"error":%q}`, text)
	}
}

func TestWaitingRunMovesToAFreeMember(t *testing.T) {
	for _, action := range []string{"test", "build"} {
		t.Run(action, func(t *testing.T) {
			r := newMoveRig(t, accept)
			r.stub.full.Store(true)
			id := r.request(t, r.dir, false, "go", action, "./...").Run.ID
			waitFor(t, func() bool { return r.movable(id) })
			r.stub.full.Store(false)
			r.b.offer(context.Background())
			if run := r.ended(t, id); run.State != checks.VerifyPassed || run.Machine != "mbt" {
				t.Fatalf("%+v", run)
			}
			if r.stub.postCount() != 1 || r.runner.calls() != 0 {
				t.Fatalf("%d posts, %d local runs", r.stub.postCount(), r.runner.calls())
			}
		})
	}
}

func TestWaitingRunKeepsItsPlaceAfterARefusal(t *testing.T) {
	for _, c := range []struct {
		why   string
		moves bool
	}{
		{"No free slot.", false},
		{"No free slot.", true},
		{"The disk of mbt is almost full.", true},
	} {
		t.Run(fmt.Sprintf("%s moves later %v", c.why, c.moves), func(t *testing.T) {
			var takes atomic.Bool
			r := newMoveRig(t, func(w http.ResponseWriter, q *http.Request) {
				if takes.Load() {
					accept(w, q)
					return
				}
				refuse(c.why)(w, q)
			})
			first := r.waiting(t)
			newer := r.request(t, r.dir, false, "go", "build", ".").Run.ID
			r.queued(t, 2)
			if c.moves {
				takes.Store(true)
				r.b.offer(context.Background())
				if run := r.ended(t, first); run.Machine != "mbt" || r.stub.postCount() != 2 {
					t.Fatalf("%+v, %d posts", run, r.stub.postCount())
				}
				r.free()
				r.ended(t, newer)
				return
			}
			r.runner.block = make(chan struct{})
			r.free()
			<-r.runner.started
			r.runner.mu.Lock()
			argv := r.runner.specs[0].Argv
			r.runner.mu.Unlock()
			if argv[1] != "test" {
				t.Fatalf("first: %v", argv)
			}
			close(r.runner.block)
			r.ended(t, first)
			r.ended(t, newer)
		})
	}
}

func TestWaitingRunStaysHere(t *testing.T) {
	for _, c := range []struct {
		name  string
		post  http.HandlerFunc
		full  bool // the member is full at the request
		argv  []string
		then  func(t *testing.T, r *moveRig)
		posts int
	}{
		{"a build", accept, false, []string{"go", "build", "."}, func(*testing.T, *moveRig) {}, 0},
		{"a changed tree", accept, true, []string{"go", "test", "./..."}, func(t *testing.T, r *moveRig) {
			reads := func() int { r.git.mu.Lock(); defer r.git.mu.Unlock(); return r.git.treeRuns }
			before := reads()
			r.git.setTree("tree2")
			r.stub.full.Store(false)
			r.b.offer(context.Background())
			waitFor(t, func() bool { return reads() > before })
			r.queued(t, 1)
		}, 0},
		{"a refusal for another cause", refuse("The env differs."), false, []string{"go", "test", "./..."}, func(*testing.T, *moveRig) {}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newMoveRig(t, c.post)
			r.stub.full.Store(c.full)
			id := r.request(t, r.dir, false, c.argv...).Run.ID
			r.queued(t, 1)
			waitFor(t, func() bool { return r.stub.postCount() == c.posts })
			c.then(t, r)
			r.b.offer(context.Background())
			r.free()
			if run := r.ended(t, id); run.State != checks.VerifyPassed || run.Machine != "B" {
				t.Fatalf("%+v", run)
			}
			if r.stub.postCount() != c.posts || r.runner.calls() != 1 {
				t.Fatalf("%d posts, %d local runs", r.stub.postCount(), r.runner.calls())
			}
		})
	}
}

func TestOfferAsksEachMemberOnce(t *testing.T) {
	r := newMoveRig(t, accept)
	r.stub.full.Store(true)
	ids := []string{r.waiting(t), r.waiting(t), r.waiting(t)}
	r.stub.full.Store(false)
	before := r.stub.loads.Load()
	r.b.offer(context.Background())
	if n := r.stub.loads.Load() - before; n != 1 {
		t.Fatalf("%d load calls", n)
	}
	// The member has two slots: the two oldest runs go.
	for _, id := range ids[:2] {
		if run := r.ended(t, id); run.Machine != "mbt" {
			t.Fatalf("%+v", run)
		}
	}
	r.free()
	if run := r.ended(t, ids[2]); run.Machine != "B" || r.stub.postCount() != 2 {
		t.Fatalf("%+v, %d posts", run, r.stub.postCount())
	}
}

func TestCancelDuringAMove(t *testing.T) {
	r := newMoveRig(t, accept)
	r.stub.full.Store(true)
	r.stub.hang.Store(true)
	id := r.waiting(t)
	r.stub.full.Store(false)
	r.b.offer(context.Background())
	waitFor(t, func() bool { return r.stub.postCount() == 1 })
	if err := r.b.Cancel(id); err != nil {
		t.Fatal(err)
	}
	if run := r.ended(t, id); run.State != checks.VerifyCancelled {
		t.Fatalf("%+v", run)
	}
	r.free()
	waitFor(t, func() bool { return r.stub.cancels.Load() > 0 })
	if _, running, _ := r.b.queue.Load(); running != 0 || r.runner.calls() != 0 {
		t.Fatalf("running %d, %d local runs", running, r.runner.calls())
	}
}

func TestFallbackWritesTheRecord(t *testing.T) {
	r := newMoveRig(t, refuse("No free slot."))
	id := r.waiting(t)
	const reason = "Ran here. mbt said: No free slot."
	got, err := r.b.Get(context.Background(), id)
	if err != nil || got.State != checks.VerifyQueued || got.Machine != "B" || got.Reason != reason {
		t.Fatalf("%v %+v", err, got)
	}
	waitFor(t, func() bool {
		r.stub.mu.Lock()
		defer r.stub.mu.Unlock()
		return slices.ContainsFunc(r.stub.puts, func(p checks.VerifyRun) bool { return p.ID == id && p.Machine == "B" && p.Reason == reason })
	})
}

func TestLostPostCancelsTheTarget(t *testing.T) {
	r := newMoveRig(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	r.free()
	// The slot of B is free, so the order puts mbt first.
	r.stub.placement.Order = []string{"mbt", "B"}
	id := r.request(t, r.dir, false, "go", "test", "./...").Run.ID
	if run := r.ended(t, id); run.State != checks.VerifyPassed || run.Machine != "B" {
		t.Fatalf("%+v", run)
	}
	if r.stub.cancels.Load() != 1 || r.runner.calls() != 1 {
		t.Fatalf("%d cancels, %d local runs", r.stub.cancels.Load(), r.runner.calls())
	}
}

// stayRig is a node B with a member mbt (the stub) and the given placement on the home stub.
func stayRig(t *testing.T, pl *checks.VerifyPlacement) (*node, *homeStub, string) {
	t.Helper()
	stub := newHomeStub(t, nil)
	stub.placement = pl
	g := &fakeGroup{self: "B", home: "A", homeBase: stub.URL, homeToken: "tok-B"}
	g.addMember("mbt", stub.URL)
	fixed, _ := fixedClock(t0)
	n := newNode(t, "B", newLateServer(t), g, newFakeRunner(), gitOK{&fakeGit{tree: "tree1"}}, fixed)
	n.b.keyer.tools = (&fakeTools{}).toolchains()
	dir := t.TempDir()
	write(t, dir, "go.mod", "module x\n")
	return n, stub, dir
}

func (n *node) stays(t *testing.T, dir string, full bool) checks.VerifyRun {
	t.Helper()
	a := n.request(t, dir, full, "go", "test", "./...")
	r, err := waitEnd(context.Background(), n.b, a.Run.ID, 10*time.Second)
	if err != nil || r.State != checks.VerifyPassed || r.Machine != "B" {
		t.Fatalf("%v %+v", err, r)
	}
	return r
}

func TestPlaceNoneKeepsAHeavyRun(t *testing.T) {
	n, stub, dir := stayRig(t, &checks.VerifyPlacement{Order: []string{"mbt", "B"}, Place: checks.VerifyPlaceNone})
	if r := n.stays(t, dir, true); r.Reason != "" || stub.loads.Load() != 0 {
		t.Fatalf("%q, %d load calls", r.Reason, stub.loads.Load())
	}
}

func TestOrderSelfFirstKeepsTheHeavyRun(t *testing.T) {
	n, stub, dir := stayRig(t, &checks.VerifyPlacement{Order: []string{"B", "mbt"}, Place: checks.VerifyPlaceHeavy})
	if r := n.stays(t, dir, true); r.Reason != "" || stub.loads.Load() != 0 {
		t.Fatalf("%q, %d load calls", r.Reason, stub.loads.Load())
	}
}

func TestOrderPickHereRecordsWhyTheMembersBeforeSkipped(t *testing.T) {
	n, _, dir := stayRig(t, &checks.VerifyPlacement{Order: []string{"mbt", "B"}, Place: checks.VerifyPlaceHeavy})
	r := n.stays(t, dir, true)
	if !strings.HasPrefix(r.Reason, "Ran here. mbt: the toolchain differs: ") || strings.Contains(r.Reason, "No machine can take it") {
		t.Fatalf("reason: %q", r.Reason)
	}
}

func TestOldHomeGivesTheHeavyRule(t *testing.T) {
	n, stub, dir := stayRig(t, nil)
	if r := n.stays(t, dir, false); r.Reason != "" || stub.loads.Load() != 0 {
		t.Fatalf("%q, %d load calls", r.Reason, stub.loads.Load())
	}
}

func pinnedRig(t *testing.T, bins map[string][]string) *rig {
	t.Helper()
	r := newRig(t, nil)
	write(t, r.dir, "mise.toml", "[tools]\nnode = \"22.19.0\"\n")
	write(t, r.dir, "go.mod", "module x\n\ngo 1.26.0\n\ntoolchain go1.26.5\n")
	f := &fakeTools{mise: &fakeMise{current: []MiseTool{nodeTool(r.dir)}, bins: bins}}
	r.b.keyer.tools = f.toolchains()
	return r
}

func TestLocalRunUsesPinnedEnv(t *testing.T) {
	r := pinnedRig(t, map[string][]string{"node@22.19.0": {"/mise/node/22.19.0/bin"}})
	a := r.request(t, r.req("npm", "test"))
	run := r.finish(t, a.Run.ID)
	if run.State != checks.VerifyPassed {
		t.Fatalf("%+v", run)
	}
	if !slices.Contains(run.Toolchains, checks.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}) {
		t.Fatalf("toolchains %+v", run.Toolchains)
	}
	r.runner.mu.Lock()
	defer r.runner.mu.Unlock()
	env := r.runner.specs[0].Env
	if p := proc.EnvValue(env, "PATH"); p != "/mise/node/22.19.0/bin"+string(os.PathListSeparator)+"/usr/bin" {
		t.Fatalf("PATH %q", p)
	}
	if proc.EnvValue(env, "GOTOOLCHAIN") != "go1.26.5" {
		t.Fatalf("GOTOOLCHAIN %q", proc.EnvValue(env, "GOTOOLCHAIN"))
	}
}

func TestLocalRunInstallsPin(t *testing.T) {
	r := pinnedRig(t, nil)
	a := r.request(t, r.req("npm", "test"))
	run := r.finish(t, a.Run.ID)
	if run.State != checks.VerifyPassed {
		t.Fatalf("%+v", run)
	}
	mise := r.b.keyer.tools.mise
	m, _ := mise()
	if fm := m.(*fakeMise); fm.count("install node@22.19.0") != 1 {
		t.Fatalf("calls %v", fm.calls)
	}
	r.runner.mu.Lock()
	env := r.runner.specs[0].Env
	r.runner.mu.Unlock()
	if p := proc.EnvValue(env, "PATH"); p != "/mise/node/22.19.0/bin"+string(os.PathListSeparator)+"/usr/bin" {
		t.Fatalf("PATH %q", p)
	}
	r.rows.mu.Lock()
	defer r.rows.mu.Unlock()
	if len(r.rows.tools) != 1 || r.rows.tools[0].machine != "mbp" || r.rows.tools[0].tool.Name != "node" || r.rows.tools[0].run.ID != run.ID {
		t.Fatalf("rows %+v", r.rows.tools)
	}
}

func TestLocalRunEndsWhenTheInstallFails(t *testing.T) {
	r := pinnedRig(t, nil)
	m, _ := r.b.keyer.tools.mise()
	m.(*fakeMise).installErr = errors.New("exit status 1: mise install node\nmise ERROR no network")
	a := r.request(t, r.req("npm", "test"))
	run := r.finish(t, a.Run.ID)
	if run.State != checks.VerifyError || run.Reason != "Cannot install node 22.19.0 with mise: mise ERROR no network" || r.runner.calls() != 0 {
		t.Fatalf("%+v", run)
	}
	r.rows.mu.Lock()
	defer r.rows.mu.Unlock()
	if len(r.rows.tools) != 0 {
		t.Fatalf("rows %+v", r.rows.tools)
	}
}

func TestLocalExit127StaysAFailure(t *testing.T) {
	for _, code := range []int{126, 127, 128} {
		r := newRig(t, nil)
		r.runner.result = proc.Result{Exit: code}
		a := r.request(t, r.req("go", "test", "./..."))
		done := r.finish(t, a.Run.ID)
		if done.State != checks.VerifyFailed || done.Exit == nil || *done.Exit != code || done.EnvFault != "" {
			t.Fatalf("%d: %+v", code, done)
		}
	}
}
