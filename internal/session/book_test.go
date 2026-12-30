package session

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/vendors"
)

type memLog struct {
	mu     sync.Mutex
	events []vendors.ProviderEvent
}

func (m *memLog) Append(e vendors.ProviderEvent) {
	m.mu.Lock()
	m.events = append(m.events, e)
	m.mu.Unlock()
}

func (m *memLog) actions() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var s []string
	for _, e := range m.events {
		s = append(s, e.Action)
	}
	return strings.Join(s, ",")
}

var t0 = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func at(d time.Duration) time.Time { return t0.Add(d) }

func orca(id string, d time.Duration, st SessionPhase) Patch {
	return Patch{ID: id, Source: FromOrca, At: at(d), Runtime: ptr(agent.RuntimeOrca), Harness: ptr("claude"), Cwd: ptr("/src/app"), State: &st}
}

func hook(id string, d time.Duration, st SessionPhase) Patch {
	return Patch{ID: id, Source: FromHook, At: at(d), State: &st}
}

func newBook() (*Book, *memLog) {
	l := &memLog{}
	return NewBook("mini", l, func() time.Time { return t0 }), l
}

func openDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// keptBook is newBook on db, as after a start of the daemon.
func keptBook(t *testing.T, db *store.DB) (*Book, *memLog) {
	t.Helper()
	b, l := newBook()
	if err := b.Keep(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return b, l
}

func save(t *testing.T, b *Book) {
	t.Helper()
	if err := b.Save(t.Context(), true); err != nil {
		t.Fatal(err)
	}
}

func keptSession(t *testing.T, db *store.DB, id string) (s DaemonSession) {
	t.Helper()
	if found, err := db.Docs(sessionKind).Get(t.Context(), id, &s); err != nil || !found {
		t.Fatalf("no document %s: %v", id, err)
	}
	return s
}

func TestPrecedence(t *testing.T) {
	cases := []struct {
		name    string
		patches []Patch
		state   SessionPhase
		reason  SessionReason
	}{
		{"hook then lagging orca", []Patch{orca("s", 0, PhaseWorking), hook("s", time.Second, PhaseWorking), orca("s", 3*time.Second, PhaseWaiting)}, PhaseWorking, ""},
		{"orca 6 s after hook", []Patch{orca("s", 0, PhaseWorking), hook("s", time.Second, PhaseWorking), orca("s", 7*time.Second, PhaseWaiting)}, PhaseWaiting, ""},
		{"hook newer than orca", []Patch{orca("s", 0, PhaseWaiting), hook("s", time.Second, PhaseWorking)}, PhaseWorking, ""},
		{"hook older than orca", []Patch{orca("s", 2*time.Second, PhaseWaiting), hook("s", time.Second, PhaseWorking)}, PhaseWaiting, ""},
		{"monitoring from orca", []Patch{func() Patch {
			p := orca("s", 0, PhaseWorking)
			p.Reason = ptr(ReasonMonitoring)
			return p
		}()}, PhaseWorking, ReasonMonitoring},
		{"no monitoring from hook", []Patch{orca("s", 0, PhaseWorking), {ID: "s", Source: FromHook, At: at(time.Second), Reason: ptr(ReasonMonitoring)}}, PhaseWorking, ""},
		{"wire owns its session", []Patch{
			{ID: "s", Source: FromWire, At: at(0), Runtime: ptr(agent.RuntimeOversire), State: ptr(PhaseWorking)},
			hook("s", time.Second, PhaseDone),
		}, PhaseWorking, ""},
		{"done with a question", []Patch{{ID: "s", Source: FromHook, At: at(0), Runtime: ptr(agent.RuntimeCLI), State: ptr(PhaseDone), LastMessage: ptr("Fixed.\n\nShould I push?")}}, PhaseDone, ReasonQuestion},
		{"done without a question", []Patch{{ID: "s", Source: FromHook, At: at(0), Runtime: ptr(agent.RuntimeCLI), State: ptr(PhaseDone), LastMessage: ptr("Pushed.")}}, PhaseDone, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, _ := newBook()
			for _, p := range c.patches {
				b.Apply(p)
			}
			s, ok := b.Get("s")
			if !ok || s.State != c.state || s.Reason != c.reason {
				t.Fatalf("got %s/%s, want %s/%s", s.State, s.Reason, c.state, c.reason)
			}
		})
	}
}

