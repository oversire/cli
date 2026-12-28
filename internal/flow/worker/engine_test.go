package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

var t0 = time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)

// book is a fake session book. Live sessions have a key.
type book struct {
	mu    sync.Mutex
	byID  map[string]session.DaemonSession
	tools map[string][2]string
	feed  chan string // the ids that Watch gives
}

func newBook(ss ...session.DaemonSession) *book {
	b := &book{byID: map[string]session.DaemonSession{}, tools: map[string][2]string{}, feed: make(chan string, 16)}
	for _, s := range ss {
		b.byID[s.ID] = s
	}
	return b
}

func (b *book) Get(id string) (session.DaemonSession, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.byID[id]
	return s, ok
}

func (b *book) ByKey(rt, key string) (session.DaemonSession, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.byID {
		if s.Key == key && s.Runtime == rt {
			return s, true
		}
	}
	return session.DaemonSession{}, false
}

func (b *book) Watch() (<-chan string, func()) { return b.feed, func() {} }

func (b *book) Tool(id string) (string, string) { return b.tools[id][0], b.tools[id][1] }

// unkey ends the live key of a session, as a stop does.
func (b *book) unkey(id string) {
	s := b.byID[id]
	s.Key = ""
	b.byID[id] = s
}

// fakeTurns is a runtime.TurnSource with a fixed history. ints counts the interrupts.
type fakeTurns struct {
	history []session.SessionTurn
	ints    *atomic.Int32
}

func (f fakeTurns) Turns(_ context.Context, after int) ([]session.SessionTurn, <-chan session.SessionTurn, error) {
	var out []session.SessionTurn
	for _, t := range f.history {
		if t.Seq > after {
			out = append(out, t)
		}
	}
	live := make(chan session.SessionTurn)
	close(live)
	return out, live, nil
}

func (f fakeTurns) Interrupt(context.Context) error {
	if f.ints != nil {
		f.ints.Add(1)
	}
	return nil
}
func (fakeTurns) Send(context.Context, string) error { return nil }

type chats struct {
	turns fakeTurns
	err   error
}

func (c chats) Chat(context.Context, session.DaemonSession) (runtime.TurnSource, error) {
	return c.turns, c.err
}

type differ struct {
	mu    sync.Mutex
	calls [][2]string
	repos []review.ReviewRepo
}

func (d *differ) GroupRepos(_ context.Context, root, key string) ([]review.ReviewRepo, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, [2]string{root, key})
	return d.repos, true, nil
}

func assistant(seq int) session.SessionTurn {
	return session.SessionTurn{Seq: seq, Role: session.RoleAssistant, At: t0, Text: "text"}
}

func toolTurn(seq int, status session.ToolStatus) session.SessionTurn {
	return session.SessionTurn{Seq: seq, Role: session.RoleTool, At: t0, Tool: &session.TurnTool{Name: "Bash", Status: status, Input: "go test"}}
}

func turnsTo(n int) []session.SessionTurn {
	var out []session.SessionTurn
	for i := 1; i <= n; i++ {
		out = append(out, assistant(i))
	}
	return out
}

func seqs(ts []session.SessionTurn) []int {
	out := make([]int, len(ts))
	for i, t := range ts {
		out[i] = t.Seq
	}
	return out
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// clock is a fake clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type sendCall struct {
	Order string
	Rt    string
	P     session.SendPayload
}

// fakeOrders records the orders of the engine.
type fakeOrders struct {
	mu       sync.Mutex
	launches []session.LaunchRequest
	orders   []runtime.Order // the order of each call
	sends    []sendCall
	stops    []session.SessionRef
	started  runtime.Started
	err      error
}

func (o *fakeOrders) Launch(_ context.Context, _ string, ord runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.launches, o.orders = append(o.launches, r), append(o.orders, ord)
	return o.started, o.err
}

func (o *fakeOrders) Send(_ context.Context, rt string, ord runtime.Order, p session.SendPayload) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sends, o.orders = append(o.sends, sendCall{ord.ID, rt, p}), append(o.orders, ord)
	return o.err
}

