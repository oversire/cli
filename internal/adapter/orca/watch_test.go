package orca

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"

	vorca "github.com/trebi-ai/agent-visor/backend/orca"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/session"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
	calls  int
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newClock() *fakeClock { return &fakeClock{now: time.Unix(1_800_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, fakeTimer{c.now.Add(d), ch})
	return ch
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	kept := c.timers[:0]
	for _, t := range c.timers {
		if !t.at.After(c.now) {
			t.ch <- c.now
		} else {
			kept = append(kept, t)
		}
	}
	c.timers = kept
	c.mu.Unlock()
}

// settle waits until the watcher makes no more timers, which means it waits in its select.
func (c *fakeClock) settle(t *testing.T) {
	t.Helper()
	last := -1
	for range 200 {
		c.mu.Lock()
		n := c.calls
		c.mu.Unlock()
		if n == last {
			return
		}
		last = n
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("the watcher does not settle")
}

// step moves the clock in steps of one watchBeat, so that no step looks like a wake.
func (c *fakeClock) step(t *testing.T, d time.Duration) {
	for d > 0 {
		s := min(d, watchBeat)
		c.advance(s)
		c.settle(t)
		d -= s
	}
}

type fakeLister struct {
	mu     sync.Mutex
	cards  []vorca.Worktree
	terms  []vorca.Terminal
	up     bool
	err    error
	polls  int
	checks int
}

func (f *fakeLister) worktreeCards(context.Context) ([]vorca.Worktree, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	return f.cards, f.err
}

func (f *fakeLister) terminals(context.Context) ([]vorca.Terminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.terms, nil
}

func (f *fakeLister) reachable(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	return f.up
}

func (f *fakeLister) count() (polls, checks int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.polls, f.checks
}

func (f *fakeLister) set(cards []vorca.Worktree) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cards = cards
}

func recordedPoll(t *testing.T) ([]vorca.Worktree, []vorca.Terminal) {
	t.Helper()
	var ps struct {
		Result struct {
			Worktrees []vorca.Worktree `json:"worktrees"`
		} `json:"result"`
	}
	var tl struct {
		Result struct {
			Terminals []vorca.Terminal `json:"terminals"`
		} `json:"result"`
	}
	for name, v := range map[string]any{"testdata/watch/worktree-ps.json": &ps, "testdata/watch/terminal-list.json": &tl} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatal(err)
		}
	}
	return ps.Result.Worktrees, tl.Result.Terminals
}

func idle(state string) []vorca.Worktree {
	return []vorca.Worktree{{ID: "w1", Repo: "app", Path: "/p", Agents: []vorca.Agent{{PaneKey: "t:l", State: state, AgentType: "claude"}}}}
}

