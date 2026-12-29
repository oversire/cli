package ci

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
)

type fakeSessions struct {
	mu sync.Mutex
	m  map[string]session.DaemonSession
}

func (f *fakeSessions) Get(id string) (session.DaemonSession, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.m[id]
	return s, ok
}

func (f *fakeSessions) set(s session.DaemonSession) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[s.ID] = s
}

type fakeSender struct {
	mu    sync.Mutex
	texts []string
	to    []string
	err   error
}

func (f *fakeSender) CanSend(s session.DaemonSession) bool { return s.Runtime != agent.RuntimeCLI }

func (f *fakeSender) Deliver(_ context.Context, s session.DaemonSession, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.texts, f.to = append(f.texts, text), append(f.to, s.ID)
	return nil
}

func (f *fakeSender) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.texts...)
}

type fakeWaiter struct {
	mu    sync.Mutex
	calls []WaitQuery
	reply func(n int, q WaitQuery) (checks.CIRollup, error)
}

func (f *fakeWaiter) Wait(ctx context.Context, q WaitQuery) (checks.CIRollup, error) {
	f.mu.Lock()
	f.calls = append(f.calls, q)
	n := len(f.calls)
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return checks.CIRollup{}, err
	}
	return f.reply(n, q)
}

type fakeAdder struct {
	mu   sync.Mutex
	reqs []checks.CIWatchRequest
	ans  checks.CIWatchAnswer
	err  error
}

func (f *fakeAdder) AddWatch(_ context.Context, req checks.CIWatchRequest) (checks.CIWatchAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return f.ans, f.err
}

func (f *fakeAdder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

type notifyEnv struct {
	n        *Notifier
	sessions *fakeSessions
	sender   *fakeSender
	waiter   *fakeWaiter
	adder    *fakeAdder
	clk      *clock
	db       *store.DB
}

// saved gives the stored jobs.
func (e *notifyEnv) saved() string {
	var raw json.RawMessage
	_, _ = e.db.Docs(notifyKind).Get(context.Background(), notifyID, &raw)
	return string(raw)
}

func failedRollup() checks.CIRollup {
	return checks.CIRollup{Repo: "o/r", Ref: "main", SHA: sha1, State: checks.CIFailure, Done: true, Rev: "r1", Checks: []checks.CICheck{},
		Runs: []checks.CIRunView{{ID: "7", Workflow: "CI", Name: "CI", Status: "completed", Conclusion: "failure",
			Failures: []checks.CIFailureView{{Job: "build", JobID: "99", Step: "Run tests", Messages: []string{"exit code 1"}, LogTail: []string{"FAIL TestX", ""}}}}}}
}

func newNotifyEnv(t *testing.T, reply func(n int, q WaitQuery) (checks.CIRollup, error)) *notifyEnv {
	t.Helper()
	e := &notifyEnv{
		sessions: &fakeSessions{m: map[string]session.DaemonSession{
			"s1":    {ID: "s1", Runtime: agent.RuntimeOversire, State: session.PhaseWorking},
			"t1:l1": {ID: "t1:l1", Runtime: agent.RuntimeOrca, State: session.PhaseWaiting, Terminal: "term1"},
			"c1":    {ID: "c1", Runtime: agent.RuntimeCLI},
		}},
		sender: &fakeSender{}, waiter: &fakeWaiter{reply: reply}, adder: &fakeAdder{}, clk: &clock{t: t0},
		db: testDB(t, t.TempDir()),
	}
	e.n = NewNotifier(e.sessions, e.sender, e.waiter, e.adder, e.db, e.clk.now)
	e.n.Log = slog.New(slog.DiscardHandler)
	e.n.idleStep, e.n.retry, e.n.floor = time.Millisecond, 5*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { e.n.cancel(); e.n.wg.Wait() })
	return e
}

