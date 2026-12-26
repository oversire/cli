package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

type noteEvent struct {
	kind string
	Text string `json:"text,omitempty"`
}

func (n noteEvent) Kind() string { return n.kind }

// home is a daemon with a stream on a real event log.
type home struct {
	t       *testing.T
	db      *store.DB
	log     *event.Log
	signals *Signals
	stream  *Stream
	url     string
	clients chan *Client
	texts   chan string
}

func newHome(t *testing.T) *home {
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
	h := &home{t: t, db: db, log: log, signals: NewSignals(), clients: make(chan *Client, 8), texts: make(chan string, 8)}
	h.stream = NewStream(log, h.signals, "1.2.3")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		c := NewClient()
		select {
		case h.clients <- c:
		default: // no test reads it
		}
		_ = h.stream.Serve(context.Background(), conn, c, func(data []byte) { h.texts <- string(data) })
	}))
	t.Cleanup(srv.Close)
	h.url = "ws" + strings.TrimPrefix(srv.URL, "http")
	return h
}

func (h *home) emit(kind string, subjects ...event.Subject) {
	h.t.Helper()
	err := h.db.Tx(h.t.Context(), func(tx *store.Tx) error {
		for _, s := range subjects {
			if err := event.Emit(tx, noteEvent{kind: kind}, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// many adds n rows with one statement, because the race detector makes each Emit slow.
func (h *home) many(n int) {
	h.t.Helper()
	from, err := h.log.Head(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	err = h.db.Tx(h.t.Context(), func(tx *store.Tx) error {
		tx.Touch("event")
		_, err := tx.ExecContext(tx.Context(), `WITH RECURSIVE n(i) AS (SELECT ? UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO events (id, at, seen_at, kind, actor_type, actor, via, summary)
			SELECT 'm:' || i, 0, 0, 'turn.ended', 'system', 'oversire', 'daemon', '' FROM n`, from+1, from+int64(n))
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

type page struct {
	t    *testing.T
	conn *websocket.Conn
}

// dial opens a socket and reads the hello frame.
func (h *home) dial() (page, helloFrame) {
	h.t.Helper()
	conn, _, err := websocket.Dial(h.t.Context(), h.url, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(-1)
	p := page{t: h.t, conn: conn}
	var hello helloFrame
	if err := json.Unmarshal(p.read(), &hello); err != nil || hello.T != frameHello {
		h.t.Fatal(hello, err)
	}
	return p, hello
}

func (p page) send(msg string) {
	p.t.Helper()
	if err := p.conn.Write(p.t.Context(), websocket.MessageText, []byte(msg)); err != nil {
		p.t.Fatal(err)
	}
}

func (p page) read() []byte {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 30*time.Second)
	defer cancel()
	_, data, err := p.conn.Read(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	return data
}

// next gives the next frame in short form, for example "event:2", "live:3" or "state:feed=1".
func (p page) next() string {
	p.t.Helper()
	var f struct {
		T     string
		Seq   int64
		Head  int64
		State map[string]int
	}
	data := p.read()
	if err := json.Unmarshal(data, &f); err != nil {
		p.t.Fatal(err, string(data))
	}
	switch f.T {
	case frameGap:
		return fmt.Sprintf("gap:%d", f.Head)
	case frameState:
		var names []string
		for name, rev := range f.State {
			names = append(names, fmt.Sprintf("%s=%d", name, rev))
		}
		slices.Sort(names)
		return "state:" + strings.Join(names, ",")
	}
	return fmt.Sprintf("%s:%d", f.T, f.Seq)
}

// until reads up to the frame last and gives all frames.
func (p page) until(last string) string {
	p.t.Helper()
	var out []string
	for !slices.Contains(out, last) {
		out = append(out, p.next())
	}
	return strings.Join(out, " ")
}

// closed reads up to the end of the socket and gives the close code and its text.
func (p page) closed() (websocket.StatusCode, string) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 30*time.Second)
	defer cancel()
	for {
		if _, _, err := p.conn.Read(ctx); err != nil {
			var end websocket.CloseError
			errors.As(err, &end)
			return websocket.CloseStatus(err), end.Reason
		}
	}
}

func TestStreamReplaysAfterSeq(t *testing.T) {
	h := newHome(t)
	h.emit("ticket.made", event.Subject{ID: "t:1", Item: "X-1"}, event.Subject{ID: "t:2", Item: "X-2"},
		event.Subject{ID: "t:3", Item: "X-3", Parent: "X-1"})
	p, hello := h.dial()
	if hello.Version != "1.2.3" || hello.Epoch != h.log.Epoch() || hello.Boot == "" || hello.Head.Head != 3 {
		t.Fatalf("hello: %+v", hello)
	}
	p.send(`{"sub":["item/X-1"],"after":0}`)
	if got := p.until("live:3"); got != "event:1 event:3 live:3" {
		t.Fatal(got)
	}
	h.emit("ticket.moved", event.Subject{ID: "t:4", Item: "X-1"})
	if got := p.next(); got != "event:4" {
		t.Fatal(got)
	}
}

func TestStreamTopics(t *testing.T) {
	h := newHome(t)
	h.emit("ticket.made", event.Subject{ID: "t:1", Item: "X-1", Project: "OverSire"})
	h.emit("ci.completed", event.Subject{ID: "t:2", Item: "X-2", Parent: "X-1", Machine: "mini"})
	h.emit("turn.ended", event.Subject{ID: "t:3", Session: "s1"})
	many := `"kind/*"` + strings.Repeat(`,"kind/*"`, maxTopics)
	for _, c := range []struct {
		topics, want, refused string
	}{
		{topics: `"item/x-1"`, want: "event:1 event:2 live:3"},
		{topics: `"item/X-2"`, want: "event:2 live:3"},
		{topics: `"session/s1"`, want: "event:3 live:3"},
		{topics: `"project/oversire"`, want: "event:1 live:3"},
		{topics: `"machine/mini"`, want: "event:2 live:3"},
		{topics: `"kind/ci.completed"`, want: "event:2 live:3"},
		{topics: `"kind/ci.*"`, want: "event:2 live:3"},
		{topics: `"kind/*"`, want: "event:1 event:2 event:3 live:3"},
		{topics: `"session/s1","machine/mini"`, want: "event:2 event:3 live:3"},
		{topics: `"kind/Turn"`, refused: "bad form"},
		{topics: `"state/feed"`, refused: "bad form"},
		{topics: many, refused: "more than 200 topics"},
	} {
		p, _ := h.dial()
		p.send(`{"sub":[` + c.topics + `],"after":0}`)
		if c.refused == "" {
			if got := p.until("live:3"); got != c.want {
				t.Errorf("%s: %s, want %s", c.topics, got, c.want)
			}
			continue
		}
		if code, why := p.closed(); code != websocket.StatusPolicyViolation || !strings.Contains(why, c.refused) {
			t.Errorf("%.40s: %v %q", c.topics, code, why)
		}
	}
	p, _ := h.dial()
	p.send(`{"sub":`)
	if code, _ := p.closed(); code != websocket.StatusPolicyViolation {
		t.Error("not JSON:", code)
	}
}

func TestStreamGap(t *testing.T) {
	for _, c := range []struct {
		name  string
		rows  int
		after int
		epoch string // "" is the epoch of the log
	}{
		{name: "different epoch", rows: 3, after: 1, epoch: "old"},
		{name: "after above the head", rows: 3, after: 9},
		{name: "too far behind", rows: event.MaxBehind + 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHome(t)
			h.many(c.rows)
			p, hello := h.dial()
			epoch := c.epoch
			if epoch == "" {
				epoch = hello.Epoch
			}
			p.send(fmt.Sprintf(`{"sub":["kind/*"],"after":%d,"epoch":%q}`, c.after, epoch))
			live := fmt.Sprintf("live:%d", c.rows)
			if got := p.until(live); got != fmt.Sprintf("gap:%d %s", c.rows, live) {
				t.Fatal(got)
			}
			h.many(1)
			if got := p.next(); got != fmt.Sprintf("event:%d", c.rows+1) {
				t.Fatal(got)
			}
		})
	}
}

func TestStreamSlowClient(t *testing.T) {
	h := newHome(t)
	p, _ := h.dial()
	p.send(`{"sub":["kind/*"],"state":true}`)
	p.until("live:0")
	const n = 1000
	for range n {
		h.signals.Changed(SignalFeed)
	}
	h.many(n)
	events, state := 0, ""
	for events < n || state != fmt.Sprintf("state:feed=%d", n) {
		switch f := p.next(); {
		case strings.HasPrefix(f, "state:"):
			state = f
		case f == fmt.Sprintf("event:%d", events+1):
			events++
		default:
			t.Fatalf("after %d rows: %s", events, f)
		}
	}
}

func TestStreamSubChange(t *testing.T) {
	h := newHome(t)
	p, _ := h.dial()
	p.send(`{"sub":["item/X-1"]}`)
	p.until("live:0")
	h.emit("ticket.made", event.Subject{ID: "t:1", Item: "X-2"}, event.Subject{ID: "t:2", Item: "X-1"})
	if got := p.next(); got != "event:2" {
		t.Fatal(got)
	}
	// The new topic gets the rows after the cursor, also those from before the sub.
	p.send(`{"sub":["item/X-2"],"after":0}`)
	if got := p.until("live:2"); got != "event:1 live:2" {
		t.Fatal(got)
	}
	// With no after, a sub starts at the head.
	p.send(`{"sub":["item/X-1"]}`)
	if got := p.next(); got != "live:2" {
		t.Fatal(got)
	}
}

func TestStreamPongGivesThePlace(t *testing.T) {
	h := newHome(t)
	h.emit("ticket.made", event.Subject{ID: "t:1", Item: "X-1"})
	p, _ := h.dial()
	p.send("ping")
	if got := p.next(); got != "pong:1" {
		t.Fatal("with no sub:", got)
	}
	p.send(`{"sub":["session/s1"]}`)
	p.until("live:1")
	h.emit("ticket.made", event.Subject{ID: "t:2", Item: "X-2"})
	// The row is of no topic: no frame comes, and the place moves.
	for end := time.Now().Add(30 * time.Second); ; {
		p.send("ping")
		got := p.next()
		if got == "pong:2" {
			break
		}
		if got != "pong:1" || time.Now().After(end) {
			t.Fatal(got)
		}
	}
}

func TestStreamState(t *testing.T) {
	h := newHome(t)
	p, _ := h.dial()
	p.send(`{"sub":[]}`)
	h.signals.Changed(SignalFeed)
	// A client that asks for no state gets none. It gets the change when it asks.
	p.send(`{"sub":[],"state":true}`)
	if got := p.next(); got != "state:feed=1" {
		t.Fatal(got)
	}
	h.signals.Changed(SignalStore, SignalStore)
	if got := p.next(); got != "state:store=2" {
		t.Fatal(got)
	}
	head, err := h.stream.Head(t.Context())
	if err != nil || head.Head != 0 || !reflect.DeepEqual(head.State, map[Signal]uint64{SignalFeed: 1, SignalStore: 2}) {
		t.Fatal(head, err)
	}
	if _, hello := h.dial(); hello.Boot != head.Boot || hello.State[SignalStore] != 2 {
		t.Fatalf("hello: %+v", hello)
	}
}

func TestStreamThinFrame(t *testing.T) {
	h := newHome(t)
	p, _ := h.dial()
	p.send(`{"sub":["kind/*"]}`)
	p.until("live:0")
	err := h.db.Tx(t.Context(), func(tx *store.Tx) error {
		return event.Emit(tx, noteEvent{kind: "turn.ended", Text: "hidden payload"},
			event.Subject{ID: "t:1", Item: "X-1", Session: "s1", Summary: "hidden summary", Private: true})
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(p.read())
	want := `{"t":"event","seq":1,"kind":"turn.ended","item":"X-1","session":"s1"`
	if !strings.HasPrefix(got, want) || strings.Contains(got, "hidden") || strings.Contains(got, "actor") {
		t.Fatal(got)
	}
}

func TestStreamClientFrames(t *testing.T) {
	h := newHome(t)
	p, _ := h.dial()
	c := <-h.clients
	p.send(`{"type":"client","notices":true,"links":true,"idle":4}`)
	if got := <-h.texts; got != `{"type":"client","notices":true,"links":true,"idle":4}` {
		t.Fatal(got)
	}
	if !c.Send([]byte(`{"type":"noticeRemoved","ids":["n1","n2"]}`)) {
		t.Fatal("not queued")
	}
	sameJSON(t, "feed-client/notice-removed.json", fixture(t, "feed-client")["notice-removed.json"], p.read())

	// A full queue closes the socket.
	big := []byte(`{"type":"openRoute","open":"` + strings.Repeat("x", 1<<20) + `"}`)
	sent := 0
	for c.Send(big) {
		if sent++; sent > 1000 {
			t.Fatal("the queue does not fill")
		}
	}
	if code, _ := p.closed(); code != websocket.StatusTryAgainLater || c.Send(big) {
		t.Fatal(code)
	}
}

func fixture(t *testing.T, kind string) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "contract", "fixtures", kind, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures for %s: %v", kind, err)
	}
	out := map[string][]byte{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(p)] = data
	}
	return out
}

func sameJSON(t *testing.T, name string, want, got []byte) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(want, &a); err != nil {
		t.Fatal(name, err)
	}
	if err := json.Unmarshal(got, &b); err != nil {
		t.Fatal(name, err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("%s: %s", name, got)
	}
}

func TestContractFixtures(t *testing.T) {
	for kind, frame := range map[string]any{
		"feed-sub": &app.FeedSub{}, "feed-head": &Head{}, "feed-hello": &helloFrame{}, "feed-event": &eventFrame{},
		"feed-state": &stateFrame{}, "feed-live": &seqFrame{}, "feed-pong": &seqFrame{}, "feed-gap": &gapFrame{},
		"web-report": &WebReport{}, "web-reports": &WebReports{},
	} {
		for name, data := range fixture(t, kind) {
			d := json.NewDecoder(bytes.NewReader(data))
			d.DisallowUnknownFields()
			if err := d.Decode(frame); err != nil {
				t.Fatal(kind, name, err)
			}
			b, err := json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
			sameJSON(t, kind+"/"+name, data, b)
		}
	}
}
