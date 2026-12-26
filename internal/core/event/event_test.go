package event_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
)

type note struct {
	kind string
	Text string `json:"text,omitempty"`
}

func (n note) Kind() string { return n.kind }

// raw is a payload as it comes: an object, null or another value.
type raw string

func (raw) Kind() string                   { return "turn.ended" }
func (r raw) MarshalJSON() ([]byte, error) { return []byte(r), nil }

var turn = note{kind: "turn.ended"}

func openAt(t *testing.T, path string) (*store.DB, *event.Log) {
	t.Helper()
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	log, err := event.New(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return db, log
}

func open(t *testing.T) (*store.DB, *event.Log) {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "core.db"))
}

func emit(ctx context.Context, t *testing.T, db *store.DB, k event.Kind, subjects ...event.Subject) {
	t.Helper()
	err := db.Tx(ctx, func(tx *store.Tx) error {
		for _, s := range subjects {
			if err := event.Emit(tx, k, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func all(t *testing.T, log *event.Log) []event.Row {
	t.Helper()
	p, err := log.Page(context.Background(), event.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return p.Rows
}

func ids(rows []event.Row) string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return strings.Join(out, " ")
}

func TestEmit(t *testing.T) {
	trace := obs.NewTrace()
	full := event.WithActor(obs.WithTrace(context.Background(), trace),
		event.Actor{Type: "human", Name: "a@b.c", OnBehalf: "c@d.e", Via: "web", Machine: "mini"})
	at := time.Date(2026, 1, 2, 3, 4, 5, 6_700_000, time.FixedZone("x", 3600))
	long := strings.Repeat("é", 300)
	cases := []struct {
		name  string
		ctx   context.Context //nolint:containedctx // one case of the table
		kind  event.Kind
		s     event.Subject
		fails error
		want  func(r event.Row) bool
	}{
		{name: "from the context", ctx: event.WithCause(full, "t:cause", 2), kind: note{kind: "turn.ended", Text: "<a&b>"},
			s: event.Subject{ID: "t:1", At: at, Item: "x-2", Parent: "x-1", Project: "oversire", Repo: "o/cli", Provider: "plane",
				Session: "work:X-2", Corr: "c", Summary: " two\n words ", Private: true},
			want: func(r event.Row) bool {
				return r.Trace == trace && r.Actor == event.Actor{Type: "human", Name: "a@b.c", OnBehalf: "c@d.e", Via: "web"} &&
					r.Machine == "mini" && r.Cause == "t:cause" && r.Depth == 3 && r.At.Equal(at.Truncate(time.Millisecond)) &&
					r.Item == "X-2" && r.Parent == "X-1" && r.Summary == "two words" && r.Private && r.Kind == "turn.ended" &&
					r.Project == "oversire" && r.Repo == "o/cli" && r.Provider == "plane" && r.Session == "work:X-2" && r.Corr == "c" &&
					string(r.Payload) == `{"text":"<a&b>"}`
			}},
		{name: "defaults", kind: turn, s: event.Subject{Item: "X-1", Parent: "x-1"}, want: func(r event.Row) bool {
			return strings.HasPrefix(r.ID, "daemon:") && len(r.ID) == 39 && time.Since(r.At) < time.Minute && r.Parent == "" &&
				r.Actor == event.Actor{Type: "system", Name: "oversire", Via: "daemon"} && r.Depth == 0 && r.Trace == "" &&
				string(r.Payload) == "{}"
		}},
		{name: "the parent of the links", kind: turn, s: event.Subject{Item: "X-9"},
			want: func(r event.Row) bool { return r.Parent == "X-8" }},
		{name: "the limits", kind: raw(`{"a":"` + strings.Repeat("x", 4096) + `"}`), s: event.Subject{Summary: long},
			want: func(r event.Row) bool { return len([]rune(r.Summary)) == 200 && string(r.Payload) == "{}" }},
		{name: "no payload", kind: raw("null"), want: func(r event.Row) bool { return r.Payload == nil }},
		{name: "the last cause", ctx: event.WithCause(context.Background(), "t:c", 15), kind: turn,
			want: func(r event.Row) bool { return r.Depth == 16 }},
		{name: "too many causes", ctx: event.WithCause(context.Background(), "t:c", 16), kind: turn, fails: event.ErrTooDeep},
		{name: "bad id", kind: turn, s: event.Subject{ID: "nosource"}, fails: event.ErrBadEvent},
		{name: "bad kind", kind: note{kind: "Turn"}, fails: event.ErrBadEvent},
		{name: "bad actor type", ctx: event.WithActor(context.Background(), event.Actor{Type: "robot", Name: "r", Via: "cli"}),
			kind: turn, fails: event.ErrBadEvent},
		{name: "no via", ctx: event.WithActor(context.Background(), event.Actor{Type: "human", Name: "r"}),
			kind: turn, fails: event.ErrBadEvent},
		{name: "payload is not an object", kind: raw(`[1]`), fails: event.ErrBadEvent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db, log := open(t)
			if _, _, err := log.SetLinks(context.Background(), []event.Link{{Item: "X-9", Parent: "X-8"}}); err != nil {
				t.Fatal(err)
			}
			ctx := c.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			err := db.Tx(ctx, func(tx *store.Tx) error { return event.Emit(tx, c.kind, c.s) })
			if !errors.Is(err, c.fails) {
				t.Fatalf("err %v", err)
			}
			rows := all(t, log)
			if c.fails != nil {
				if len(rows) != 0 {
					t.Fatalf("rows %+v", rows)
				}
				return
			}
			if len(rows) != 1 || !c.want(rows[0]) || rows[0].SeenAt.IsZero() {
				t.Fatalf("row %+v %s", rows, rows[0].Payload)
			}
		})
	}

	t.Run("a repeat id", func(t *testing.T) {
		t.Parallel()
		db, log := open(t)
		var first, again int64
		err := db.Tx(context.Background(), func(tx *store.Tx) (err error) {
			if first, err = event.EmitNew(tx, turn, event.Subject{ID: "t:1"}); err != nil {
				return err
			}
			again, err = event.EmitNew(tx, turn, event.Subject{ID: "t:1", Summary: "other"})
			return err
		})
		if err != nil || first != 1 || again != 0 || len(all(t, log)) != 1 {
			t.Fatalf("%d %d %v", first, again, err)
		}
	})

	t.Run("rows with their own context", func(t *testing.T) {
		t.Parallel()
		db, log := open(t)
		err := db.Tx(full, func(tx *store.Tx) error {
			return event.Emit(tx.With(obs.WithTrace(tx.Context(), "")), turn, event.Subject{})
		})
		if rows := all(t, log); err != nil || rows[0].Trace != "" || rows[0].Actor.Type != "human" {
			t.Fatalf("%+v %v", rows, err)
		}
	})

	t.Run("rollback", func(t *testing.T) {
		t.Parallel()
		db, log := open(t)
		calls := 0
		log.OnRows(func([]event.Row) { calls++ })
		boom := errors.New("boom")
		err := db.Tx(context.Background(), func(tx *store.Tx) error {
			if err := event.Emit(tx, turn, event.Subject{}); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) || calls != 0 || len(all(t, log)) != 0 {
			t.Fatalf("%v, %d calls", err, calls)
		}
	})
}

func TestNormalize(t *testing.T) {
	t.Parallel()
	draft := func() event.Draft {
		return event.Draft{ID: "hook:b", At: time.Now(), Kind: "turn.ended", Item: "X-1", ActorType: event.ActorAgent,
			Actor: "claude/opus-5-5", Via: "hook", Summary: "turn.ended X-1", Payload: json.RawMessage(`{"turn":1}`)}
	}
	d := draft()
	d.Summary = strings.Repeat("é", 300)
	d.Payload = json.RawMessage(`{"a":"` + strings.Repeat("x", event.MaxPayload) + `"}`)
	n, err := event.Normalize(d)
	if err != nil || len([]rune(n.Summary)) != event.MaxSummary || string(n.Payload) != "{}" {
		t.Fatalf("%d %s %v", len([]rune(n.Summary)), n.Payload, err)
	}
	for _, bad := range []func(*event.Draft){
		func(d *event.Draft) { d.ID = "nosource" },
		func(d *event.Draft) { d.Kind = "Turn" },
		func(d *event.Draft) { d.ActorType = "robot" },
		func(d *event.Draft) { d.Via = "" },
	} {
		d := draft()
		bad(&d)
		if _, err := event.Normalize(d); err == nil {
			t.Fatalf("no error for %+v", d)
		}
	}
}

func TestOnRows(t *testing.T) {
	db, log := open(t)
	emit(context.Background(), t, db, turn, event.Subject{ID: "t:old"})
	var mu sync.Mutex
	var seqs []int64
	echoed := false
	log.OnRows(func(rows []event.Row) {
		mu.Lock()
		for _, r := range rows {
			seqs = append(seqs, r.Seq)
		}
		first := !echoed
		echoed = true
		mu.Unlock()
		if first { // a function writes an event itself
			if err := db.Tx(context.Background(), func(tx *store.Tx) error { return event.Emit(tx, turn, event.Subject{}) }); err != nil {
				t.Error(err)
			}
		}
	})
	cancel := log.OnRows(func([]event.Row) { t.Error("a cancelled function ran") })
	cancel()

	const writers, each = 8, 25
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range each {
				if err := db.Tx(context.Background(), func(tx *store.Tx) error { return event.Emit(tx, turn, event.Subject{}) }); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	// Each writer delivers before its Tx returns, or leaves its rows to the writer that delivers.
	mu.Lock()
	got := slices.Clone(seqs)
	mu.Unlock()
	want := make([]int64, writers*each+1)
	for i := range want {
		want[i] = int64(i) + 2 // the old row is seq 1
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%d rows: %v", len(got), got)
	}

	// A panic of a function does not stop the next deliveries.
	stop := log.OnRows(func([]event.Row) { panic("boom") })
	func() {
		defer func() { _ = recover() }()
		emit(context.Background(), t, db, turn, event.Subject{})
	}()
	stop()
	emit(context.Background(), t, db, turn, event.Subject{})
	mu.Lock()
	defer mu.Unlock()
	if last := seqs[len(seqs)-1]; last != writers*each+4 {
		t.Fatalf("last %d", last)
	}
}

func TestEpoch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "core.db")
	db, log := openAt(t, path)
	epoch := log.Epoch()
	if len(epoch) != 16 {
		t.Fatalf("epoch %q", epoch)
	}
	backup := filepath.Join(dir, "backup.db")
	if err := db.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, again := openAt(t, path); again.Epoch() != epoch {
		t.Fatalf("after a restart: %q", again.Epoch())
	}
	copied, log2 := openAt(t, backup)
	if log2.Epoch() != epoch {
		t.Fatalf("copy: %q", log2.Epoch())
	}
	if err := event.NewEpoch(ctx, copied); err != nil {
		t.Fatal(err)
	}
	if _, log3 := openAt(t, backup); log3.Epoch() == epoch || len(log3.Epoch()) != 16 {
		t.Fatalf("new epoch: %q", log3.Epoch())
	}
}

func payloadOf(t *testing.T, r event.Row) string {
	t.Helper()
	b, err := json.Marshal(r.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