func TestEvents(t *testing.T) {
	b, l := newBook()
	b.Apply(orca("s", 0, PhaseWorking))
	if l.actions() != "" {
		t.Fatal("sent before the window ends")
	}
	b.Flush(at(Coalesce))
	if l.actions() != "working" {
		t.Fatalf("got %q", l.actions())
	}
	e := l.events[0]
	if e.ID != "daemon-mini-s-working-"+strconv.FormatInt(t0.UnixMilli(), 10) || e.Provider != "orca" || e.Account.ID != "mini" || e.Kind != "session" ||
		e.Summary.Title != "app" || e.Summary.Actor != "claude" || !strings.Contains(string(e.Subject.Ref), `"id":"/src/app"`) {
		t.Fatalf("event %+v %s", e, e.Subject.Ref)
	}

	// The last message alone sends no event.
	b.Apply(Patch{ID: "s", Source: FromOrca, At: at(time.Second), LastMessage: ptr("hi")})
	b.Flush(at(2 * time.Second))
	if l.actions() != "working" {
		t.Fatalf("got %q", l.actions())
	}
	// Coalescing: waiting then working then done within 300 ms gives only done.
	b.Apply(orca("s", 3*time.Second, PhaseWaiting))
	b.Apply(orca("s", 3*time.Second+100*time.Millisecond, PhaseWorking))
	b.Apply(orca("s", 3*time.Second+200*time.Millisecond, PhaseDone))
	b.Flush(at(4 * time.Second))
	if l.actions() != "working,done" {
		t.Fatalf("got %q", l.actions())
	}
	// A flap back to the sent state within the window sends nothing.
	b.Apply(orca("s", 5*time.Second, PhaseWorking))
	b.Apply(orca("s", 5*time.Second+100*time.Millisecond, PhaseDone))
	b.Flush(at(6 * time.Second))
	if l.actions() != "working,done" {
		t.Fatalf("got %q", l.actions())
	}
	// A new question with the same state.
	b.Apply(Patch{ID: "s", Source: FromHook, At: at(7 * time.Second), Question: ptr("q1")})
	b.Flush(at(8 * time.Second))
	if l.actions() != "working,done,question" {
		t.Fatalf("got %q", l.actions())
	}
	// Orca no longer lists the pane.
	b.Apply(Patch{ID: "s", Source: FromOrca, At: at(9 * time.Second), End: true})
	if l.actions() != "working,done,question,removed" {
		t.Fatalf("got %q", l.actions())
	}
	if _, ok := b.Get("s"); ok {
		t.Fatal("not removed")
	}
}

func TestStableIDs(t *testing.T) {
	ids := func() string {
		b, l := newBook()
		b.Apply(orca("s", 0, PhaseWorking))
		b.Flush(at(time.Second))
		return l.events[0].ID
	}
	if a, c := ids(), ids(); a != c {
		t.Fatalf("%s != %s", a, c)
	}
}

func TestExpiry(t *testing.T) {
	b, l := newBook()
	b.Apply(orca("done", 0, PhaseDone))
	b.Apply(Patch{ID: "cli", Source: FromHook, At: at(0), Runtime: ptr(agent.RuntimeCLI), State: ptr(PhaseWorking)})
	b.Apply(Patch{ID: "cli", Source: FromHook, At: at(time.Minute), End: true})
	b.Apply(orca("live", 0, PhaseWorking))
	b.Flush(at(2 * time.Minute))

	b.Prune(at(10 * time.Minute))
	if len(b.All()) != 3 {
		t.Fatal("pruned too early")
	}
	b.Prune(at(11 * time.Minute))
	if _, ok := b.Get("cli"); ok || len(b.All()) != 2 {
		t.Fatal("cli session stays after its end")
	}
	b.Prune(at(DoneTTL))
	if _, ok := b.Get("done"); ok || len(b.All()) != 1 {
		t.Fatal("done session stays")
	}
	if !strings.HasSuffix(l.actions(), "removed,removed") {
		t.Fatalf("got %q", l.actions())
	}
}

