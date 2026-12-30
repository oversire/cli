package event_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
)

// handled keeps the calls of a consumer: the id of each row, with a mark for a failed try.
type handled struct {
	mu    sync.Mutex
	calls []string
	flaky int // the tries of t:flaky that fail
	ctxOK bool
}

func (h *handled) handle(ctx context.Context, tx *store.Tx, r event.Row) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	cause, depth := event.Cause(ctx)
	h.ctxOK = cause == r.ID && depth == r.Depth && (r.Trace == "" || obs.Trace(ctx) == r.Trace) && ctx == tx.Context()
	// The change of the handler is in the transaction of the cursor.
	if err := event.Emit(tx, note{kind: "work.done"}, event.Subject{ID: "done:" + strings.TrimPrefix(r.ID, "t:")}); err != nil {
		return err
	}
	switch {
	case r.ID == "t:broken":
		h.calls = append(h.calls, "broken!")
		return errors.New("broken")
	case r.ID == "t:panic" && h.flaky > 0:
		h.flaky--
		h.calls = append(h.calls, "panic!")
		panic("boom")
	}
	h.calls = append(h.calls, r.ID)
	return nil
}

func (h *handled) take() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := strings.Join(h.calls, " ")
	h.calls = nil
	return out
}

func TestConsume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.db")
	synctest.Test(t, func(t *testing.T) {
		var logs syncBuffer
		base := obs.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		h := &handled{flaky: 2}
		c := event.Consumer{Name: "c", Kinds: []string{"ticket.*"}, MaxAge: time.Hour, Handle: h.handle}
		// SQLite can sleep some microseconds for a lock. Wait takes a consumer in that sleep as idle.
		settle := func() {
			synctest.Wait()
			time.Sleep(time.Millisecond)
			synctest.Wait()
		}
		start := func(log *event.Log) (stop func()) {
			ctx, cancel := context.WithCancel(base)
			done := make(chan error)
			go func() { done <- log.Consume(ctx, c) }()
			settle()
			return func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
		}
		ticket := note{kind: "ticket.made"}
		expect := func(after time.Duration, want string) {
			t.Helper()
			time.Sleep(after)
			settle()
			if got := h.take(); got != want {
				t.Fatalf("after %s: calls %q, want %q", after, got, want)
			}
		}

		db, log := openAt(t, path)
		emit(context.Background(), t, db, ticket, event.Subject{ID: "t:history"})
		stop := start(log)
		trace := obs.NewTrace()
		emit(obs.WithTrace(context.Background(), trace), t, db, ticket, event.Subject{ID: "t:panic"}, event.Subject{ID: "t:broken"},
			event.Subject{ID: "t:old", At: time.Now().Add(-2 * time.Hour)}, event.Subject{ID: "t:1"})
		emit(context.Background(), t, db, turn, event.Subject{ID: "t:other"})
		expect(0, "panic! broken! t:1")
		if !h.ctxOK {
			t.Fatal("the context of the handler is not the context of the row")
		}
		expect(9*time.Second, "")
		expect(time.Second, "panic! broken!")
		expect(time.Minute, "t:panic broken!")
		expect(5*time.Minute, "broken!")

		// The cursor and the failed rows stay over a restart.
		stop()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db, log = openAt(t, path)
		stop = start(log)
		defer stop()
		expect(29*time.Minute, "")
		expect(time.Minute, "broken!")
		expect(24*time.Hour, "")
		if n := strings.Count(logs.String(), "level=ERROR msg=consumer"); n != 1 {
			t.Fatalf("%d error lines:\n%s", n, logs.String())
		}

		var done []string
		for _, r := range all(t, log) {
			if r.Kind != "work.done" {
				continue
			}
			done = append(done, r.ID)
			if r.ID == "done:1" && (r.Cause != "t:1" || r.Depth != 1 || r.Trace != trace) {
				t.Errorf("row of the handler: %+v", r)
			}
		}
		// A failed try leaves no change.
		if got := strings.Join(done, " "); got != "done:1 done:panic" {
			t.Fatalf("changes %q", got)
		}
		// A row that is too old when its retry is due is dropped.
		emit(context.Background(), t, db, ticket, event.Subject{ID: "t:broken2"}, event.Subject{ID: "t:2"})
		expect(0, "t:broken2 t:2")
	})
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// next gives the next frame of ch.
func next(t *testing.T, ch <-chan event.Frame) event.Frame {
	t.Helper()
	select {
	case f, ok := <-ch:
		if !ok {
			t.Fatal("the channel is closed")
		}
		return f
	case <-time.After(30 * time.Second):
		t.Fatal("no frame")
	}
	return event.Frame{}
}