func (o *fakeOrders) Stop(_ context.Context, _ string, ord runtime.Order, s session.SessionRef) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stops, o.orders = append(o.stops, s), append(o.orders, ord)
	return o.err
}

type escCall struct {
	Session string
	Q       *session.RunnerQuestion
}

// fakeWatch is the Oversight of a runtime: it gives a fixed Inspection for each session.
type fakeWatch struct {
	mu    sync.Mutex
	insp  map[string]runtime.Inspection
	err   error // the error of Inspect
	esc   []escCall
	escEr error // the error of Escalate
}

func (w *fakeWatch) Inspect(_ context.Context, s session.DaemonSession) (runtime.Inspection, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.insp[s.ID], w.err
}

func (w *fakeWatch) Escalate(_ context.Context, s session.DaemonSession, q *session.RunnerQuestion) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.esc = append(w.esc, escCall{s.ID, q})
	return w.escEr
}

func (w *fakeWatch) set(id string, in runtime.Inspection) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.insp[id] = in
}

func (w *fakeWatch) calls() []escCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]escCall(nil), w.esc...)
}

type rig struct {
	e       *Engine
	store   *Store
	db      *store.DB
	book    *book
	diff    *differ
	orders  *fakeOrders
	watch   *fakeWatch
	clock   *clock
	ints    *atomic.Int32
	mu      sync.Mutex
	changes []Change
}

func (r *rig) got() []Change {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Change(nil), r.changes...)
}

func newRig(t *testing.T, history []session.SessionTurn, ss ...session.DaemonSession) *rig {
	t.Helper()
	db := testDB(t)
	r := &rig{db: db, book: newBook(ss...), diff: &differ{}, store: NewStore(db), clock: &clock{t: t0}, ints: &atomic.Int32{},
		orders: &fakeOrders{started: runtime.Started{Session: session.SessionRef{ID: "s1"}}}, watch: &fakeWatch{insp: map[string]runtime.Inspection{}}}
	r.e = NewEngine(r.store, r.book, chats{turns: fakeTurns{history: history, ints: r.ints}}, r.diff, r.orders, r.watch, func(c Change) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.changes = append(r.changes, c)
	}, r.clock.Now)
	return r
}

func live(id, key string) session.DaemonSession {
	return session.DaemonSession{ID: id, Runtime: agent.RuntimeOversire, Harness: "codex", Key: key, State: session.PhaseWorking, StateSince: t0}
}

func TestLimitedWakesNobody(t *testing.T) {
	for _, s := range []session.DaemonSession{
		{State: session.PhaseLimited},
		{State: session.PhaseLimited, Limit: &session.SessionLimit{Resume: session.LimitPlanned}},
	} {
		if got := wakeFor(s); got != WakeNone {
			t.Errorf("%+v: %s", s, got)
		}
	}
}

func TestReadGivesTheTurnsAfterTheCursorOfTheReader(t *testing.T) {
	r := newRig(t, turnsTo(6), live("s1", "work:OVERSIRE-12"))
	ctx := context.Background()
	first, err := r.e.Read(ctx, "s1", "overseer", 0)
	if err != nil || !equalInts(seqs(first.Turns), []int{1, 2, 3, 4, 5, 6}) || first.Next != 6 {
		t.Fatalf("%+v %v", first, err)
	}
	if err := r.e.Commit("s1", "overseer", 3); err != nil {
		t.Fatal(err)
	}
	got, err := r.e.Read(ctx, "s1", "overseer", 0)
	if err != nil || !equalInts(seqs(got.Turns), []int{4, 5, 6}) || got.Header.First != 4 || got.Header.Last != 6 {
		t.Fatalf("%+v %v", got, err)
	}
	if clipped, _ := r.e.Read(ctx, "s1", "overseer", 2); !equalInts(seqs(clipped.Turns), []int{4, 5}) || clipped.Next != 5 {
		t.Fatalf("limit %+v", clipped)
	}
	if empty, _ := r.e.Read(ctx, "s1", "fresh", 0); len(empty.Turns) != 6 {
		t.Fatalf("a new reader starts at 0: %+v", empty)
	}
	_ = r.e.Commit("s1", "overseer", 6)
	if none, err := r.e.Read(ctx, "s1", "overseer", 0); err != nil || none.Turns == nil || len(none.Turns) != 0 || none.Next != 6 {
		t.Fatalf("no new turns %+v %v", none, err)
	}
}