func TestOrcaKeepsDone(t *testing.T) {
	db := openDB(t)
	b, l := keptBook(t, db)
	b.Apply(orca("s", 0, PhaseDone))
	b.Apply(orca("s", DoneTTL, PhaseDone))
	b.Prune(at(DoneTTL + time.Hour))
	if _, ok := b.Get("s"); !ok {
		t.Fatal("pruned while Orca reports it")
	}
	save(t, b)
	c := NewBook("mini", nil, func() time.Time { return at(3 * DoneTTL) })
	if err := c.Keep(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	c.Prune(at(3 * DoneTTL))
	if _, ok := c.Get("s"); !ok {
		t.Fatal("pruned at load, before the first Orca poll")
	}
	b.Prune(at(2 * DoneTTL))
	if _, ok := b.Get("s"); ok || !strings.HasSuffix(l.actions(), "removed") {
		t.Fatalf("stays after Orca stops to report it: %q", l.actions())
	}
}

func TestOrcaKeepsTheErrorText(t *testing.T) {
	b, _ := newBook()
	b.Apply(orca("s", 0, PhaseWorking))
	b.Apply(Patch{ID: "s", Source: FromHook, At: at(time.Second), State: ptr(PhaseDone), Reason: ptr(ReasonError), LastMessage: ptr("API Error")})
	old := orca("s", 2*time.Second, PhaseDone)
	old.LastMessage = ptr("The answer from before.")
	b.Apply(old)
	if s, _ := b.Get("s"); s.LastMessage != "API Error" {
		t.Fatalf("the message is %q", s.LastMessage)
	}
	b.Apply(Patch{ID: "s", Source: FromHook, At: at(3 * time.Second), State: ptr(PhaseWorking), Reason: ptr(SessionReason(""))})
	next := orca("s", 4*time.Second, PhaseWorking)
	next.LastMessage = ptr("The next answer.")
	b.Apply(next)
	if s, _ := b.Get("s"); s.LastMessage != "The next answer." {
		t.Fatalf("the message is %q", s.LastMessage)
	}
}

func TestOrder(t *testing.T) {
	b, _ := newBook()
	b.Apply(orca("a", 0, PhaseWorking))
	b.Apply(orca("b", time.Second, PhaseWorking))
	b.Apply(Patch{ID: "a", Source: FromOrca, At: at(2 * time.Second), Prompt: ptr(strings.Repeat("x", MaxSessionPrompt+5))})
	all := b.All()
	if all[0].ID != "a" || all[1].ID != "b" || len([]rune(all[0].Prompt)) != MaxSessionPrompt {
		t.Fatalf("%+v", all)
	}
}

func TestPersistence(t *testing.T) {
	db := openDB(t)
	b, _ := keptBook(t, db)
	b.Apply(orca("s", 0, PhaseWaiting))
	b.Apply(Patch{ID: "s", Source: FromOrca, At: at(time.Second), Repo: ptr("app"), Branch: ptr("main")})
	save(t, b)
	c, _ := keptBook(t, db)
	got, ok := c.Get("s")
	want, _ := b.Get("s")
	if !ok || got.State != want.State || got.Repo != "app" || !got.UpdatedAt.Equal(want.UpdatedAt) || got.Machine != "mini" {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if got.StartedAt == nil || !got.StartedAt.Equal(at(0)) {
		t.Fatalf("a restart keeps the start: %v", got.StartedAt)
	}
}

func TestOverseerSurvivesARestart(t *testing.T) {
	db := openDB(t)
	b, _ := keptBook(t, db)
	b.Apply(orca("s", 0, PhaseWorking))
	b.Apply(Patch{ID: "s", Source: FromWire, At: at(time.Second), Overseer: ptr("claude-1")})
	b.Apply(Patch{ID: "s", Source: FromOrca, At: at(2 * time.Second), Repo: ptr("app")})
	if s, _ := b.Get("s"); s.Overseer != "claude-1" {
		t.Fatalf("overseer = %q", s.Overseer)
	}
	save(t, b)
	c, _ := keptBook(t, db)
	if s, _ := c.Get("s"); s.Overseer != "claude-1" {
		t.Fatalf("after the restart: %q", s.Overseer)
	}
}

func TestRun(t *testing.T) {
	db := openDB(t)
	l := &memLog{}
	b := NewBook("mini", l, time.Now)
	if err := b.Keep(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- b.Run(ctx) }()
	b.Apply(Patch{ID: "s", Source: FromHook, Runtime: ptr(agent.RuntimeCLI), State: ptr(PhaseWorking)})
	deadline := time.Now().Add(2 * time.Second)
	for l.actions() == "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil || l.actions() != "working" {
		t.Fatalf("%v %q", err, l.actions())
	}
	if c, _ := keptBook(t, db); len(c.All()) != 1 {
		t.Fatal("not saved at stop")
	}
}

func TestSince(t *testing.T) {
	b, _ := newBook()
	p := orca("s", time.Minute, PhaseWaiting)
	p.Since = at(10 * time.Second)
	b.Apply(p)
	if s, _ := b.Get("s"); !s.StateSince.Equal(at(10 * time.Second)) {
		t.Fatalf("got %v", s.StateSince)
	}
	// The same state keeps its start. A start after At is not trusted.
	p = orca("s", 2*time.Minute, PhaseWorking)
	p.Since = at(3 * time.Minute)
	b.Apply(p)
	s, _ := b.Get("s")
	if !s.StateSince.Equal(at(2 * time.Minute)) {
		t.Fatalf("got %v", s.StateSince)
	}
	// The start is the first time that the book knows, and a new state does not move it.
	if s.StartedAt == nil || !s.StartedAt.Equal(at(10*time.Second)) {
		t.Fatalf("started %v", s.StartedAt)
	}
}

func TestByKey(t *testing.T) {
	db := openDB(t)
	b, _ := keptBook(t, db)
	b.Apply(Patch{ID: "live", Source: FromHook, At: at(0), Runtime: ptr(agent.RuntimeCLI), State: ptr(PhaseWorking), Key: ptr("enhance:K-1")})
	b.Apply(Patch{ID: "gone", Source: FromHook, At: at(0), Runtime: ptr(agent.RuntimeCLI), State: ptr(PhaseDone), Key: ptr("enhance:K-2")})
	b.Apply(Patch{ID: "gone", Source: FromHook, At: at(time.Second), End: true})
	if s, ok := b.ByKey(agent.RuntimeCLI, "enhance:K-1"); !ok || s.ID != "live" || s.Key != "enhance:K-1" {
		t.Fatalf("live: %+v %v", s, ok)
	}
	if _, ok := b.ByKey(agent.RuntimeCLI, "enhance:K-2"); ok {
		t.Fatal("an ended session keeps its key")
	}
	if _, ok := b.ByKey(agent.RuntimeCLI, "enhance:K-3"); ok {
		t.Fatal("a missing key gives a session")
	}
	save(t, b)
	c, _ := keptBook(t, db)
	if s, ok := c.ByKey(agent.RuntimeCLI, "enhance:K-1"); !ok || s.ID != "live" {
		t.Fatalf("after load: %+v %v", s, ok)
	}
}

func TestUnseenKeyedSessionExpires(t *testing.T) {
	b, _ := newBook()
	b.Apply(Patch{ID: "tab-1:leaf-1", At: at(0), Runtime: ptr(agent.RuntimeOrca), Key: ptr("enhance:K-1")})
	b.Apply(Patch{ID: "tab-2:leaf-1", At: at(0), Runtime: ptr(agent.RuntimeOrca), Key: ptr("enhance:K-2")})
	b.Apply(orca("tab-2:leaf-1", time.Second, PhaseWorking))
	if s, _ := b.Get("tab-1:leaf-1"); len(s.Sources) != 0 || s.State != PhaseStarting {
		t.Fatalf("a key patch is no source: %+v", s)
	}
	b.Prune(at(UnseenTTL))
	if _, ok := b.ByKey(agent.RuntimeOrca, "enhance:K-1"); ok {
		t.Fatal("a session that no source reported keeps its key")
	}
	if _, ok := b.ByKey(agent.RuntimeOrca, "enhance:K-2"); !ok {
		t.Fatal("a reported session lost its key")
	}
}

func TestNextDue(t *testing.T) {
	b, _ := newBook()
	if _, ok := b.nextDue(); ok {
		t.Fatal("empty book has a due time")
	}
	b.Apply(orca("a", 0, PhaseWorking))
	b.Apply(orca("b", 100*time.Millisecond, PhaseWorking))
	if d, ok := b.nextDue(); !ok || !d.Equal(at(Coalesce)) {
		t.Fatalf("got %v %v", d, ok)
	}
	b.Flush(at(time.Second))
	if _, ok := b.nextDue(); ok {
		t.Fatal("due time after the flush")
	}
	p := orca("a", 2*time.Second, PhaseWorking)
	p.LastMessage = ptr("hello")
	b.Apply(p)
	if _, ok := b.nextDue(); ok {
		t.Fatal("a message change opened a window")
	}
}

func TestRunSendsAtTheEndOfTheWindow(t *testing.T) {
	l := &memLog{}
	b := NewBook("mini", l, time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- b.Run(ctx) }()
	start := time.Now()
	b.Apply(Patch{ID: "s", Source: FromHook, Runtime: ptr(agent.RuntimeCLI), State: ptr(PhaseWorking)})
	for l.actions() == "" && time.Since(start) < 2*time.Second {
		time.Sleep(5 * time.Millisecond)
	}
	got := time.Since(start)
	cancel()
	<-done
	if got < Coalesce || got >= houseInterval-100*time.Millisecond {
		t.Fatalf("event after %v", got)
	}
}

func TestRunSavesOnTheHouseTick(t *testing.T) {
	db := openDB(t)
	b := NewBook("mini", nil, time.Now)
	if err := b.Keep(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- b.Run(ctx) }()
	b.Apply(Patch{ID: "s", Source: FromHook, Runtime: ptr(agent.RuntimeCLI), State: ptr(PhaseWorking)})
	limit := houseInterval + persistGap + time.Second
	start := time.Now()
	saved := func() bool {
		docs, err := db.Docs(sessionKind).All(t.Context())
		return err == nil && len(docs) == 1
	}
	for time.Since(start) < limit && !saved() {
		time.Sleep(20 * time.Millisecond)
	}
	// Cancel only after the check: Save at stop would hide a missing tick save.
	if !saved() {
		cancel()
		<-done
		t.Fatalf("not saved in %v", limit)
	}
	cancel()
	<-done
}

func TestApplyDoesNotBlockOnKick(t *testing.T) {
	b, _ := newBook()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			b.Apply(orca("s"+strconv.Itoa(i), 0, PhaseWorking))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Apply blocks")
	}
}

