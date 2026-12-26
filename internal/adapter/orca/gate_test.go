package orca

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	vorca "github.com/trebi-ai/agent-visor/backend/orca"

	"github.com/oversire/cli/internal/session"
)

// visorReplay gives the replay to the Orca CLI of agent-visor.
type visorReplay struct{ r *replay }

func (v visorReplay) Run(ctx context.Context, exe string, args []string) ([]byte, []byte, error) {
	return v.r.Run(ctx, exe, args, nil)
}

const (
	psIdle    = `{"ok":true,"result":{"worktrees":[{"worktreeId":"w1","path":"/wt/a","liveTerminalCount":1,"lastActivityAt":1792764909139,"agents":[{"paneKey":"t1:l1","state":"done"}]}]}}`
	psWorking = `{"ok":true,"result":{"worktrees":[{"worktreeId":"w1","agents":[{"paneKey":"t1:l1","state":"working"}]}]}}`
	termList  = `{"ok":true,"result":{"terminals":[{"handle":"h1","worktreeId":"w1","title":"claude","tabId":"t1","leafId":"l1"}]}}`
)

// gate gives a gate on a replay with the idle answers and a clock that the test moves.
func gate(t *testing.T) (*PollGate, *replay, *time.Time) {
	t.Helper()
	r := newReplay()
	r.on("worktree ps", psIdle)
	r.on("terminal list", termList)
	now := time.Unix(1000, 0)
	return NewPollGate(visorReplay{r}, func() time.Time { return now }), r, &now
}

// poll does what one poll of the visor backend does. ok is false when the gate holds it.
func poll(t *testing.T, g *PollGate) bool {
	t.Helper()
	cli := vorca.NewCLI("orca", g)
	if _, err := cli.Worktrees(context.Background()); err != nil {
		return false
	}
	if _, err := cli.Terminals(context.Background()); err != nil {
		t.Fatal(err)
	}
	return true
}

func TestGateRunsTheFirstPoll(t *testing.T) {
	g, r, _ := gate(t)
	if !poll(t, g) || len(r.calls) != 2 {
		t.Fatalf("first poll: %q", r.calls)
	}
	s, ok := g.Last()
	if !ok || len(s.Worktrees) != 1 || len(s.Terminals) != 1 || s.Busy || s.Dirty {
		t.Fatalf("state %+v %v", s, ok)
	}
	if len(s.rows) != 1 || s.rows[0].LiveTerms != 1 || s.rows[0].LastActivity != 1792764909139 {
		t.Fatalf("rows %+v", s.rows)
	}
}

func TestGateHoldsAPollThatIsNotDue(t *testing.T) {
	g, r, now := gate(t)
	poll(t, g)
	*now = now.Add(5 * time.Second)
	if poll(t, g) || len(r.calls) != 2 {
		t.Fatalf("a poll that is not due ran: %q", r.calls)
	}
	if _, _, err := g.Run(context.Background(), "orca", []string{"worktree", "ps", "--limit", "500", "--json"}); !errors.Is(err, ErrNotDue) {
		t.Fatalf("err %v", err)
	}
}

func TestGateIdleAndBusyIntervals(t *testing.T) {
	g, r, now := gate(t)
	poll(t, g)
	*now = now.Add(29 * time.Second)
	if poll(t, g) {
		t.Fatal("idle: due at 29 s")
	}
	*now = now.Add(time.Second)
	r.on("worktree ps", psWorking)
	if !poll(t, g) {
		t.Fatal("idle: not due at 30 s")
	}
	if s, _ := g.Last(); !s.Busy {
		t.Fatal("a working agent is not busy")
	}
	*now = now.Add(5 * time.Second)
	if poll(t, g) {
		t.Fatal("busy: due at 5 s")
	}
	*now = now.Add(time.Second)
	if !poll(t, g) {
		t.Fatal("busy: not due at 6 s")
	}
}

func TestGateHintForANewPane(t *testing.T) {
	g, _, now := gate(t)
	poll(t, g)
	*now = now.Add(time.Second)
	g.HintPane("t1:l1")
	if poll(t, g) {
		t.Fatal("a known pane read before the hint gap")
	}
	*now = now.Add(GateHintGap)
	if !poll(t, g) {
		t.Fatal("a known pane did not read after the hint gap")
	}
	*now = now.Add(time.Second)
	g.HintPane("t9:l9")
	if !poll(t, g) {
		t.Fatal("a new pane did not read at once")
	}
	var nilGate *PollGate
	nilGate.HintPane("t9:l9")
	nilGate.Touch()
}