func TestReadKeepsOneCursorForEachReader(t *testing.T) {
	r := newRig(t, turnsTo(8), live("s1", "work:OVERSIRE-12"))
	ctx := context.Background()
	if err := r.e.Commit("s1", "A", 5); err != nil {
		t.Fatal(err)
	}
	if err := r.e.Commit("s1", "B", 0); err != nil {
		t.Fatal(err)
	}
	a, _ := r.e.Read(ctx, "s1", "A", 0)
	b, _ := r.e.Read(ctx, "s1", "B", 0)
	if !equalInts(seqs(a.Turns), []int{6, 7, 8}) || len(b.Turns) != 8 {
		t.Fatalf("A %v, B %v", seqs(a.Turns), seqs(b.Turns))
	}
}

func TestReadStopsTheCursorBeforeARunningTool(t *testing.T) {
	h := turnsTo(6)
	h[3] = toolTurn(4, session.ToolRunning)
	r := newRig(t, h, live("s1", "work:OVERSIRE-12"))
	got, err := r.e.Read(context.Background(), "s1", "overseer", 0)
	if err != nil || got.Next != 3 || len(got.Turns) != 6 {
		t.Fatalf("%+v %v", got, err)
	}
	h[3] = toolTurn(4, session.ToolDone)
	if got, _ = r.e.Read(context.Background(), "s1", "overseer", 0); got.Next != 6 {
		t.Fatalf("after the tool ends: %d", got.Next)
	}
}

func TestCursorSurvivesANewStore(t *testing.T) {
	r := newRig(t, turnsTo(6), live("s1", "work:OVERSIRE-12"))
	if err := r.e.Commit("s1", "overseer", 4); err != nil {
		t.Fatal(err)
	}
	again := NewEngine(NewStore(r.db), r.book, chats{turns: fakeTurns{history: turnsTo(6)}}, r.diff, r.orders, r.watch, nil, nil)
	got, err := again.Read(context.Background(), "s1", "overseer", 0)
	if err != nil || !equalInts(seqs(got.Turns), []int{5, 6}) {
		t.Fatalf("%+v %v", got, err)
	}
	rec, err := NewStore(r.db).Load("s1")
	if err != nil || rec.Cursors["overseer"] != 4 || rec.Key != "work:OVERSIRE-12" || rec.Session != "s1" {
		t.Fatalf("%+v %v", rec, err)
	}
	if empty, err := NewStore(r.db).Load("nope"); err != nil || empty.Session != "" || empty.Cursors != nil {
		t.Fatalf("missing record: %+v %v", empty, err)
	}
}

func TestResolveFindsTheSessionByKey(t *testing.T) {
	r := newRig(t, nil, live("s1", "work:OVERSIRE-12"), live("s2", "plan:OVERSIRE-12"))
	for _, ref := range []string{"s1", "OVERSIRE-12", "oversire-12"} {
		if s, err := r.e.Resolve(ref); err != nil || s.ID != "s1" {
			t.Fatalf("%s: %+v %v", ref, s, err)
		}
	}
	var e *app.Refusal
	if _, err := r.e.Resolve("OVERSIRE-99"); !errors.As(err, &e) || e.Kind != app.NotFound {
		t.Fatalf("unknown: %v", err)
	}
}