func TestRunWithConcurrentApply(t *testing.T) {
	b := NewBook("mini", &memLog{}, time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- b.Run(ctx) }()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				id := "s" + strconv.Itoa(g) + "-" + strconv.Itoa(i%10)
				st := PhaseWorking
				if i%2 == 0 {
					st = PhaseWaiting
				}
				b.Apply(Patch{ID: id, Source: FromHook, Runtime: ptr(agent.RuntimeCLI), State: &st})
				b.Get(id)
				b.All()
			}
		}()
	}
	wg.Wait()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func keyed(b *Book, id, runtime, key string) {
	p := Patch{ID: id, Source: FromHook, At: at(0), Runtime: ptr(runtime), State: ptr(PhaseWorking)}
	if key != "" {
		p.Key = ptr(key)
	}
	b.Apply(p)
}

func TestClaimSetsTheKey(t *testing.T) {
	b, _ := newBook()
	b.Apply(orca("t1:l1", 0, PhaseWorking))
	c, err := b.Claim("t1:l1", "work:A-1")
	if err != nil || !c.Changed || c.Session.Key != "work:A-1" || c.Previous != "" || len(c.Freed) != 0 {
		t.Fatalf("claim = %+v, %v", c, err)
	}
	if s, ok := b.ByKey(agent.RuntimeOrca, "work:A-1"); !ok || s.ID != "t1:l1" {
		t.Fatalf("by key = %+v %v", s, ok)
	}
}