func (e *notifyEnv) req(session string) checks.CIWatchRequest {
	return checks.CIWatchRequest{Repo: "o/r", Ref: "main", TTL: 600, Notify: &checks.CINotifyTarget{Session: session}}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timeout: " + what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestNotifierSendsOnFail(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return failedRollup(), nil })
	ans, err := e.n.Start(context.Background(), e.req("s1"))
	if err != nil || ans.Notify != "queued" || ans.Done {
		t.Fatalf("%v %+v", err, ans)
	}
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
	want := "[OverSire] CI of 9d1e07a (o/r) failed. CI › build › Run tests: exit code 1 Run: oversire ci why 7"
	if got := e.sender.sent()[0]; got != want || e.sender.to[0] != "s1" {
		t.Fatalf("%q", got)
	}
	eventually(t, "the job to end", func() bool { return len(e.n.List()) == 0 })
	e.n.wg.Wait() // the save comes after the job leaves the list
	if b := e.saved(); strings.Contains(b, "s1") {
		t.Fatalf("stored: %s", b)
	}
	q := e.waiter.calls[0]
	if q.Repo != "o/r" || q.Ref != "main" || q.Timeout != 300*time.Second || !q.Started.Equal(t0) {
		t.Fatalf("%+v", q)
	}
}

func TestNotifierPassText(t *testing.T) {
	r := failedRollup()
	r.State = checks.CISuccess
	r.Runs = []checks.CIRunView{{ID: "7", DurationS: 252, Conclusion: "success"}, {ID: "8", DurationS: 60, Conclusion: "success"}}
	if got, want := resultText(r, "main"), "[OverSire] CI of 9d1e07a (o/r) passed. 2 runs in 4 min 12 s."; got != want {
		t.Fatalf("%q", got)
	}
	r.State = checks.CINone
	if got := resultText(r, "main"); !strings.Contains(got, "started no run") {
		t.Fatalf("%q", got)
	}
}

func TestNotifierTextHasNoControlBytes(t *testing.T) {
	r := failedRollup()
	r.Runs[0].Failures[0].Messages = []string{"line one\nline two\x1b[31m\ttab"}
	got := resultText(r, "main")
	for _, c := range got {
		if c < 0x20 || c == 0x7f {
			t.Fatalf("control byte %q in %q", c, got)
		}
	}
}

func TestNotifierDoneAtOnce(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { t.Error("wait ran"); return checks.CIRollup{}, nil })
	r := failedRollup()
	e.adder.ans = checks.CIWatchAnswer{Done: true, Rollup: &r}
	ans, err := e.n.Start(context.Background(), e.req("s1"))
	if err != nil || !ans.Done || ans.Notify != "done" || ans.Rollup == nil || len(e.sender.sent()) != 0 || len(e.n.List()) != 0 {
		t.Fatalf("%v %+v", err, ans)
	}
}

// jobFailedRollup has a running run with a failed job and no failure view, and a second running run.
func jobFailedRollup(open int) checks.CIRollup {
	r := checks.CIRollup{Repo: "o/r", Ref: "main", SHA: sha1, State: checks.CIFailure, Done: false, Rev: "r2", Checks: []checks.CICheck{},
		Runs: []checks.CIRunView{{ID: "7", Workflow: "CI", Name: "CI", Status: "in_progress",
			Jobs: []checks.CIJob{{ID: "71", Name: "test", Conclusion: "failure"}, {ID: "72", Name: "lint", Status: "in_progress"}}}}}
	if open > 1 {
		r.Runs = append(r.Runs, checks.CIRunView{ID: "8", Workflow: "Deploy", Name: "Deploy", Status: "in_progress"})
	}
	return r
}

func TestNotifierPassesUntil(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return failedRollup(), nil })
	req := e.req("s1")
	req.Until = checks.CIUntilRun
	if _, err := e.n.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
	if q := e.waiter.calls[0]; q.Until != checks.CIUntilRun {
		t.Fatalf("%+v", q)
	}
	for _, r := range e.adder.reqs {
		if r.Until != "" {
			t.Fatalf("AddWatch got until: %+v", r)
		}
	}
}