func TestResolveFindsAStoppedSessionInTheStore(t *testing.T) {
	r := newRig(t, turnsTo(3), live("s1", "work:OVERSIRE-12"))
	if _, err := r.e.Read(context.Background(), "s1", "overseer", 0); err != nil {
		t.Fatal(err)
	}
	r.book.unkey("s1")
	if s, err := r.e.Resolve("OVERSIRE-12"); err != nil || s.ID != "s1" {
		t.Fatalf("%+v %v", s, err)
	}
	// A newer worker of the same item wins.
	r.book.byID["s3"] = live("s3", "")
	if err := r.store.Save(Record{Session: "s3", Key: "work:OVERSIRE-12", UpdatedAt: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if s, err := r.e.Resolve("OVERSIRE-12"); err != nil || s.ID != "s3" {
		t.Fatalf("newest: %+v %v", s, err)
	}
}

func TestReadRefusesAnotherRuntime(t *testing.T) {
	orca := session.DaemonSession{ID: "o1", Runtime: "orca", Key: "work:OVERSIRE-12"}
	r := newRig(t, turnsTo(2), orca)
	var e *app.Refusal
	if _, err := r.e.Read(context.Background(), "o1", "overseer", 0); !errors.As(err, &e) || e.Kind != app.Conflict {
		t.Fatalf("read: %v", err)
	}
	if err := r.e.Commit("o1", "overseer", 1); !errors.As(err, &e) || e.Kind != app.Conflict {
		t.Fatalf("commit: %v", err)
	}
}

func TestReadRefusesBadInput(t *testing.T) {
	r := newRig(t, turnsTo(2), live("s1", ""))
	var e *app.Refusal
	if _, err := r.e.Read(context.Background(), "s1", "", 0); !errors.As(err, &e) || e.Kind != app.Invalid {
		t.Fatalf("no reader: %v", err)
	}
	if err := r.e.Commit("s1", "x", -1); !errors.As(err, &e) || e.Kind != app.Invalid {
		t.Fatalf("negative seq: %v", err)
	}
	if _, err := r.e.Read(context.Background(), "nope", "x", 0); !errors.As(err, &e) || e.Kind != app.NotFound {
		t.Fatalf("unknown: %v", err)
	}
	r.e.chats = chats{err: runtime.ErrNoView}
	if _, err := r.e.Read(context.Background(), "s1", "x", 0); !errors.As(err, &e) || e.Kind != app.Conflict {
		t.Fatalf("no view: %v", err)
	}
}

func TestHeaderTakesTheGroupFromTheRepo(t *testing.T) {
	s := live("s1", "work:OVERSIRE-12")
	s.Repo = groupDir
	s.Model = "gpt-5"
	s.Reason = session.ReasonPermission
	r := newRig(t, turnsTo(2), s)
	r.book.tools["s1"] = [2]string{"Bash", "npm test"}
	r.diff.repos = []review.ReviewRepo{{Name: "cli", Added: 10, Removed: 2, Files: 3}}
	got, err := r.e.Read(context.Background(), "s1", "overseer", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.diff.calls) != 1 || r.diff.calls[0] != [2]string{wsRoot, "oversire-12"} {
		t.Fatalf("calls %v", r.diff.calls)
	}
	h := got.Header
	if len(h.Repos) != 1 || h.Key != "work:OVERSIRE-12" || h.Harness != "codex" || h.Model != "gpt-5" || h.Request != "permission Bash npm test" {
		t.Fatalf("header %+v", h)
	}
	// A session outside a group asks for no diff.
	r2 := newRig(t, nil, live("s2", "work:X-1"))
	_, _ = r2.e.Read(context.Background(), "s2", "overseer", 0)
	if len(r2.diff.calls) != 0 {
		t.Fatalf("calls %v", r2.diff.calls)
	}
}

func TestHeaderGivesTheQuestionId(t *testing.T) {
	s := live("s1", "")
	s.Reason, s.Question = session.ReasonQuestion, "q-7"
	r := newRig(t, nil, s)
	got, err := r.e.Read(context.Background(), "s1", "overseer", 0)
	if err != nil || got.Header.Request != "question q-7" {
		t.Fatalf("%+v %v", got.Header, err)
	}
}