func TestClaimMovesTheKeyOnOneRuntime(t *testing.T) {
	b, _ := newBook()
	keyed(b, "a", agent.RuntimeOrca, "work:A-1")
	keyed(b, "b", agent.RuntimeOrca, "")
	keyed(b, "w", "oversire", "work:A-1")
	c, err := b.Claim("b", "work:A-1")
	if err != nil || !c.Changed || len(c.Freed) != 1 || c.Freed[0] != "a" {
		t.Fatalf("claim = %+v, %v", c, err)
	}
	if s, _ := b.Get("a"); s.Key != "" {
		t.Fatalf("a keeps %q", s.Key)
	}
	if s, ok := b.ByKey("oversire", "work:A-1"); !ok || s.ID != "w" {
		t.Fatalf("w = %+v %v", s, ok)
	}
	if s, ok := b.ByKey(agent.RuntimeOrca, "work:A-1"); !ok || s.ID != "b" {
		t.Fatalf("b = %+v %v", s, ok)
	}
}

func TestClaimGivesThePreviousKey(t *testing.T) {
	b, _ := newBook()
	keyed(b, "s", agent.RuntimeOrca, "plan:A-1")
	c, err := b.Claim("s", "work:A-1")
	if err != nil || c.Previous != "plan:A-1" || !c.Changed {
		t.Fatalf("claim = %+v, %v", c, err)
	}
}

func TestClaimSameKeyChangesNothing(t *testing.T) {
	clock := t0
	b := NewBook("mini", &memLog{}, func() time.Time { return clock })
	keyed(b, "s", agent.RuntimeOrca, "")
	if c, err := b.Claim("s", "work:A-1"); err != nil || !c.Changed {
		t.Fatalf("first = %+v, %v", c, err)
	}
	before, _ := b.Get("s")
	clock = clock.Add(time.Minute)
	c, err := b.Claim("s", "work:A-1")
	if err != nil || c.Changed || c.Previous != "" || c.Session.Key != "work:A-1" {
		t.Fatalf("second = %+v, %v", c, err)
	}
	if after, _ := b.Get("s"); !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("UpdatedAt moved: %v to %v", before.UpdatedAt, after.UpdatedAt)
	}
}