// frames reads up to the frame live and gives the frames in short form.
func frames(t *testing.T, ch <-chan event.Frame) string {
	t.Helper()
	var out []string
	for {
		f := next(t, ch)
		if f.Type == event.FrameEvent {
			out = append(out, f.Row.ID)
			continue
		}
		out = append(out, fmt.Sprintf("%s:%d", f.Type, f.Seq))
		if f.Type == event.FrameLive {
			return strings.Join(out, " ")
		}
	}
}

func TestSubscribe(t *testing.T) {
	ctx := context.Background()
	db, log := open(t)
	emit(ctx, t, db, note{kind: "ticket.made"}, event.Subject{ID: "t:1", Item: "X-1", Project: "OverSire"})
	emit(ctx, t, db, note{kind: "ticket.moved"}, event.Subject{ID: "t:2", Item: "X-2", Parent: "X-1", Machine: "mini"})
	emit(ctx, t, db, turn, event.Subject{ID: "t:3", Session: "s1"})

	subscribe := func(after int64, topics ...string) <-chan event.Frame {
		t.Helper()
		sctx, cancel := context.WithCancel(ctx)
		t.Cleanup(cancel)
		ch, err := log.Subscribe(sctx, topics, after)
		if err != nil {
			t.Fatal(err)
		}
		return ch
	}
	cases := []struct {
		after  int64
		topics []string
		want   string
	}{
		{topics: []string{"item/x-1"}, want: "t:1 t:2 live:3"},
		{topics: []string{"session/s1"}, want: "t:3 live:3"},
		{topics: []string{"project/oversire"}, want: "t:1 live:3"},
		{topics: []string{"machine/mini"}, want: "t:2 live:3"},
		{topics: []string{"kind/ticket.made"}, want: "t:1 live:3"},
		{topics: []string{"kind/ticket.*"}, want: "t:1 t:2 live:3"},
		{topics: []string{"kind/*"}, want: "t:1 t:2 t:3 live:3"},
		{topics: []string{"session/s1", "machine/mini"}, want: "t:2 t:3 live:3"},
		{after: 1, topics: []string{"kind/*"}, want: "t:2 t:3 live:3"},
		{after: 9, topics: []string{"kind/*"}, want: "gap:3 live:3"},
	}
	for _, c := range cases {
		if got := frames(t, subscribe(c.after, c.topics...)); got != c.want {
			t.Errorf("%v after %d: %q, want %q", c.topics, c.after, got, c.want)
		}
	}
	for _, bad := range [][]string{nil, {""}, {"item/"}, {"item/no key"}, {"session/"}, {"session"}, {"project/"}, {"machine/"},
		{"kind/Turn"}, {"kind/turn"}, {"kind/*.ended"}, {"other/x"}, {"kind/*", "nonsense"}} {
		if _, err := log.Subscribe(ctx, bad, 0); err == nil {
			t.Errorf("%q has no error", bad)
		}
	}

	// many adds n rows with one statement, because the race detector makes each Emit slow.
	many := func(from, n int) {
		t.Helper()
		err := db.Tx(ctx, func(tx *store.Tx) error {
			tx.Touch("event")
			_, err := tx.ExecContext(tx.Context(), `WITH RECURSIVE n(i) AS (SELECT ? UNION ALL SELECT i + 1 FROM n WHERE i < ?)
				INSERT INTO events (id, at, seen_at, kind, actor_type, actor, via, summary)
				SELECT 'm:' || i, 0, 0, 'turn.ended', 'system', 'oversire', 'daemon', '' FROM n`, from, from+n-1)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// New rows come after live. The end of ctx closes the channel.
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	slow, err := log.Subscribe(sctx, []string{"kind/*"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := frames(t, slow); got != "live:3" {
		t.Fatalf("at the head: %q", got)
	}
	// A reader that does not read loses nothing while it is at most MaxBehind rows behind.
	const half = event.MaxBehind / 2
	many(0, half)
	many(half, half)
	for i := range event.MaxBehind {
		if f := next(t, slow); f.Type != event.FrameEvent || f.Row.ID != fmt.Sprintf("m:%d", i) || f.Seq != int64(i)+4 {
			t.Fatalf("row %d: %+v", i, f)
		}
	}
	head := int64(event.MaxBehind + 3)
	if got := frames(t, subscribe(3, "session/s1")); got != fmt.Sprintf("live:%d", head) {
		t.Fatalf("5000 behind: %q", got)
	}
	// One row more, of all topics, is a gap.
	if got := frames(t, subscribe(2, "session/s1")); got != fmt.Sprintf("gap:%d live:%d", head, head) {
		t.Fatalf("5001 behind: %q", got)
	}

	// A reader that falls too far behind after live gets a gap, and continues at the head.
	many(10_000, 1)
	if f := next(t, slow); f.Row == nil || f.Row.ID != "m:10000" {
		t.Fatalf("after the wait: %+v", f)
	}
	many(20_000, event.MaxBehind+batch+1)
	head += 1 + event.MaxBehind + batch + 1
	sent := 0
	for {
		f := next(t, slow)
		if f.Type == event.FrameGap {
			if f.Seq != head {
				t.Fatalf("gap at %d, want %d", f.Seq, head)
			}
			break
		}
		sent++
	}
	if sent > batch {
		t.Fatalf("%d rows before the gap", sent)
	}
	if f := next(t, slow); f.Type != event.FrameLive || f.Seq != head {
		t.Fatalf("after the gap: %+v", f)
	}
	cancel()
	select {
	case _, ok := <-slow:
		if ok {
			t.Fatal("a frame after the end")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the channel stays open")
	}

	// A row of no topic moves the place of the reader.
	other := subscribe(head, "session/s1")
	if got := frames(t, other); got != fmt.Sprintf("live:%d", head) {
		t.Fatalf("at the head: %q", got)
	}
	emit(ctx, t, db, note{kind: "ticket.made"}, event.Subject{ID: "t:4", Item: "X-4"})
	if f := next(t, other); f.Type != event.FrameLive || f.Seq != head+1 {
		t.Fatalf("after a row of no topic: %+v", f)
	}
}

// batch is the most rows that a subscription holds in memory.
const batch = 200

func TestUnread(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, log := open(t)
		defer db.Close()
		ctx := t.Context()
		const wait = time.Minute
		read := func() (string, func() error) {
			t.Helper()
			rows, done, err := log.Unread(ctx, "reader", []string{"turn.ended"}, time.Time{}, time.Now().Add(-wait))
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, r := range rows {
				ids = append(ids, r.ID)
			}
			return strings.Join(ids, " "), done
		}
		emit(ctx, t, db, turn, event.Subject{ID: "t:before"})
		read() // a new cursor starts at the head
		emit(ctx, t, db, turn, event.Subject{ID: "t:1"})
		time.Sleep(wait / 2)
		emit(ctx, t, db, turn, event.Subject{ID: "t:2"})
		time.Sleep(wait / 2)
		// The second row is too new. done does not move the cursor past it.
		for _, want := range []string{"t:1", "", "t:2", ""} {
			got, done := read()
			if err := done(); got != want || err != nil {
				t.Fatalf("got %q, want %q, err %v", got, want, err)
			}
			if got == "" {
				time.Sleep(wait / 2)
			}
		}
	})
}