func TestNotifierKeepsUntilInJob(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) {
		return checks.CIRollup{Repo: "o/r", State: checks.CIRunning, Rev: "r1"}, nil
	})
	req := e.req("s1")
	req.Until = checks.CIUntilRun
	if _, err := e.n.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if l := e.n.List(); len(l) != 1 || l[0].Request.Until != checks.CIUntilRun {
		t.Fatalf("%+v", l)
	}
}

func TestNotifierDefaultUntil(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return failedRollup(), nil })
	if _, err := e.n.Start(context.Background(), e.req("s1")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
	if q := e.waiter.calls[0]; q.Until != checks.CIUntilJob {
		t.Fatalf("%+v", q)
	}
}

func TestNotifierDoneAtOnceOnFailedJob(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return jobFailedRollup(2), nil })
	r := jobFailedRollup(2)
	e.adder.ans = checks.CIWatchAnswer{Rollup: &r}
	ans, err := e.n.Start(context.Background(), e.req("s1"))
	if err != nil || !ans.Done || ans.Notify != "done" || ans.Rollup == nil || len(e.n.List()) != 0 || len(e.waiter.calls) != 0 {
		t.Fatalf("%v %+v", err, ans)
	}
	until := e.req("s1")
	until.Until = checks.CIUntilAll
	if ans, err := e.n.Start(context.Background(), until); err != nil || ans.Done || ans.Notify != "queued" {
		t.Fatalf("until all: %v %+v", err, ans)
	}
}

func TestNotifierJobFailureText(t *testing.T) {
	r := jobFailedRollup(2)
	got := resultText(r, "main")
	for _, want := range []string{"failed.", "CI › test", "oversire ci logs 71", "2 runs still run."} {
		if !strings.Contains(got, want) {
			t.Errorf("%q has no %q", got, want)
		}
	}
	if got := resultText(jobFailedRollup(1), "main"); !strings.HasSuffix(got, "Run: oversire ci logs 71. 1 run still runs.") {
		t.Errorf("%q", got)
	}
	r.Runs[0].Failures = []checks.CIFailureView{{Job: "test", JobID: "71", Step: "Run tests", Messages: []string{}, LogTail: []string{"FAIL TestX"}}}
	want := "[OverSire] CI of 9d1e07a (o/r) failed. CI › test › Run tests: FAIL TestX Run: oversire ci logs 71. 2 runs still run."
	if got := resultText(r, "main"); got != want {
		t.Errorf("%q", got)
	}
	done := failedRollup()
	done.Runs = append(done.Runs, checks.CIRunView{ID: "8", Workflow: "Deploy", Status: "in_progress"})
	if got := resultText(done, "main"); !strings.HasSuffix(got, "Run: oversire ci why 7. 1 run still runs.") {
		t.Errorf("%q", got)
	}
}

func TestNotifierCannotSend(t *testing.T) {
	e := newNotifyEnv(t, nil)
	if _, err := e.n.Start(context.Background(), e.req("c1")); !errors.Is(err, ErrCannotSend) {
		t.Fatalf("%v", err)
	}
	if _, err := e.n.Start(context.Background(), e.req("nope")); !errors.Is(err, ErrNoSession) {
		t.Fatalf("%v", err)
	}
	if _, err := e.n.Start(context.Background(), checks.CIWatchRequest{Repo: "o/r", Ref: "main"}); err == nil || !strings.Contains(err.Error(), "notify") {
		t.Fatalf("%v", err)
	}
	if e.adder.count() != 0 {
		t.Fatal("a refused call added a watch")
	}
}

func TestNotifierFindsPaneKey(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return failedRollup(), nil })
	req := e.req("")
	req.Notify = &checks.CINotifyTarget{Session: "unknown", PaneKey: "t1:l1"}
	if _, err := e.n.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
	if e.sender.to[0] != "t1:l1" {
		t.Fatalf("%v", e.sender.to)
	}
}