func TestClaimUnknownOrEndedSession(t *testing.T) {
	b, _ := newBook()
	if _, err := b.Claim("nope", "work:A-1"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("unknown: %v", err)
	}
	keyed(b, "c", agent.RuntimeCLI, "")
	b.Apply(Patch{ID: "c", Source: FromHook, At: at(time.Second), End: true})
	if _, err := b.Claim("c", "work:A-1"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("ended: %v", err)
	}
}

func TestClaimLivesThroughARestart(t *testing.T) {
	db := openDB(t)
	b, _ := keptBook(t, db)
	b.Apply(orca("t1:l1", 0, PhaseWorking))
	if _, err := b.Claim("t1:l1", "work:A-1"); err != nil {
		t.Fatal(err)
	}
	save(t, b)
	c, _ := keptBook(t, db)
	if s, ok := c.ByKey(agent.RuntimeOrca, "work:A-1"); !ok || s.ID != "t1:l1" {
		t.Fatalf("after load: %+v %v", s, ok)
	}
}

func TestSetAccountOnlyExisting(t *testing.T) {
	db := openDB(t)
	b, _ := keptBook(t, db)
	if b.SetAccount("nope", "claude-0123") {
		t.Fatal("an unknown id gave true")
	}
	if _, ok := b.Get("nope"); ok || len(b.All()) != 0 {
		t.Fatal("SetAccount made an entry")
	}
	b.Apply(orca("s", 0, PhaseWorking))
	save(t, b)
	if !b.SetAccount("s", "claude-0123") {
		t.Fatal("a known id gave false")
	}
	if got, _ := b.Get("s"); got.Account != "claude-0123" {
		t.Fatalf("account %q", got.Account)
	}
	save(t, b)
	if doc := keptSession(t, db, "s"); doc.Account != "claude-0123" {
		t.Fatalf("the document has no account: %+v", doc)
	}
	if b.SetAccount("s", "claude-0123") {
		t.Fatal("the same account gave true")
	}
}

func TestSetAccountSendsNoEvent(t *testing.T) {
	b, l := newBook()
	b.Apply(orca("s", 0, PhaseWorking))
	b.Flush(at(time.Minute))
	calls := 0
	b.OnSend(func(DaemonSession, string, time.Time) { calls++ })
	before := l.actions()
	b.SetAccount("s", "claude-0123")
	b.Flush(at(2 * time.Minute))
	if calls != 0 || l.actions() != before {
		t.Fatalf("calls %d, events %q, before %q", calls, l.actions(), before)
	}
}

func TestUpdateAutoCounts(t *testing.T) {
	db := openDB(t)
	b, l := keptBook(t, db)
	if b.UpdateAuto("nope", func(*SessionAuto) { t.Fatal("f ran for an unknown id") }) {
		t.Fatal("an unknown id gave true")
	}
	if len(b.All()) != 0 {
		t.Fatal("UpdateAuto made an entry")
	}
	b.Apply(orca("s", 0, PhaseWorking))
	b.Flush(at(time.Minute))
	var actions []string
	b.OnSend(func(_ DaemonSession, action string, _ time.Time) { actions = append(actions, action) })
	before := l.actions()
	if !b.UpdateAuto("s", func(a *SessionAuto) { a.Allowed++ }) {
		t.Fatal("a known id gave false")
	}
	got, _ := b.Get("s")
	if got.Auto == nil || !got.Auto.KeepGoing || got.Auto.Allowed != 1 {
		t.Fatalf("auto %+v", got.Auto)
	}
	if len(actions) != 1 || actions[0] != ActionAuto || !strings.HasPrefix(l.actions(), before) || !strings.HasSuffix(l.actions(), ActionAuto) {
		t.Fatalf("actions %v, events %q", actions, l.actions())
	}
	b.UpdateAuto("s", func(a *SessionAuto) { a.KeepGoing, a.Answered, a.InRow = false, 2, 1 })
	got, _ = b.Get("s")
	if *got.Auto != (SessionAuto{KeepGoing: false, Allowed: 1, Answered: 2, InRow: 1}) {
		t.Fatalf("auto %+v", got.Auto)
	}
	// A change that sets the same values sends nothing.
	b.UpdateAuto("s", func(a *SessionAuto) { a.Allowed = 1 })
	if len(actions) != 2 {
		t.Fatalf("actions %v", actions)
	}
	save(t, b)
	if doc := keptSession(t, db, "s"); doc.Auto == nil {
		t.Fatalf("the document has no auto: %+v", doc)
	}
}

