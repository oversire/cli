package verify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/wire"
)

// fakeCPU gives the CPU trees that a test sets, by root pid.
type fakeCPU struct {
	mu    sync.Mutex
	trees map[int]TreeCPU
	err   error
	calls [][]int
}

func (f *fakeCPU) Sample(_ context.Context, roots []int) (map[int]TreeCPU, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, roots)
	if f.err != nil {
		return nil, f.err
	}
	out := map[int]TreeCPU{}
	for _, r := range roots {
		if t, ok := f.trees[r]; ok {
			out[r] = t
		}
	}
	return out, nil
}

func (f *fakeCPU) set(root int, t TreeCPU) { f.mu.Lock(); f.trees[root] = t; f.mu.Unlock() }
func (f *fakeCPU) count() int              { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type stallRig struct {
	*rig
	cpu  *fakeCPU
	lock screenLock
}

// newStallRig gives a rig whose runner reports pid 100 and blocks, with a fake CPU sampler and screen.
func newStallRig(t *testing.T) *stallRig {
	t.Helper()
	s := &stallRig{rig: newRig(t, nil), cpu: &fakeCPU{trees: map[int]TreeCPU{100: {100: time.Second}}}}
	s.runner.pid = 100
	s.runner.block = make(chan struct{})
	s.b.cpu = s.cpu
	s.b.screen = func(context.Context) screenLock { s.mu.Lock(); defer s.mu.Unlock(); return s.lock }
	t.Cleanup(func() {
		select {
		case <-s.runner.block:
		default:
			close(s.runner.block)
		}
	})
	return s
}

func (s *stallRig) setLock(l screenLock) { s.mu.Lock(); s.lock = l; s.mu.Unlock() }

// start makes a running run and waits for the command.
func (s *stallRig) start(t *testing.T, argv ...string) string {
	t.Helper()
	a := s.request(t, s.req(argv...))
	<-s.runner.started
	s.mu.Lock()
	s.frames = nil // only the frames of the stall marks count
	s.mu.Unlock()
	return a.Run.ID
}

// steps moves the clock one minute and watches, n times.
func (s *stallRig) steps(n int) {
	for range n {
		s.clock.Advance(time.Minute)
		s.b.watchStalls(context.Background())
	}
}

func (s *stallRig) record(t *testing.T, id string) wire.VerifyRun {
	t.Helper()
	r, err := s.ledger.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *stallRig) frameCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, f := range s.frames {
		if _, ok := f.(wire.VerifyFrame); ok {
			n++
		}
	}
	return n
}

func TestStallMarksAnIdleRun(t *testing.T) {
	s := newStallRig(t)
	id := s.start(t, "go", "test")
	s.steps(5)
	r := s.record(t, id)
	if r.State != wire.VerifyRunning || r.Stall == nil || !r.Stall.Since.Equal(t0) || r.Stall.Hint != "No output and no CPU for 5 min." || r.Stall.ScreenLocked {
		t.Fatalf("%+v %+v", r, r.Stall)
	}
	s.b.mu.Lock()
	reason := s.b.live[id].reason
	s.b.mu.Unlock()
	if reason != "" {
		t.Fatalf("the broker stopped the run: %s", reason)
	}
	rows := s.rows.stalls()
	if s.frameCount() != 1 || len(rows) != 1 || rows[0].episode != 1 || rows[0].idle != 5*time.Minute || rows[0].run.Stall == nil {
		t.Fatalf("%d frames, rows %+v", s.frameCount(), rows)
	}
	// A stall that goes on gives no new record.
	s.steps(2)
	if s.frameCount() != 1 || len(s.rows.stalls()) != 1 {
		t.Fatalf("%d frames, %d rows", s.frameCount(), len(s.rows.stalls()))
	}
}

func TestStallNotBeforeTheLimit(t *testing.T) {
	s := newStallRig(t)
	id := s.start(t, "go", "test")
	s.steps(4)
	if r := s.record(t, id); r.Stall != nil || s.frameCount() != 0 {
		t.Fatalf("%+v", r.Stall)
	}
}

func TestStallClearsWhenCPUMoves(t *testing.T) {
	s := newStallRig(t)
	id := s.start(t, "go", "test")
	s.steps(5)
	if s.record(t, id).Stall == nil {
		t.Fatal("no mark")
	}
	s.cpu.set(100, TreeCPU{100: 2 * time.Second})
	s.steps(1)
	if r := s.record(t, id); r.Stall != nil || s.frameCount() != 2 || len(s.rows.stalls()) != 1 {
		t.Fatalf("%+v, %d frames", r.Stall, s.frameCount())
	}
}