func TestNotifierWaitsForOrcaIdle(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return failedRollup(), nil })
	e.sessions.set(session.DaemonSession{ID: "t1:l1", Runtime: agent.RuntimeOrca, State: session.PhaseWorking, Terminal: "term1"})
	req := e.req("t1:l1")
	if _, err := e.n.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the wait call", func() bool { e.waiter.mu.Lock(); defer e.waiter.mu.Unlock(); return len(e.waiter.calls) > 0 })
	time.Sleep(60 * time.Millisecond)
	if len(e.sender.sent()) != 0 {
		t.Fatal("the text went into a working session")
	}
	e.sessions.set(session.DaemonSession{ID: "t1:l1", Runtime: agent.RuntimeOrca, State: session.PhaseWaiting, Terminal: "term1"})
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
}

func TestNotifierSendsAfterIdleMax(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return failedRollup(), nil })
	e.n.idleMax = 30 * time.Millisecond
	e.sessions.set(session.DaemonSession{ID: "t1:l1", Runtime: agent.RuntimeOrca, State: session.PhaseWorking, Terminal: "term1"})
	e.n.now = time.Now
	if _, err := e.n.Start(context.Background(), e.req("t1:l1")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
}

func TestNotifierTimeout(t *testing.T) {
	var e *notifyEnv
	e = newNotifyEnv(t, func(n int, _ WaitQuery) (checks.CIRollup, error) {
		e.clk.add(31 * time.Second)
		return checks.CIRollup{Repo: "o/r", State: checks.CIRunning, Rev: "r1"}, nil
	})
	req := e.req("s1")
	req.TTL = 60
	if _, err := e.n.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
	if got, want := e.sender.sent()[0], "[OverSire] CI of main (o/r) did not end in 1 min. Run: oversire ci status main"; got != want {
		t.Fatalf("%q", got)
	}
	// Each round after the first extends the watch and sends the last rev.
	if e.adder.count() < 2 || e.adder.reqs[1].TTL != 60 || e.waiter.calls[1].Since != "r1" {
		t.Fatalf("adds %d, %+v", e.adder.count(), e.waiter.calls)
	}
}

func TestNotifierRetriesAfterError(t *testing.T) {
	e := newNotifyEnv(t, func(n int, _ WaitQuery) (checks.CIRollup, error) {
		if n < 3 {
			return checks.CIRollup{}, &checks.HomeError{Text: "mbp (home) is offline."}
		}
		return failedRollup(), nil
	})
	if _, err := e.n.Start(context.Background(), e.req("s1")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
}

// The jobs of an old notify.json start again, and a second start copies nothing.
func TestNotifierResume(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return failedRollup(), nil })
	live := NotifyJob{Key: "s1|o/r|main", Session: "s1", Request: e.req("s1"), CreatedAt: t0.Add(-time.Minute), ExpiresAt: t0.Add(time.Hour)}
	dead := NotifyJob{Key: "s1|o/r|old", Session: "s1", Request: e.req("s1"), CreatedAt: t0.Add(-time.Hour), ExpiresAt: t0.Add(-time.Minute)}
	b, _ := json.Marshal(map[string]any{"jobs": []NotifyJob{live, dead}})
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "ci"), 0o700); err != nil {
		t.Fatal(err)
	}
	move := func() {
		t.Helper()
		if err := MoveState(t.Context(), data, e.db); err != nil {
			t.Fatal(err)
		}
	}
	move() // no old file
	if got := e.saved(); got != "" {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(data, "ci", "notify.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	move()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- e.n.Resume(ctx) }()
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
	time.Sleep(30 * time.Millisecond)
	if len(e.sender.sent()) != 1 {
		t.Fatalf("%v", e.sender.sent())
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	move()
	if b := e.saved(); b != `{"jobs":[]}` {
		t.Fatalf("stored: %s", b)
	}
}

func TestNotifierStopKeepsJob(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) {
		return checks.CIRollup{Repo: "o/r", State: checks.CIRunning, Rev: "r1"}, nil
	})
	if _, err := e.n.Start(context.Background(), e.req("s1")); err != nil {
		t.Fatal(err)
	}
	e.n.cancel()
	e.n.wg.Wait()
	if b := e.saved(); !strings.Contains(b, `"session":"s1"`) {
		t.Fatalf("stored: %s", b)
	}
	if len(e.sender.sent()) != 0 {
		t.Fatal("a stop sent text")
	}
}