func TestCopySessionCopiesAuto(t *testing.T) {
	b, _ := newBook()
	b.Apply(orca("s", 0, PhaseWorking))
	b.UpdateAuto("s", func(a *SessionAuto) { a.Allowed = 3 })
	got, _ := b.Get("s")
	got.Auto.Allowed = 99
	if again, _ := b.Get("s"); again.Auto.Allowed != 3 {
		t.Fatalf("the caller changed the book: %+v", again.Auto)
	}
	all := b.All()
	all[0].Auto.Allowed = 98
	if again, _ := b.Get("s"); again.Auto.Allowed != 3 {
		t.Fatalf("All shares Auto: %+v", again.Auto)
	}
}

func TestBookByHarness(t *testing.T) {
	b, _ := newBook()
	st := PhaseWorking
	b.Apply(Patch{ID: "old", Source: FromHook, At: at(0), HarnessSession: ptr("h1"), State: &st})
	b.Apply(Patch{ID: "new", Source: FromHook, At: at(time.Minute), HarnessSession: ptr("h1"), State: &st})
	b.Apply(Patch{ID: "other", Source: FromHook, At: at(time.Hour), HarnessSession: ptr("h2"), State: &st})
	if s, ok := b.ByHarness("h1"); !ok || s.ID != "new" {
		t.Fatal(s.ID, ok)
	}
	if _, ok := b.ByHarness("h3"); ok {
		t.Fatal("unknown session found")
	}
	if _, ok := b.ByHarness(""); ok {
		t.Fatal("empty id found")
	}
}

func TestBookSetHarnessSession(t *testing.T) {
	db := openDB(t)
	b, l := keptBook(t, db)
	b.Apply(orca("s", 0, PhaseWorking))
	b.Flush(at(Coalesce))
	before := len(l.events)
	if b.SetHarnessSession("unknown", "h1") {
		t.Fatal("unknown id linked")
	}
	if b.SetHarnessSession("s", "") {
		t.Fatal("empty harness session set")
	}
	if !b.SetHarnessSession("s", "h1") {
		t.Fatal("empty harness session not set")
	}
	if b.SetHarnessSession("s", "h2") {
		t.Fatal("set harness session changed")
	}
	if len(l.events) != before {
		t.Fatal("a link sent an event")
	}
	save(t, b)
	c, _ := keptBook(t, db)
	if s, ok := c.Get("s"); !ok || s.HarnessSession != "h1" {
		t.Fatalf("link after load: %+v %v", s, ok)
	}
}

func TestBookUnlinked(t *testing.T) {
	b, _ := newBook()
	st := PhaseWorking
	put := func(id, harness, runtime string, d time.Duration, hs string) {
		p := Patch{ID: id, Source: FromOrca, At: at(d), Runtime: &runtime, Harness: &harness, State: &st}
		if hs != "" {
			p.HarnessSession = ptr(hs)
		}
		b.Apply(p)
	}
	put("omp-close", "omp", agent.RuntimeOrca, time.Hour+10*time.Second, "")
	put("omp-far", "omp", agent.RuntimeOrca, time.Hour+3*time.Minute, "")
	put("omp-linked", "omp", agent.RuntimeOrca, time.Hour, "h1")
	put("omp-oversire", "omp", agent.RuntimeOversire, time.Hour, "")
	put("claude", "claude", agent.RuntimeOrca, time.Hour, "")
	put("oc2", "opencode2", agent.RuntimeOrca, time.Hour-20*time.Second, "")
	put("nil-start", "omp", agent.RuntimeOrca, time.Hour, "")
	b.mu.Lock()
	b.byID["nil-start"].s.StartedAt = nil
	b.mu.Unlock()

	got := b.Unlinked("omp", at(time.Hour), 2*time.Minute)
	if len(got) != 1 || got[0].ID != "omp-close" {
		t.Fatalf("ego: %+v", got)
	}
	for _, h := range []string{"opencode", "opencode2"} {
		got = b.Unlinked(h, at(time.Hour), 2*time.Minute)
		if len(got) != 1 || got[0].ID != "oc2" {
			t.Fatalf("opencode (%s): %+v", h, got)
		}
	}
}

func TestOrcaByHarness(t *testing.T) {
	b, _ := newBook()
	st := PhaseWorking
	b.Apply(Patch{ID: "p1", Source: FromOrca, At: at(0), Runtime: ptr(agent.RuntimeOrca), Harness: ptr("opencode"), HarnessSession: ptr("S1"), State: &st})
	b.Apply(Patch{ID: "cli:S1", Source: FromHook, At: at(time.Minute), Runtime: ptr(agent.RuntimeCLI), Harness: ptr("opencode"), HarnessSession: ptr("S1"), State: &st})
	got, ok := b.OrcaByHarness("S1")
	if !ok || got.ID != "p1" || got.Runtime != agent.RuntimeOrca {
		t.Fatalf("%+v %v", got, ok)
	}
	if _, ok := b.OrcaByHarness(""); ok {
		t.Fatal("empty id found")
	}
	if _, ok := b.OrcaByHarness("S2"); ok {
		t.Fatal("unknown id found")
	}
}

