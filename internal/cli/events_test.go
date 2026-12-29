package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	webserver "github.com/oversire/cli/internal/server"
)

func eventRow(seq int64, kind, item, actor, summary string) event.Record {
	return event.Record{Seq: seq, EventDraft: event.Draft{ID: "t:" + kind, At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Kind: kind, Item: item, Actor: actor, ActorType: event.ActorAgent, Summary: summary}}
}

func TestEventsLsKinds(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got []string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+"?"+r.URL.RawQuery)
		writeJSON(w, event.EventPage{Events: []event.Record{eventRow(7, "git.commit", "X-1", "claude", "Made a commit"), eventRow(8, "turn.ended", "", "fritz", "Done")},
			Next: 8, Head: 20, More: true})
	}))
	if err := c.events(context.Background(), []string{"ls", "--kinds", "git.*,turn.ended", "--after", "5", "--limit", "2"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "/v1/events/rows?after=5&kinds=git.%2A%2Cturn.ended&limit=2" {
		t.Fatalf("%v", got)
	}
	for _, want := range []string{"2 rows, head 20", "git.commit  X-1  claude  Made a commit", "turn.ended  -", "Use --after 8."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	got = nil
	if err := c.events(context.Background(), []string{"ls", "--newest", "--before", "9"}); err != nil {
		t.Fatal(err)
	}
	if got[0] != "/v1/events/rows?before=9&newest=1" || !strings.Contains(out.String(), "Use --before 8.") {
		t.Fatalf("%v %s", got, out.String())
	}
	out.Reset()
	if err := c.events(context.Background(), []string{"ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page event.EventPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Events) != 2 || page.Head != 20 {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestEventsLsItemTree(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		writeJSON(w, event.EventPage{Events: []event.Record{eventRow(1, "item.viewed", "X-2", "fritz", "Viewed")}, Next: 1, Head: 1})
	}))
	if err := c.events(context.Background(), []string{"ls", "--item", "X-1", "--tree"}); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/items/X-1/events?tree=1" || !strings.Contains(out.String(), "item.viewed  X-2") {
		t.Fatalf("%s\n%s", got, out.String())
	}
}

func TestEventsListProjectAndSince(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		writeJSON(w, event.EventPage{Events: []event.Record{eventRow(9, "queue.picked", "SLING-3", "queue", "Queue started SLING-3")}, Next: 9, Head: 9})
	}))
	args := []string{"ls", "--kinds", "queue.picked", "--project", "sling", "--since", "2026-10-30T09:00:00Z", "--limit", "10"}
	if err := c.events(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/events/rows?kinds=queue.picked&limit=10&project=sling&since=2026-10-30T09%3A00%3A00Z" {
		t.Fatalf("%s", got)
	}
	if !strings.Contains(out.String(), "queue.picked  SLING-3") {
		t.Fatalf("%s", out.String())
	}
}

func TestEventsLsTrace(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		writeJSON(w, event.EventPage{Events: []event.Record{eventRow(4, "item.viewed", "X-1", "fritz", "Viewed")}, Head: 9})
	}))
	if err := c.events(context.Background(), []string{"ls", "--trace", "a1b2c3", "--limit", "5"}); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/events/rows?limit=5&trace=a1b2c3" || !strings.Contains(out.String(), "item.viewed  X-1") {
		t.Fatalf("%s\n%s", got, out.String())
	}
}

func TestEventsLsUsage(t *testing.T) {
	cases := [][]string{nil, {"x"}, {"ls", "--tree"}, {"ls", "extra"}, {"ls", "--limit", "5000"}, {"ls", "--after", "-1"}, {"ls", "--before", "3"}, {"ls", "--newest", "--item", "X-1"},
		{"ls", "--since", "yesterday"}, {"ls", "--item", "X-1", "--project", "CAR"}, {"ls", "--item", "X-1", "--since", "2026-10-30T09:00:00Z"},
		{"ls", "--trace", "a1b2c3", "--item", "X-1"}, {"ls", "--trace", "a1b2c3", "--newest"}, {"ls", "--trace", "a1b2c3", "--after", "1"}}
	for _, args := range cases {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *ExitError
		if err := c.events(context.Background(), args); !errors.As(err, &e) || e.Code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestEventsLsNoDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, http.NotFoundHandler())
	_ = c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: 1, Tailscale: new(bool)}})
	var e *ExitError
	if err := c.events(context.Background(), []string{"ls"}); !errors.As(err, &e) || e.Code != 3 {
		t.Fatalf("%v", err)
	}
}

// tailLog tells the cursor and the topics of each subscription of a stream.
type tailLog struct {
	*event.Log
	subs   chan int64
	topics chan []string
}

func (l tailLog) Subscribe(ctx context.Context, topics []string, after int64) (<-chan event.Frame, error) {
	frames, err := l.Log.Subscribe(ctx, topics, after)
	if err == nil {
		l.topics <- topics
		l.subs <- after
	}
	return frames, err
}

// tailHome is a daemon with a stream and the route of the rows on one event log.
type tailHome struct {
	t     *testing.T
	db    *store.DB
	log   tailLog
	conns chan *websocket.Conn
}