func TestGateWriteMakesThePollDue(t *testing.T) {
	g, r, now := gate(t)
	poll(t, g)
	r.on("terminal send", `{"ok":true,"result":{}}`)
	if _, _, err := g.Run(context.Background(), "orca", []string{"terminal", "send", "--terminal", "h1", "--text", "x", "--json"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := g.Last(); !s.Dirty {
		t.Fatal("a write did not mark the read")
	}
	*now = now.Add(time.Second)
	if !poll(t, g) {
		t.Fatal("a write did not make the poll due")
	}
	if s, _ := g.Last(); s.Dirty {
		t.Fatal("a new read is still dirty")
	}
}

func TestGateFailedReadWaitsIdle(t *testing.T) {
	g, r, now := gate(t)
	poll(t, g)
	*now = now.Add(GateIdle)
	r.on("terminal list") // no answer: the call fails
	cli := vorca.NewCLI("orca", g)
	if _, err := cli.Worktrees(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Terminals(context.Background()); err == nil {
		t.Fatal("the terminal list must fail")
	}
	if s, _ := g.Last(); s.At != time.Unix(1000, 0) {
		t.Fatalf("a failed read changed the state: %v", s.At)
	}
	r.on("terminal list", termList)
	*now = now.Add(GateIdle - time.Second)
	if poll(t, g) {
		t.Fatal("a failed read tried again before GateIdle")
	}
	*now = now.Add(time.Second)
	if !poll(t, g) {
		t.Fatal("a failed read did not try again after GateIdle")
	}
}

func TestGateLastTooOld(t *testing.T) {
	g, _, now := gate(t)
	poll(t, g)
	*now = now.Add(GateMaxAge + time.Second)
	if _, ok := g.Last(); ok {
		t.Fatal("an old read is valid")
	}
	var nilGate *PollGate
	if _, ok := nilGate.Last(); ok {
		t.Fatal("a nil gate has a read")
	}
}

func TestGateWithTheVisorBackend(t *testing.T) {
	r := newReplay()
	r.on("worktree ps", psIdle)
	r.on("terminal list", termList)
	g := NewPollGate(visorReplay{r}, time.Now)
	var polls atomic.Int32
	b, err := vorca.New(vorca.Options{CLI: vorca.NewCLI("orca", g), Dir: t.TempDir(), Poll: 10 * time.Millisecond, Discover: true,
		OnPoll: func() { polls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close(context.Background()) }()
	time.Sleep(300 * time.Millisecond)
	if n := len(r.args("worktree ps")); n != 1 {
		t.Fatalf("worktree ps ran %d times in 300 ms", n)
	}
	if polls.Load() != 1 {
		t.Fatalf("OnPoll ran %d times", polls.Load())
	}
	if s, _ := g.Last(); b.Snapshot().At.Sub(s.At) > time.Second {
		t.Fatalf("snapshot at %v, read at %v", b.Snapshot().At, s.At)
	}
}

// shared gives a driver whose gate has one read from the replay.
func shared(t *testing.T) (*Orca, *replay, *PollGate) {
	t.Helper()
	o, r := setup()
	g, _, _ := gate(t)
	poll(t, g)
	g.now = time.Now
	g.last.At = time.Now()
	o.WithVisor(&fakeHost{}, &fakeBackend{}).WithGate(g)
	return o, r, g
}

func TestWorktreesFromTheSharedRead(t *testing.T) {
	o, r, g := shared(t)
	wts, err := o.worktreeCards(context.Background())
	terms, _ := o.terminals(context.Background()) //nolint:errcheck // the shared read has no error
	if err != nil || len(wts) != 1 || len(terms) != 1 || len(r.calls) != 0 {
		t.Fatalf("shared read: %v %v %v %q", err, wts, terms, r.calls)
	}
	g.last.At = time.Now().Add(-time.Minute)
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[{"worktreeId":"w2"}]}}`)
	if wts, err := o.worktreeCards(context.Background()); err != nil || wts[0].ID != "w2" {
		t.Fatalf("old read: %v %v", err, wts)
	}
}

func TestWorkspacesFromTheSharedRead(t *testing.T) {
	o, r, _ := shared(t)
	ws, err := o.Workspaces(context.Background())
	if err != nil || len(ws) != 1 || len(r.calls) != 0 {
		t.Fatalf("workspaces %#v %v %q", ws, err, r.calls)
	}
	w := ws[0]
	if w.LiveTerminals != 1 || !w.LastActivity.Equal(time.UnixMilli(1792764909139)) ||
		!slices.Equal(w.Terminals, []session.DaemonTerminal{{ID: "h1", Title: "claude", Session: "t1:l1"}}) {
		t.Fatalf("card %#v", w)
	}
}

func TestWorkspacesReadAgainAfterAWrite(t *testing.T) {
	o, r, _ := shared(t)
	r.on("terminal close", `{"ok":true,"result":{}}`)
	if _, err := o.call(context.Background(), time.Second, "terminal", "close", "--terminal", "h1"); err != nil {
		t.Fatal(err)
	}
	r.on("worktree ps", psIdle)
	r.on("terminal list", termList)
	if _, err := o.Workspaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.args("worktree ps")) != 1 || len(r.args("terminal list")) != 1 {
		t.Fatalf("a dirty read must call Orca: %q", r.calls)
	}
}

func TestRetireWorkersUsesTheSharedRead(t *testing.T) {
	o, r, g := shared(t)
	g.last.Terminals = []vorca.Terminal{{Handle: "c1", Title: coordinatorTitle}}
	r.on("terminal close", `{"ok":true,"result":{}}`)
	o.RetireWorkers(context.Background(), t.TempDir()+"/none.json", quiet)
	if len(r.args("terminal list")) != 0 || len(r.args("terminal close")) != 1 {
		t.Fatalf("calls %q", r.calls)
	}
}