func TestTakeHarnessSessionMovesTheID(t *testing.T) {
	b, l := newBook()
	st := PhaseWorking
	b.Apply(Patch{ID: "P2", Source: FromOrca, At: at(0), Runtime: ptr(agent.RuntimeOrca), Harness: ptr("opencode"), HarnessSession: ptr("S1"), State: &st})
	b.Apply(Patch{ID: "P1", Source: FromOrca, At: at(0), Runtime: ptr(agent.RuntimeOrca), Harness: ptr("opencode"), State: &st})
	b.Apply(Patch{ID: "cli:S1", Source: FromHook, At: at(0), Runtime: ptr(agent.RuntimeCLI), Harness: ptr("opencode"), HarnessSession: ptr("S1"), State: &st})
	b.Flush(at(Coalesce))
	before := len(l.events)
	cleared := b.TakeHarnessSession("P1", "S1")
	if !slices.Equal(cleared, []string{"P2"}) {
		t.Fatalf("cleared %v", cleared)
	}
	if s, _ := b.Get("P1"); s.HarnessSession != "S1" {
		t.Fatalf("P1 %+v", s)
	}
	if s, _ := b.Get("P2"); s.HarnessSession != "" {
		t.Fatalf("P2 %+v", s)
	}
	if s, _ := b.Get("cli:S1"); s.HarnessSession != "S1" {
		t.Fatalf("cli %+v", s)
	}
	if len(l.events) != before {
		t.Fatal("TakeHarnessSession sent an event")
	}
	if got := b.TakeHarnessSession("unknown", "S1"); got != nil {
		t.Fatalf("unknown: %v", got)
	}
	if got := b.TakeHarnessSession("P1", ""); got != nil {
		t.Fatalf("empty: %v", got)
	}
}

func TestClearHookHarnessSessions(t *testing.T) {
	b, _ := newBook()
	st := PhaseWorking
	put := func(id, runtime, harness, hs, source string) {
		t.Helper()
		p := Patch{ID: id, Source: PatchSource(source), At: at(0), Runtime: ptr(runtime), Harness: ptr(harness), State: &st}
		if hs != "" {
			p.HarnessSession = ptr(hs)
		}
		b.Apply(p)
	}
	put("A", agent.RuntimeOrca, "opencode", "S1", string(FromHook))
	b.Apply(Patch{ID: "A", Source: FromOrca, At: at(time.Second)})
	put("B", agent.RuntimeOrca, "opencode2", "S2", string(FromOrca))
	put("C", agent.RuntimeOrca, "claude", "S4", string(FromHook))
	put("cli:S3", agent.RuntimeCLI, "opencode", "S3", string(FromHook))
	cleared := b.ClearHookHarnessSessions()
	if !slices.Equal(cleared, []string{"A"}) {
		t.Fatalf("cleared %v", cleared)
	}
	if s, _ := b.Get("A"); s.HarnessSession != "" || !slices.Equal(s.Sources, []string{"hook", "orca"}) {
		t.Fatalf("A %+v", s)
	}
	if s, _ := b.Get("B"); s.HarnessSession != "S2" {
		t.Fatalf("B %+v", s)
	}
	if s, _ := b.Get("C"); s.HarnessSession != "S4" {
		t.Fatalf("C %+v", s)
	}
	if s, _ := b.Get("cli:S3"); s.HarnessSession != "S3" {
		t.Fatalf("cli:S3 %+v", s)
	}
}

// TestEnded: after SessionEnd of a cli session, Ended is true while the book keeps the entry,
// and a watcher gets the id. A running session is not ended. An unknown id is ended.
func TestEnded(t *testing.T) {
	b, _ := newBook()
	if !b.Ended("nope") {
		t.Error("an unknown id is not ended")
	}
	c, cancel := b.Watch()
	defer cancel()
	b.Apply(hook("cli:s1", 0, PhaseDone))
	<-c
	if b.Ended("cli:s1") {
		t.Error("a session that runs is ended")
	}
	b.Apply(Patch{ID: "cli:s1", Source: FromHook, At: at(time.Second), End: true})
	if !b.Ended("cli:s1") {
		t.Error("a session after its SessionEnd is not ended")
	}
	if _, ok := b.Get("cli:s1"); !ok {
		t.Error("the entry of a cli session must stay after its end")
	}
	if got := <-c; got != "cli:s1" {
		t.Errorf("the watcher got %q", got)
	}
}