func newTailHome(t *testing.T, c *CLI) *tailHome {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	log, err := event.New(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	h := &tailHome{t: t, db: db, log: tailLog{log, make(chan int64, 8), make(chan []string, 8)}, conns: make(chan *websocket.Conn, 8)}
	stream := webserver.NewStream(h.log, webserver.NewSignals(), "test")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/stream", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		h.conns <- conn
		_ = stream.Serve(context.Background(), conn, webserver.NewClient(), func([]byte) {})
	})
	mux.HandleFunc("GET /v1/events/rows", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		p, err := log.Page(r.Context(), event.Query{After: after, Limit: 2})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		page := event.EventPage{Next: p.Next, Head: p.Head, More: p.More}
		for _, row := range p.Rows {
			e := eventRow(row.Seq, row.Kind, row.Item, "claude", "")
			page.Events = append(page.Events, e)
		}
		writeJSON(w, page)
	})
	fakeDaemon(t, c, mux)
	return h
}

// emit adds one row for each item, in one change.
func (h *tailHome) emit(items ...string) {
	h.t.Helper()
	err := h.db.Tx(context.Background(), func(tx *store.Tx) error {
		for _, item := range items {
			if err := event.Emit(tx, tailKind{}, event.Subject{Item: item}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

type tailKind struct{}

func (tailKind) Kind() string { return "ticket.made" }

func TestEventsTail(t *testing.T) {
	c, _, _ := testCLI(t, "")
	h := newTailHome(t, c)
	out, outw := io.Pipe()
	errOut, errw := io.Pipe()
	c.out, c.errOut = outw, errw
	h.emit("X-0") // before the start: not printed
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.events(ctx, []string{"tail"}) }()

	read := func(r io.Reader) <-chan string {
		lines := make(chan string, 64)
		go func() {
			for s := bufio.NewScanner(r); s.Scan(); {
				lines <- s.Text()
			}
		}()
		return lines
	}
	rows, notes := read(out), read(errOut)
	want := func(lines <-chan string, text string) {
		t.Helper()
		select {
		case got := <-lines:
			if !strings.Contains(got, text) {
				t.Fatalf("%q, want %q", got, text)
			}
		case err := <-done:
			t.Fatal("the tail ended:", err)
		case <-time.After(30 * time.Second):
			t.Fatal("no line with", text)
		}
	}
	subscribed := func(after int64) *websocket.Conn {
		t.Helper()
		select {
		case got := <-h.log.subs:
			if got != after {
				t.Fatalf("subscribed after %d, want %d", got, after)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("no subscription")
		}
		return <-h.conns
	}
	conn := subscribed(1)
	h.emit("X-1", "X-2", "X-3") // more than one page
	for _, item := range []string{"X-1", "X-2", "X-3"} {
		want(rows, "ticket.made  "+item+"  claude")
	}
	// After a loss it connects again and continues at its cursor.
	_ = conn.CloseNow()
	h.emit("X-4")
	conn = subscribed(4)
	want(rows, "X-4")
	// Too many rows are a gap. The tail continues at the head.
	_ = conn.CloseNow()
	err := h.db.Tx(ctx, func(tx *store.Tx) error {
		tx.Touch("event")
		_, err := tx.ExecContext(tx.Context(), `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i <= ?)
			INSERT INTO events (id, at, seen_at, kind, actor_type, actor, via, summary)
			SELECT 'm:' || i, 0, 0, 'turn.ended', 'system', 'oversire', 'daemon', '' FROM n`, event.MaxBehind)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	subscribed(5)
	want(notes, "rows were lost")
	h.emit("X-5")
	want(rows, "X-5")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestEventsTailTopics(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"--item X-1", "item/X-1"},
		{"--item X-1 --tree", "kind/*"},
		{"--item EPIC-AB12 --tree", "kind/*"},
		{"--item EPIC-AB12 --tree --kinds git.*", "kind/git.*"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			c, _, _ := testCLI(t, "")
			h := newTailHome(t, c)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- c.events(ctx, append([]string{"tail"}, strings.Fields(tc.args)...)) }()
			select {
			case got := <-h.log.topics:
				if strings.Join(got, ",") != tc.want {
					t.Errorf("topics %v, want %s", got, tc.want)
				}
			case <-time.After(30 * time.Second):
				t.Error("no subscription")
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEventsTailRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		old  bool // the daemon has no stream
		code int
		want string
	}{
		{name: "old daemon", old: true, code: 1, want: "Update oversire."},
		{name: "bad topic", args: []string{"--kinds", "nonsense"}, code: 1, want: "bad form"},
		{name: "tree without item", args: []string{"--tree"}, code: 2, want: "--tree needs --item"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := testCLI(t, "")
			if tc.old {
				fakeDaemon(t, c, http.NotFoundHandler())
			} else {
				newTailHome(t, c)
			}
			err := c.events(context.Background(), append([]string{"tail"}, tc.args...))
			if e, ok := errors.AsType[*ExitError](err); !ok || e.Code != tc.code || !strings.Contains(err.Error(), tc.want) {
				t.Fatal(err)
			}
		})
	}
}