func TestStallClearsOnOutput(t *testing.T) {
	s := newStallRig(t)
	id := s.start(t, "go", "test")
	s.steps(5)
	s.runner.mu.Lock()
	out := s.runner.specs[0].Out
	s.runner.mu.Unlock()
	_, _ = io.WriteString(out, "ok\n")
	s.steps(1)
	if r := s.record(t, id); r.Stall != nil {
		t.Fatalf("%+v", r.Stall)
	}
}

func TestStallAChildThatEndsIsNoMove(t *testing.T) {
	s := newStallRig(t)
	s.cpu.set(100, TreeCPU{100: time.Second, 101: 5 * time.Second})
	id := s.start(t, "go", "test")
	s.steps(2)
	s.cpu.set(100, TreeCPU{100: time.Second})
	s.steps(3)
	if r := s.record(t, id); r.Stall == nil {
		t.Fatal("no mark")
	}
}

func TestStallSecondEpisodeWritesASecondRow(t *testing.T) {
	s := newStallRig(t)
	id := s.start(t, "go", "test")
	s.steps(5)
	s.cpu.set(100, TreeCPU{100: 2 * time.Second})
	s.steps(1)
	if s.record(t, id).Stall != nil {
		t.Fatal("the mark stays")
	}
	s.steps(4)
	if s.record(t, id).Stall != nil {
		t.Fatal("a mark before the limit")
	}
	s.steps(1)
	r := s.record(t, id)
	rows := s.rows.stalls()
	if r.Stall == nil || !r.Stall.Since.Equal(t0.Add(6*time.Minute)) || len(rows) != 2 || rows[0].episode != 1 || rows[1].episode != 2 {
		t.Fatalf("%+v rows %+v", r.Stall, rows)
	}
}

func TestStallNeedsThePid(t *testing.T) {
	s := newStallRig(t)
	s.runner.pid = 0
	id := s.start(t, "go", "test")
	s.steps(6)
	if r := s.record(t, id); r.Stall != nil || s.cpu.count() != 0 {
		t.Fatalf("%+v, %d samples", r.Stall, s.cpu.count())
	}
}

func TestStallSamplerErrorMarksNothing(t *testing.T) {
	s := newStallRig(t)
	s.cpu.err = errors.New("ps: no answer")
	id := s.start(t, "go", "test")
	s.steps(6)
	if r := s.record(t, id); r.Stall != nil || s.cpu.count() != 6 {
		t.Fatalf("%+v, %d samples", r.Stall, s.cpu.count())
	}
}

func TestStallSamplesOnceForAllRuns(t *testing.T) {
	s := newStallRig(t)
	s.cpu.set(101, TreeCPU{101: time.Second})
	a := s.start(t, "go", "test")
	b := s.start(t, "go", "vet")
	s.steps(1)
	s.cpu.mu.Lock()
	calls := s.cpu.calls
	s.cpu.mu.Unlock()
	if len(calls) != 1 || len(calls[0]) != 2 {
		t.Fatalf("calls %v", calls)
	}
	s.steps(4)
	if s.record(t, a).Stall == nil || s.record(t, b).Stall == nil || s.cpu.count() != 5 {
		t.Fatalf("%d samples", s.cpu.count())
	}
}

func TestStallTellsTheLockedScreen(t *testing.T) {
	s := newStallRig(t)
	s.setLock(lockOn)
	id := s.start(t, "go", "test")
	s.steps(5)
	r := s.record(t, id)
	if r.Stall == nil || !r.Stall.ScreenLocked || !strings.Contains(r.Stall.Hint, "The screen is locked") {
		t.Fatalf("%+v", r.Stall)
	}
	s.setLock(lockOff)
	s.steps(1)
	r = s.record(t, id)
	if r.Stall == nil || r.Stall.ScreenLocked || !strings.Contains(r.Stall.Hint, "Look for a prompt on mbp.") || !r.Stall.Since.Equal(t0) {
		t.Fatalf("%+v", r.Stall)
	}
	if s.frameCount() != 2 || len(s.rows.stalls()) != 1 {
		t.Fatalf("%d frames, %d rows", s.frameCount(), len(s.rows.stalls()))
	}
}

func TestStallEndsWithTheRun(t *testing.T) {
	s := newStallRig(t)
	id := s.start(t, "go", "test")
	s.steps(5)
	close(s.runner.block)
	r := s.finish(t, id)
	if r.State != wire.VerifyPassed || r.Stall != nil {
		t.Fatalf("%+v", r)
	}
	s.steps(5)
	if s.record(t, id).Stall != nil || len(s.rows.stalls()) != 1 {
		t.Fatal("a mark after the end")
	}
}