// TestNotifierListDuringAWrite reads the jobs while a new job waits for the writer of core.db.
func TestNotifierListDuringAWrite(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) { return checks.CIRollup{Rev: "r"}, nil })
	started, read := make(chan error, 1), make(chan struct{})
	err := e.db.Tx(t.Context(), func(*store.Tx) error {
		go func() {
			_, err := e.n.Start(context.Background(), e.req("s1"))
			started <- err
		}()
		go func() {
			defer close(read)
			for len(e.n.List()) == 0 {
				time.Sleep(time.Millisecond)
			}
		}()
		select {
		case <-read:
		case <-time.After(30 * time.Second):
			t.Error("the list waits for the write")
		}
		return nil
	})
	if err := errors.Join(err, <-started); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.saved(), `"s1"`) {
		t.Errorf("saved: %s", e.saved())
	}
}

func TestNotifierOneJobPerSession(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) {
		return checks.CIRollup{Repo: "o/r", State: checks.CIRunning, Rev: "r1"}, nil
	})
	for i := 0; i < 2; i++ {
		if ans, err := e.n.Start(context.Background(), e.req("s1")); err != nil || ans.Notify != "queued" {
			t.Fatalf("%v %+v", err, ans)
		}
	}
	if len(e.n.List()) != 1 || e.adder.count() != 1 {
		t.Fatalf("jobs %d adds %d", len(e.n.List()), e.adder.count())
	}
	other := e.req("s1")
	other.Ref = "dev"
	if _, err := e.n.Start(context.Background(), other); err != nil || len(e.n.List()) != 2 {
		t.Fatalf("%v %d", err, len(e.n.List()))
	}
}

func TestNotifierFull(t *testing.T) {
	e := newNotifyEnv(t, func(int, WaitQuery) (checks.CIRollup, error) {
		return checks.CIRollup{Repo: "o/r", State: checks.CIRunning, Rev: "r1"}, nil
	})
	for i := 0; i < maxNotifyJobs; i++ {
		req := e.req("s1")
		req.Ref = "b" + string(rune('a'+i))
		if _, err := e.n.Start(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	req := e.req("s1")
	req.Ref = "zz"
	if _, err := e.n.Start(context.Background(), req); !errors.Is(err, ErrFull) {
		t.Fatalf("%v", err)
	}
}

func TestNotifierUnknownRun(t *testing.T) {
	e := newNotifyEnv(t, func(n int, _ WaitQuery) (checks.CIRollup, error) {
		if n == 1 {
			return checks.CIRollup{Repo: "o/r", Ref: "9002", State: checks.CINone, Rev: "r0"}, nil
		}
		return checks.CIRollup{}, &checks.HomeError{Status: http.StatusNotFound, Text: "OverSire has no run 9002 in o/r."}
	})
	e.adder.ans = checks.CIWatchAnswer{Rollup: &checks.CIRollup{Repo: "o/r", Ref: "9002", State: checks.CINone}}
	req := e.req("s1")
	req.Ref = "9002"
	ans, err := e.n.Start(context.Background(), req)
	if err != nil || ans.Notify != "queued" || ans.Watch != nil {
		t.Fatalf("%v %+v", err, ans)
	}
	eventually(t, "the text", func() bool { return len(e.sender.sent()) == 1 })
	if got, want := e.sender.sent()[0], "[OverSire] OverSire has no run 9002 in o/r. Run: oversire ci status 9002"; got != want {
		t.Fatalf("%q", got)
	}
	eventually(t, "the job to end", func() bool { return len(e.n.List()) == 0 })
}