func start(t *testing.T, l *fakeLister) (*Watcher, *fakeClock, *session.Book, func()) {
	t.Helper()
	c := newClock()
	book := session.NewBook("mbp", "", nil, c.Now)
	w := NewWatcher(l, book, c)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	c.settle(t)
	return w, c, book, func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func TestStartPollAndHint(t *testing.T) {
	l := &fakeLister{up: true, cards: idle("done")}
	w, c, _, stop := start(t, l)
	defer stop()
	if p, _ := l.count(); p != 1 || w.Health() != healthOK {
		t.Fatalf("start: %d polls, %s", p, w.Health())
	}
	w.Hint()
	c.settle(t)
	c.step(t, watchMinGap)
	if p, _ := l.count(); p != 2 {
		t.Fatalf("hint: %d polls", p)
	}
}

func TestHintsCoalesce(t *testing.T) {
	l := &fakeLister{up: true, cards: idle("done")}
	w, c, _, stop := start(t, l)
	defer stop()
	for range 10 {
		w.Hint()
		c.advance(10 * time.Millisecond)
	}
	c.settle(t)
	c.step(t, 3*time.Second)
	if p, _ := l.count(); p-1 > 2 {
		t.Fatalf("10 hints gave %d polls", p-1)
	}
}

func TestBaselineFollowsStates(t *testing.T) {
	l := &fakeLister{up: true, cards: idle("working")}
	_, c, _, stop := start(t, l)
	defer stop()
	c.step(t, watchBusy-watchBeat)
	if p, _ := l.count(); p != 1 {
		t.Fatalf("busy, early: %d", p)
	}
	l.set(idle("done"))
	c.step(t, watchBeat)
	if p, _ := l.count(); p != 2 {
		t.Fatalf("busy interval: %d", p)
	}
	c.step(t, watchBusy+watchBeat)
	if p, _ := l.count(); p != 2 {
		t.Fatalf("idle must wait longer: %d", p)
	}
	c.step(t, watchIdle-watchBusy-watchBeat)
	if p, _ := l.count(); p != 3 {
		t.Fatalf("idle interval: %d", p)
	}
}

func TestWakePolls(t *testing.T) {
	l := &fakeLister{up: true, cards: idle("done")}
	_, c, _, stop := start(t, l)
	defer stop()
	c.advance(time.Minute)
	c.settle(t)
	if p, _ := l.count(); p != 2 {
		t.Fatalf("wake: %d polls", p)
	}
}

func TestUnreachableBacksOff(t *testing.T) {
	l := &fakeLister{up: false}
	w, c, _, stop := start(t, l)
	defer stop()
	if p, ch := l.count(); p != 0 || ch != 1 || w.Health() != healthUnavailable {
		t.Fatalf("polls %d checks %d %s", p, ch, w.Health())
	}
	c.step(t, watchRetry-watchBeat)
	if _, ch := l.count(); ch != 1 {
		t.Fatalf("early retry: %d", ch)
	}
	c.step(t, watchBeat)
	if _, ch := l.count(); ch != 2 {
		t.Fatalf("retry: %d", ch)
	}
}

func TestErrorHealth(t *testing.T) {
	l := &fakeLister{up: true, err: errors.New("orca worktree ps: bad")}
	w, _, _, stop := start(t, l)
	defer stop()
	if w.Health() != "error: orca worktree ps: bad" {
		t.Fatalf("%s", w.Health())
	}
}

func TestApplyRecorded(t *testing.T) {
	cards, terms := recordedPoll(t)
	c := newClock()
	book := session.NewBook("mbp", "", nil, c.Now)
	w := NewWatcher(&fakeLister{}, book, c)
	if !w.apply(cards, terms) {
		t.Fatal("the data has working agents")
	}
	all := book.All()
	agents, archived := 0, ""
	for _, card := range cards {
		if card.IsArchived {
			archived = card.Agents[0].PaneKey
			continue
		}
		agents += len(card.Agents)
	}
	if len(all) != agents || archived == "" {
		t.Fatalf("%d sessions, %d agents", len(all), agents)
	}
	if _, ok := book.Get(archived); ok {
		t.Fatal("an archived worktree gives a session")
	}
	seen := map[string]bool{}
	for _, s := range all {
		if s.Runtime != agentdef.RuntimeOrca || s.Workspace == "" || s.Cwd == "" || s.Harness != "claude" || s.Sources[0] != "orca" {
			t.Fatalf("%+v", s)
		}
		switch {
		case s.State == session.PhaseWorking && s.Reason == session.ReasonMonitoring:
			seen["monitoring"] = true
		case s.State == session.PhaseWorking:
			seen["working"] = true
		case s.State == session.PhaseWaiting:
			seen["waiting"] = true
			if tool, _ := book.Tool(s.ID); tool != "AskUserQuestion" {
				t.Fatalf("tool %q", tool)
			}
		case s.State == session.PhaseDone:
			seen["done"] = true
		}
		if s.Terminal == "" {
			seen["no terminal"] = true
		}
	}
	for _, k := range []string{"monitoring", "working", "waiting", "done", "no terminal"} {
		if !seen[k] {
			t.Errorf("no session with %s", k)
		}
	}
	got, _ := book.Get("d9534963-3f90-46f5-83c0-eea61ed16847:c812e779-8d8e-4f95-905f-40e8c893d014")
	if got.Terminal == "" || got.Repo != "oversire-workspace" || got.LastMessage == "" || got.Prompt == "" {
		t.Fatalf("%+v", got)
	}

	// A pane that is gone ends its session.
	c.advance(time.Second)
	w.apply(cards[:1], terms)
	if n := len(book.All()); n != len(cards[0].Agents) {
		t.Fatalf("%d sessions after the panes went", n)
	}
}

func TestBlocked(t *testing.T) {
	c := newClock()
	book := session.NewBook("mbp", "", nil, c.Now)
	w := NewWatcher(&fakeLister{}, book, c)
	w.apply(idle("blocked"), nil)
	if s, _ := book.Get("t:l"); s.State != session.PhaseWaiting || s.Reason != session.ReasonPermission {
		t.Fatalf("%+v", s)
	}
}

// The book decides between hook and Orca patches: a newer hook wins, and Orca needs OrcaLag over the last hook.
func TestBookPrecedence(t *testing.T) {
	c := newClock()
	book := session.NewBook("mbp", "", nil, c.Now)
	w := NewWatcher(&fakeLister{}, book, c)
	w.apply(idle("working"), nil)
	c.advance(time.Second)
	waiting, question := session.PhaseWaiting, session.ReasonQuestion
	book.Apply(session.Patch{ID: "t:l", Source: session.FromHook, At: c.Now(), State: &waiting, Reason: &question})

	c.advance(time.Second)
	w.apply(idle("working"), nil)
	if s, _ := book.Get("t:l"); s.State != session.PhaseWaiting || s.Reason != session.ReasonQuestion {
		t.Fatalf("Orca within the lag: %+v", s)
	}
	c.advance(session.OrcaLag)
	w.apply(idle("waiting"), nil)
	if s, _ := book.Get("t:l"); s.Reason != session.ReasonQuestion {
		t.Fatalf("Orca waiting must keep the hook reason: %+v", s)
	}
	w.apply(idle("working"), nil)
	if s, _ := book.Get("t:l"); s.State != session.PhaseWorking {
		t.Fatalf("Orca after the lag: %+v", s)
	}
}

// Orca went to monitoring 3 minutes after the turn, on the recap of Claude, with no shell (OVERSIRE-335).
func TestStaleMonitoring(t *testing.T) {
	var a vorca.Agent
	card := `{"paneKey":"t:l","state":"working","workingMode":"monitoring","agentType":"claude","toolName":"Bash",
		"mainAgent":{"state":"done","stateStartedAt":1792925979532},"stateStartedAt":1792926167685,"updatedAt":1792926167685}`
	if err := json.Unmarshal([]byte(card), &a); err != nil {
		t.Fatal(err)
	}
	c := newClock()
	book := session.NewBook("mbp", "", nil, c.Now)
	w := NewWatcher(&fakeLister{}, book, c)
	done, end := session.PhaseDone, session.ReasonTurnEnd
	book.Apply(session.Patch{ID: "t:l", Source: session.FromHook, At: c.Now(), State: &done, Reason: &end})
	c.advance(session.OrcaLag + time.Second)
	if w.apply([]vorca.Worktree{{ID: "w1", Repo: "app", Path: "/p", Agents: []vorca.Agent{a}}}, nil) {
		t.Fatal("a stale monitoring card is not busy")
	}
	if s, _ := book.Get("t:l"); s.State != session.PhaseDone || s.Reason != session.ReasonTurnEnd {
		t.Fatalf("%+v", s)
	}
}

func watchData(t *testing.T, name string) string {
	b, err := os.ReadFile("testdata/watch/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWorktrees(t *testing.T) {
	o, r := setup()
	r.on("worktree ps", watchData(t, "worktree-ps.json"))
	cards, err := o.worktreeCards(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 7 {
		t.Fatalf("cards: %d", len(cards))
	}
	c := cards[0]
	if c.DisplayName != "OVERSIRE-234" || len(c.Agents) != 1 || c.Agents[0].WorkingMode != "monitoring" || c.Agents[0].ToolName != "Bash" || c.Agents[0].StateStartedAt == 0 {
		t.Fatalf("%+v", c)
	}
	want := []string{"worktree", "ps", "--limit", "500", "--json"}
	if got := r.args("worktree ps")[0]; !slices.Equal(got, want) {
		t.Fatalf("args %v", got)
	}
}

func TestTerminals(t *testing.T) {
	o, r := setup()
	r.on("terminal list", watchData(t, "terminal-list.json"))
	ts, err := o.terminals(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	orphans := 0
	for _, x := range ts {
		if x.Handle == "" || x.PaneKey() == ":" {
			t.Fatalf("%+v", x)
		}
		if x.Orphaned {
			orphans++
			if x.PaneKey() != x.RecordedPaneKey {
				t.Fatalf("orphan pane: %+v", x)
			}
		}
	}
	if orphans == 0 {
		t.Fatal("the data has no orphaned terminal")
	}
	if got := r.args("terminal list")[0]; !slices.Equal(got, []string{"terminal", "list", "--limit", "500", "--json"}) {
		t.Fatalf("args %v", got)
	}
}

func TestReachable(t *testing.T) {
	o, r := setup()
	r.on("status --json", watchData(t, "status.json"), `{"ok":true,"result":{"runtime":{"reachable":false}}}`, `{"ok":false,"error":{"code":"no_app","message":"Orca is not running"}}`)
	if !o.reachable(context.Background()) {
		t.Fatal("recorded status is reachable")
	}
	if o.reachable(context.Background()) {
		t.Fatal("reachable false")
	}
	if o.reachable(context.Background()) {
		t.Fatal("error answer")
	}
	if o.reachable(context.Background()) {
		t.Fatal("no CLI answer")
	}
}

// TestLive polls the Orca of this machine once. It runs only with OVERSIRE_LIVE=1. The calls only read.
func TestLive(t *testing.T) {
	if os.Getenv("OVERSIRE_LIVE") != "1" {
		t.Skip("OVERSIRE_LIVE is not 1")
	}
	exe, ok := FindCLI(exec.LookPath)
	if !ok {
		t.Skip("no Orca CLI")
	}
	book := session.NewBook("live", "", nil, nil)
	w := NewWatcher(New(exe, proc.Local{}), book, nil)
	w.poll(context.Background())
	if w.Health() != healthOK {
		t.Fatalf("health: %s", w.Health())
	}
	for _, s := range book.All() {
		t.Logf("%s %s %s %s %s", s.ID, s.State, s.Reason, s.Terminal, s.Repo)
	}
	if len(book.All()) == 0 {
		t.Fatal("no sessions")
	}
}