func TestMirrorCopiesTheStall(t *testing.T) {
	r := newRig(t, nil)
	ctx := context.Background()
	run := wire.VerifyRun{ID: "vr_0000000000000001", Repo: "o/r", Tool: "go test", Machine: "mbt", Requester: "mbp", State: wire.VerifyQueued, QueuedAt: t0}
	if err := r.ledger.Add(ctx, run); err != nil {
		t.Fatal(err)
	}
	l := &liveRun{run: run, remote: "mbt", waiters: map[string]bool{}, done: make(chan struct{}), changed: make(chan struct{})}
	start := t0.Add(time.Second)
	there := run
	there.State, there.StartedAt = wire.VerifyRunning, &start
	r.b.mirror(ctx, l, there)
	if got, _ := r.ledger.Get(ctx, run.ID); got.State != wire.VerifyRunning || got.Stall != nil || len(r.frames) != 2 {
		t.Fatalf("start %+v, %d frames", got, len(r.frames))
	}
	there.Stall = &wire.VerifyStall{Since: start, Hint: "No output and no CPU for 5 min."}
	r.b.mirror(ctx, l, there)
	r.b.mirror(ctx, l, there)
	if got, _ := r.ledger.Get(ctx, run.ID); got.Stall == nil || !got.Stall.Equal(there.Stall) || len(r.frames) != 3 {
		t.Fatalf("stall %+v, %d frames", got.Stall, len(r.frames))
	}
	there.Stall = nil
	r.b.mirror(ctx, l, there)
	if got, _ := r.ledger.Get(ctx, run.ID); got.Stall != nil || len(r.frames) != 4 || len(r.rows.stalls()) != 0 {
		t.Fatalf("clear %+v, %d frames, %d rows", got.Stall, len(r.frames), len(r.rows.stalls()))
	}
}

func TestHomePutDropsTheStallForAnOldHome(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(data))
		mu.Unlock()
		if strings.Contains(string(data), `"stall"`) || strings.Contains(string(data), "vr_bad") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"json: unknown field \"stall\""}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	h := NewHomeClient(&fakeGroup{self: "B", home: "A", homeBase: srv.URL, homeToken: "tok"}, "", srv.Client())
	ctx := context.Background()
	run := wire.VerifyRun{ID: "vr_1", State: wire.VerifyRunning, Stall: &wire.VerifyStall{Since: t0, Hint: "h"}}
	if err := h.Put(ctx, run); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], `"stall"`) || strings.Contains(bodies[1], `"stall"`) || run.Stall == nil {
		t.Fatalf("bodies %q", bodies)
	}
	// A 400 for a run with no mark stays an error, with no second put.
	bodies = nil
	var he *ci.HomeError
	if err := h.Put(ctx, wire.VerifyRun{ID: "vr_bad"}); !errors.As(err, &he) || he.Status != http.StatusBadRequest || len(bodies) != 1 {
		t.Fatalf("%v, %d puts", err, len(bodies))
	}
}

func TestTreeCPUMoved(t *testing.T) {
	for _, c := range []struct {
		name     string
		old, now TreeCPU
		want     bool
	}{
		{"same", TreeCPU{1: time.Second, 2: time.Second}, TreeCPU{1: time.Second, 2: time.Second}, false},
		{"more time", TreeCPU{1: time.Second}, TreeCPU{1: 2 * time.Second}, true},
		{"new process", TreeCPU{1: time.Second}, TreeCPU{1: time.Second, 3: 0}, true},
		{"a child ended", TreeCPU{1: time.Second, 2: 9 * time.Second}, TreeCPU{1: time.Second}, false},
		{"less time", TreeCPU{1: 2 * time.Second}, TreeCPU{1: time.Second}, false},
		{"no base", nil, TreeCPU{1: time.Second}, true},
	} {
		if got := c.now.movedFrom(c.old); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestScreenLockIn(t *testing.T) {
	const head = `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>IOConsoleUsers</key><array><dict>`
	locked := head + "<key>CGSSessionScreenIsLocked</key>\n\t\t\t<true/><key>kCGSSessionUserNameKey</key><string>fritz</string></dict></array></dict></plist>"
	open := head + "<key>kCGSSessionUserNameKey</key><string>fritz</string></dict></array></dict></plist>"
	none := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>IOKitBuildVersion</key><string>x</string></dict></plist>`
	if screenLockIn([]byte(locked)) != lockOn || screenLockIn([]byte(open)) != lockOff || screenLockIn([]byte(none)) != lockUnknown {
		t.Fatal("lock states")
	}
}

func TestStallHintTexts(t *testing.T) {
	for l, want := range map[screenLock]string{
		lockUnknown: "No output and no CPU for 5 min.",
		lockOff:     "No output and no CPU for 5 min. A macOS prompt can block this run. Look for a prompt on mbp.",
		lockOn:      "No output and no CPU for 5 min. The screen is locked. A macOS prompt can block this run. Unlock the Mac and look for a prompt.",
	} {
		if got := l.hint(5*time.Minute, "mbp"); got != want {
			t.Errorf("%d: %q", l, got)
		}
	}
}
