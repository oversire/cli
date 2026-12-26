package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// fakeSource sends what the test puts into out.
type fakeSource struct {
	caps runtime.Caps

	mu       sync.Mutex
	attaches int
	out      chan runtime.Chunk
	writes   []string
	controls []*runtime.Viewport
}

func newFakeSource(caps runtime.Caps) *fakeSource {
	return &fakeSource{caps: caps, out: make(chan runtime.Chunk, 1024)}
}

func (f *fakeSource) Attach(ctx context.Context, v runtime.Viewport) (runtime.Snapshot, <-chan runtime.Chunk, error) {
	f.mu.Lock()
	f.attaches++
	n := f.attaches
	f.mu.Unlock()
	ch := make(chan runtime.Chunk)
	go func() {
		defer close(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case c := <-f.out:
				select {
				case ch <- c:
				case <-ctx.Done():
					return
				}
				if c.Ended != "" {
					return
				}
			}
		}
	}()
	return runtime.Snapshot{Data: []byte("snap" + strings.Repeat("!", n-1)), Size: runtime.Viewport{Cols: 80, Rows: 24}}, ch, nil
}

func (f *fakeSource) Write(_ context.Context, p []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, string(p))
	return nil
}

func (f *fakeSource) Control(_ context.Context, v *runtime.Viewport) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.controls = append(f.controls, v)
	return nil
}

func (f *fakeSource) Caps() runtime.Caps { return f.caps }

func (f *fakeSource) state() (int, []string, []*runtime.Viewport) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attaches, append([]string(nil), f.writes...), append([]*runtime.Viewport(nil), f.controls...)
}

type fakeTurns struct {
	history []session.SessionTurn
	live    chan session.SessionTurn
	mu      sync.Mutex
	after   int
	sent    []string
	stops   int
}

func (f *fakeTurns) Turns(_ context.Context, after int) ([]session.SessionTurn, <-chan session.SessionTurn, error) {
	f.mu.Lock()
	f.after = after
	f.mu.Unlock()
	var out []session.SessionTurn
	for _, t := range f.history {
		if t.Seq > after {
			out = append(out, t)
		}
	}
	return out, f.live, nil
}

func (f *fakeTurns) Interrupt(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	return nil
}

func (f *fakeTurns) Send(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, text)
	return nil
}

type fakeOpener struct {
	terminal func() runtime.Source
	chat     runtime.TurnSource
}

func (o fakeOpener) Terminal(context.Context, session.DaemonSession) (runtime.Source, error) {
	if o.terminal == nil {
		return nil, runtime.ErrNoView
	}
	return o.terminal(), nil
}

func (o fakeOpener) Chat(context.Context, session.DaemonSession) (runtime.TurnSource, error) {
	if o.chat == nil {
		return nil, runtime.ErrNoView
	}
	return o.chat, nil
}

type book map[string]session.DaemonSession

func (b book) Get(id string) (session.DaemonSession, bool) {
	s, ok := b[id]
	return s, ok
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func noHold(server.Caller, *websocket.Conn) func() { return func() {} }

// termRoutes gives the live view routes. A nil members gives no relay.
func termRoutes(sessions book, open runtime.Opener, hold server.Hold, now func() time.Time, members server.TermMembers) []server.Route {
	return server.TermRoutes(server.TermOptions{Sessions: sessions, Open: open, Hold: hold, Members: members,
		Log: slog.New(slog.DiscardHandler), Now: now})
}

func newServer(t *testing.T, open runtime.Opener, now func() time.Time) *httptest.Server {
	t.Helper()
	routes := termRoutes(book{"s-1": {ID: "s-1", Runtime: "orca"}}, open, noHold, now, nil)
	mux := http.NewServeMux()
	for _, r := range routes {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

type client struct {
	t      *testing.T
	conn   *websocket.Conn
	frames chan frame
	err    chan error
}

func dial(t *testing.T, srv *httptest.Server, attach session.StreamAttach) *client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/sessions/s-1/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(4 << 20)
	t.Cleanup(func() { _ = conn.CloseNow() })
	c := &client{t: t, conn: conn, frames: make(chan frame, 1024), err: make(chan error, 1)}
	go c.pump()
	c.json(attach)
	return c
}

// pump reads in its own goroutine: a Read with a timeout closes the connection.
func (c *client) pump() {
	for {
		typ, data, err := c.conn.Read(context.Background())
		if err != nil {
			c.err <- err
			return
		}
		var f frame
		if typ == websocket.MessageBinary {
			op, seq, p, err := session.DecodeBinary(data)
			if err != nil {
				c.err <- err
				return
			}
			f = frame{op: op, seq: seq, data: string(p)}
		} else if f.msg, err = session.DecodeDaemonFrame(data); err != nil {
			c.err <- err
			return
		}
		c.frames <- f
	}
}

func (c *client) json(m session.Message) {
	c.t.Helper()
	b, _ := session.Encode(m)
	if err := c.conn.Write(context.Background(), websocket.MessageText, b); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) input(p string) {
	c.t.Helper()
	if err := c.conn.Write(context.Background(), websocket.MessageBinary, session.EncodeBinary(session.OpInput, 0, []byte(p))); err != nil {
		c.t.Fatal(err)
	}
}

// frame is one frame from the daemon: a JSON Message, or a binary frame.
type frame struct {
	msg  session.Message
	op   session.StreamOp
	seq  uint64
	data string
}

func (c *client) next() frame {
	c.t.Helper()
	f, err := c.read(5 * time.Second)
	if err != nil {
		c.t.Fatal(err)
	}
	return f
}

func (c *client) read(d time.Duration) (frame, error) {
	select {
	case f := <-c.frames:
		return f, nil
	case err := <-c.err:
		select {
		case f := <-c.frames: // pump queues each frame before the error
			c.err <- err
			return f, nil
		default:
			return frame{}, err
		}
	case <-time.After(d):
		return frame{}, errors.New("no frame")
	}
}

// until reads frames until one passes ok.
func (c *client) until(ok func(frame) bool) frame {
	c.t.Helper()
	for range 100 {
		if f := c.next(); ok(f) {
			return f
		}
	}
	c.t.Fatal("no such frame")
	return frame{}
}

func isLease(h session.LeaseHolder) func(frame) bool {
	return func(f frame) bool { l, ok := f.msg.(session.StreamLease); return ok && l.Holder == h }
}

func TestAttachSnapshotThenOutputInOrder(t *testing.T) {
	src := newFakeSource(runtime.Caps{Source: session.SourceStream, Writable: true, Resizable: true})
	srv := newServer(t, fakeOpener{terminal: func() runtime.Source { return src }}, time.Now)
	c := dial(t, srv, session.StreamAttach{View: session.ViewTerminal, Cols: 100, Rows: 30})

	at, ok := c.next().msg.(session.StreamAttached)
	if !ok || at.Source != session.SourceStream || at.Cols != 80 || !at.Writable || !at.Resizable {
		t.Fatalf("attached %+v", at)
	}
	snap := c.next()
	if snap.op != session.OpSnapshot || snap.data != "snap" || snap.seq != 4 {
		t.Fatalf("snapshot %+v", snap)
	}
	c.until(isLease(session.HolderNone))
	src.out <- runtime.Chunk{Output: []byte("ab")}
	src.out <- runtime.Chunk{Output: []byte("cde")}
	if f := c.next(); f.op != session.OpOutput || f.data != "ab" || f.seq != 6 {
		t.Fatalf("output %+v", f)
	}
	if f := c.next(); f.data != "cde" || f.seq != 9 {
		t.Fatalf("output %+v", f)
	}
	src.out <- runtime.Chunk{Resized: &runtime.Viewport{Cols: 90, Rows: 20}}
	if r, ok := c.next().msg.(session.StreamResized); !ok || r.Cols != 90 {
		t.Fatalf("resized %+v", r)
	}
	src.out <- runtime.Chunk{Ended: "exited"}
	if e, ok := c.next().msg.(session.StreamEnded); !ok || e.Reason != "exited" {
		t.Fatalf("ended %+v", e)
	}
}

func TestInputAndWritable(t *testing.T) {
	src := newFakeSource(runtime.Caps{Source: session.SourceStream, Writable: true, Resizable: true})
	srv := newServer(t, fakeOpener{terminal: func() runtime.Source { return src }}, time.Now)
	c := dial(t, srv, session.StreamAttach{View: session.ViewTerminal})
	c.until(isLease(session.HolderNone))
	c.input("ls\r")
	c.json(session.StreamSend{Text: "hi"})
	waitFor(t, func() bool { _, w, _ := src.state(); return len(w) == 2 })
	if _, w, _ := src.state(); w[0] != "ls\r" || w[1] != "hi" {
		t.Fatalf("writes %q", w)
	}

	ro := newFakeSource(runtime.Caps{Source: session.SourcePoll})
	srv2 := newServer(t, fakeOpener{terminal: func() runtime.Source { return ro }}, time.Now)
	c2 := dial(t, srv2, session.StreamAttach{View: session.ViewTerminal})
	c2.input("x")
	if e, ok := c2.until(func(f frame) bool { _, ok := f.msg.(session.StreamError); return ok }).msg.(session.StreamError); !ok || e.Code != "notWritable" {
		t.Fatalf("error %+v", e)
	}
	c2.json(session.StreamControl{Cols: 10, Rows: 10})
	if e := c2.until(func(f frame) bool { _, ok := f.msg.(session.StreamError); return ok }).msg.(session.StreamError); e.Code != "notResizable" {
		t.Fatalf("error %+v", e)
	}
}

func TestInputAndFramesKeepTheClientOrder(t *testing.T) {
	src := newFakeSource(runtime.Caps{Source: session.SourceStream, Writable: true})
	srv := newServer(t, fakeOpener{terminal: func() runtime.Source { return src }}, time.Now)
	c := dial(t, srv, session.StreamAttach{View: session.ViewTerminal})
	c.until(isLease(session.HolderNone))
	var want []string
	for i := range 50 {
		a, b := fmt.Sprintf("a%d", i), fmt.Sprintf("b%d", i)
		c.input(a)
		c.json(session.StreamSend{Text: b})
		want = append(want, a, b)
		if i%10 == 0 {
			c.json(session.StreamInterrupt{})
			want = append(want, "\x03")
		}
	}
	waitFor(t, func() bool { _, w, _ := src.state(); return len(w) == len(want) })
	if _, w, _ := src.state(); !slices.Equal(w, want) {
		t.Fatalf("writes %q, want %q", w, want)
	}
}

func TestCreditsStopAndStartTheFlow(t *testing.T) {
	src := newFakeSource(runtime.Caps{Source: session.SourceStream})
	srv := newServer(t, fakeOpener{terminal: func() runtime.Source { return src }}, time.Now)
	c := dial(t, srv, session.StreamAttach{View: session.ViewTerminal})
	c.until(isLease(session.HolderNone))
	block := strings.Repeat("x", 64<<10)
	for range 10 {
		src.out <- runtime.Chunk{Output: []byte(block)}
	}
	var last uint64
	for range 8 { // 8 × 64 KiB plus the snapshot is over 512 KiB
		last = c.next().seq
	}
	if _, err := c.read(300 * time.Millisecond); err == nil {
		t.Fatal("the daemon sent over the credit")
	}
	c.json(session.StreamAck{Seq: last})
	if f := c.next(); f.op != session.OpOutput {
		t.Fatalf("no output after the ack: %+v", f)
	}
}

func TestLagGivesANewSnapshot(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	src := newFakeSource(runtime.Caps{Source: session.SourceStream})
	srv := newServer(t, fakeOpener{terminal: func() runtime.Source { return src }}, clk.now)
	c := dial(t, srv, session.StreamAttach{View: session.ViewTerminal})
	c.until(isLease(session.HolderNone))
	block := strings.Repeat("x", 64<<10)
	for range 12 {
		src.out <- runtime.Chunk{Output: []byte(block)}
	}
	var last uint64
	for range 8 {
		last = c.next().seq
	}
	time.Sleep(100 * time.Millisecond)
	clk.add(server.LagReset + time.Second)
	time.Sleep(1200 * time.Millisecond) // one tick sees the lag
	c.json(session.StreamAck{Seq: last})
	f := c.until(func(f frame) bool { return f.op == session.OpSnapshot })
	if f.data != "snap!" {
		t.Fatalf("snapshot %+v", f)
	}
	if n, _, _ := src.state(); n != 2 {
		t.Fatalf("attaches %d", n)
	}
}

func TestLeaseRules(t *testing.T) {
	a := newFakeSource(runtime.Caps{Source: session.SourceStream, Writable: true, Resizable: true})
	b := newFakeSource(runtime.Caps{Source: session.SourceStream, Writable: true, Resizable: true})
	srcs := make(chan runtime.Source, 2)
	srcs <- a
	srcs <- b
	clk := &clock{t: time.Unix(1000, 0)}
	srv := newServer(t, fakeOpener{terminal: func() runtime.Source { return <-srcs }}, clk.now)
	ca := dial(t, srv, session.StreamAttach{View: session.ViewTerminal})
	ca.until(isLease(session.HolderNone))
	cb := dial(t, srv, session.StreamAttach{View: session.ViewTerminal})
	cb.until(isLease(session.HolderNone))

	ca.json(session.StreamControl{Cols: 120, Rows: 40})
	ca.until(isLease(session.HolderYou))
	cb.until(isLease(session.HolderOther))
	if _, _, ctl := a.state(); len(ctl) != 1 || *ctl[0] != (runtime.Viewport{Cols: 120, Rows: 40}) {
		t.Fatalf("controls %v", ctl)
	}
	a.out <- runtime.Chunk{TakeBack: true}
	ca.until(isLease(session.HolderDesktop))
	cb.until(isLease(session.HolderDesktop))

	cb.json(session.StreamControl{Cols: 50, Rows: 20})
	cb.until(isLease(session.HolderYou))
	ca.until(isLease(session.HolderOther))
	cb.json(session.StreamRelease{})
	ca.until(isLease(session.HolderNone))
	waitFor(t, func() bool { _, _, ctl := b.state(); return len(ctl) == 2 && ctl[1] == nil })

	// A closed holder gives the size back.
	cb.json(session.StreamControl{Cols: 50, Rows: 20})
	ca.until(isLease(session.HolderOther))
	cb.conn.Close(websocket.StatusNormalClosure, "")
	ca.until(isLease(session.HolderNone))
	waitFor(t, func() bool { _, _, ctl := b.state(); return len(ctl) == 4 && ctl[3] == nil })

	// No input for server.LeaseIdle gives the size back.
	ca.json(session.StreamControl{Cols: 70, Rows: 20})
	ca.until(isLease(session.HolderYou))
	clk.add(server.LeaseIdle + time.Second)
	ca.until(isLease(session.HolderNone))
}

func TestChat(t *testing.T) {
	at := time.Date(2026, 10, 23, 18, 0, 0, 0, time.UTC)
	ft := &fakeTurns{live: make(chan session.SessionTurn, 4)}
	for i := 1; i <= 5; i++ {
		ft.history = append(ft.history, session.SessionTurn{Seq: i, Role: session.RoleAssistant, At: at, Text: strings.Repeat("y", 30<<10)})
	}
	srv := newServer(t, fakeOpener{chat: ft}, time.Now)
	after := 1
	c := dial(t, srv, session.StreamAttach{View: session.ViewChat, After: &after})
	if a, ok := c.next().msg.(session.StreamAttached); !ok || a.Source != session.SourceWire || !a.Writable {
		t.Fatalf("attached %+v", a)
	}
	var seqs []int
	for len(seqs) < 4 {
		tf, ok := c.next().msg.(session.StreamTurns)
		if !ok || len(tf.Turns) > 2 || tf.From != tf.Turns[0].Seq {
			t.Fatalf("turns %+v", tf)
		}
		for _, x := range tf.Turns {
			seqs = append(seqs, x.Seq)
		}
	}
	if seqs[0] != 2 || seqs[3] != 5 {
		t.Fatalf("seqs %v", seqs)
	}
	ft.live <- session.SessionTurn{Seq: 6, Role: session.RoleUser, At: at, Text: "go on"}
	if tf := c.next().msg.(session.StreamTurns); tf.From != 6 || tf.Turns[0].Text != "go on" {
		t.Fatalf("live %+v", tf)
	}
	c.json(session.StreamSend{Text: "stop"})
	waitFor(t, func() bool { ft.mu.Lock(); defer ft.mu.Unlock(); return len(ft.sent) == 1 })
	c.json(session.StreamInterrupt{})
	waitFor(t, func() bool { ft.mu.Lock(); defer ft.mu.Unlock(); return ft.stops == 1 })
	close(ft.live)
	if e, ok := c.next().msg.(session.StreamEnded); !ok || e.Reason != "exited" {
		t.Fatalf("ended %+v", e)
	}
}

func TestTurnFrames(t *testing.T) {
	small := session.SessionTurn{Seq: 1, Role: session.RoleUser, Text: "a"}
	big := session.SessionTurn{Seq: 2, Role: session.RoleAssistant, Text: strings.Repeat("z", 70<<10)}
	fs := server.TurnFrames([]session.SessionTurn{small, big, {Seq: 3, Text: "b"}})
	if len(fs) != 3 || fs[1].From != 2 || fs[1].To != 2 {
		t.Fatalf("frames %+v", len(fs))
	}
	if server.TurnFrames(nil) != nil {
		t.Fatal("frames for no turns")
	}
}

func TestRouteIsMember(t *testing.T) {
	// The server checks the access: loopback with no token, the tailnet with the group credential.
	r := termRoutes(book{}, fakeOpener{}, noHold, time.Now, nil)
	if len(r) != 2 || r[0].Pattern != "GET /v1/sessions/{id}/stream" || r[1].Pattern != "GET /v1/sessions/{id}/turns" {
		t.Fatalf("%+v", r)
	}
	for _, rt := range r {
		if rt.Access != server.Member {
			t.Fatalf("%+v", rt)
		}
	}
}

func TestRefusals(t *testing.T) {
	srv := newServer(t, fakeOpener{}, time.Now)
	req, _ := http.NewRequest("GET", srv.URL+"/v1/sessions/s-1/stream", nil)
	req.Header.Set("Origin", "https://evil.example")
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("origin: %v %v", res.StatusCode, err)
	}
	if res, err := http.Get(srv.URL + "/v1/sessions/nope/stream"); err != nil || res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown: %v %v", res.StatusCode, err)
	}
	c := dial(t, srv, session.StreamAttach{View: session.ViewChat})
	if e, ok := c.next().msg.(session.StreamError); !ok || e.Code != "unsupported" {
		t.Fatalf("error %+v", e)
	}
	// The first frame must be attach.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/sessions/s-1/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := session.Encode(session.StreamAck{Seq: 1})
	_ = conn.Write(ctx, websocket.MessageText, b)
	_, _, err = conn.Read(ctx)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Code != websocket.StatusPolicyViolation {
		t.Fatalf("close %v", err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timeout")
}

func fiveTurns() *fakeTurns {
	f := &fakeTurns{live: make(chan session.SessionTurn)}
	for i := 1; i <= 5; i++ {
		f.history = append(f.history, session.SessionTurn{Seq: i, Role: session.RoleAssistant, Text: "t"})
	}
	return f
}

func getTurns(t *testing.T, srv *httptest.Server, query string) (int, session.SessionTurnsPage) {
	t.Helper()
	res, err := http.Get(srv.URL + "/v1/sessions/s-1/turns" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var page session.SessionTurnsPage
	if res.StatusCode == http.StatusOK {
		if err := json.NewDecoder(res.Body).Decode(&page); err != nil {
			t.Fatal(err)
		}
	}
	return res.StatusCode, page
}

func seqs(ts []session.SessionTurn) []int {
	out := make([]int, len(ts))
	for i, tu := range ts {
		out[i] = tu.Seq
	}
	return out
}

func TestTurnsRouteGivesTheTurnsAfterSeq(t *testing.T) {
	srv := newServer(t, fakeOpener{chat: fiveTurns()}, time.Now)
	code, page := getTurns(t, srv, "?after=2")
	if code != http.StatusOK || !slices.Equal(seqs(page.Turns), []int{3, 4, 5}) || page.More {
		t.Fatalf("%d %+v", code, page)
	}
	if code, page = getTurns(t, srv, "?after=5"); code != http.StatusOK || page.Turns == nil || len(page.Turns) != 0 || page.More {
		t.Fatalf("empty page %d %+v", code, page)
	}
}

func TestTurnsRouteClipsToLimit(t *testing.T) {
	srv := newServer(t, fakeOpener{chat: fiveTurns()}, time.Now)
	code, page := getTurns(t, srv, "?limit=2")
	if code != http.StatusOK || !slices.Equal(seqs(page.Turns), []int{1, 2}) || !page.More {
		t.Fatalf("%d %+v", code, page)
	}
	if code, page = getTurns(t, srv, "?after=3&limit=2"); code != http.StatusOK || !slices.Equal(seqs(page.Turns), []int{4, 5}) || page.More {
		t.Fatalf("exact fit %d %+v", code, page)
	}
}

func TestTurnsRouteRefusals(t *testing.T) {
	srv := newServer(t, fakeOpener{}, time.Now)
	req, _ := http.NewRequest("GET", srv.URL+"/v1/sessions/s-1/turns", nil)
	req.Header.Set("Origin", "https://evil.example")
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("origin: %v %v", res.StatusCode, err)
	}
	if res, err := http.Get(srv.URL + "/v1/sessions/nope/turns"); err != nil || res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown: %v %v", res.StatusCode, err)
	}
	if code, _ := getTurns(t, srv, ""); code != http.StatusConflict {
		t.Fatalf("no view: %d", code)
	}
	srv = newServer(t, fakeOpener{chat: fiveTurns()}, time.Now)
	for _, q := range []string{"?after=x", "?after=-1", "?limit=0", "?limit=1001", "?limit=x"} {
		if code, _ := getTurns(t, srv, q); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", q, code)
		}
	}
}

// A paired browser uses the stream. A browser that can only read and answer writes nothing into the session.
func TestStreamReadOnly(t *testing.T) {
	for _, tc := range []struct {
		access   fleet.WebAccess
		view     session.StreamView
		writable bool
	}{
		{fleet.WebAnswer, session.ViewTerminal, false},
		{fleet.WebAnswer, session.ViewChat, false},
		{"", session.ViewTerminal, false}, // no level is the lowest level
		{fleet.WebFull, session.ViewTerminal, true},
		{fleet.WebFull, session.ViewChat, true},
	} {
		t.Run(string(tc.access)+"/"+string(tc.view), func(t *testing.T) {
			src := newFakeSource(runtime.Caps{Source: session.SourceStream, Writable: true, Resizable: true})
			chat := &fakeTurns{live: make(chan session.SessionTurn)}
			held := make(chan server.Caller, 1)
			routes := termRoutes(book{"s-1": {ID: "s-1"}}, fakeOpener{terminal: func() runtime.Source { return src }, chat: chat},
				func(c server.Caller, _ *websocket.Conn) func() { held <- c; return func() {} }, time.Now, nil)
			mux := http.NewServeMux()
			for _, r := range routes {
				mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
					c := server.Caller{DeviceID: "W1", Kind: string(fleet.DeviceWeb), Access: tc.access}
					r.Handle(w, req.WithContext(server.WithCaller(req.Context(), c)))
				})
			}
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/sessions/s-1/stream",
				&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {srv.URL}}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.CloseNow() })
			c := &client{t: t, conn: conn, frames: make(chan frame, 1024), err: make(chan error, 1)}
			go c.pump()
			c.json(session.StreamAttach{View: tc.view, Cols: 100, Rows: 30})

			at, ok := c.next().msg.(session.StreamAttached)
			if !ok || at.Writable != tc.writable || at.Resizable != (tc.writable && tc.view == session.ViewTerminal) {
				t.Fatalf("attached %+v", at)
			}
			if got := <-held; got.DeviceID != "W1" {
				t.Fatal("the socket is not held", got)
			}
			c.input("rm")
			writes := []session.Message{session.StreamSend{Text: "send"}, session.StreamInterrupt{}}
			if tc.view == session.ViewTerminal {
				writes = append(writes, session.StreamControl{Cols: 10, Rows: 10})
			}
			// The daemon takes the frames in order. The last frame is one that no view takes.
			for _, m := range append(writes, session.StreamAttach{View: tc.view}) {
				c.json(m)
			}
			errs := 0
			c.until(func(f frame) bool {
				e, ok := f.msg.(session.StreamError)
				if ok {
					errs++
				}
				// A read only browser gets one error for each frame. A full browser gets one for the last frame.
				return ok && (tc.writable && e.Code == "badFrame" || !tc.writable && errs == len(writes)+2)
			})
			_, typed, controls := src.state()
			chat.mu.Lock()
			defer chat.mu.Unlock()
			did := len(typed) + len(controls) + len(chat.sent) + chat.stops
			switch {
			case !tc.writable && did != 0:
				t.Fatal("a read only browser wrote", typed, controls, chat.sent, chat.stops)
			case tc.writable && did == 0:
				t.Fatal("a full browser wrote nothing")
			}
		})
	}
}

type members map[string]string // the address of each other machine

func (members) Self() fleet.GroupMember { return fleet.GroupMember{Machine: "home"} }

func (m members) MemberEndpoint(machine string) (string, string, bool) {
	base, ok := m[machine]
	return base, "tok", ok
}

// closeRevoked is the close code of a revoked device (server.CloseRevoked of the listeners).
const closeRevoked = websocket.StatusCode(4001)

// OVERSIRE-1312: the home passes the stream of a session of another machine to its viewer, with the rights of
// the viewer.
func TestStreamRelay(t *testing.T) {
	// relay gives a home with one member and a viewer of the session of the member. held gets the viewer socket.
	relay := func(t *testing.T, src *fakeSource, access fleet.WebAccess, agent string) (*client, chan *websocket.Conn) {
		t.Helper()
		member := newServer(t, fakeOpener{terminal: func() runtime.Source { return src }}, time.Now)
		held := make(chan *websocket.Conn, 1)
		routes := termRoutes(book{}, fakeOpener{}, func(_ server.Caller, conn *websocket.Conn) func() {
			held <- conn
			return func() {}
		}, time.Now, members{"mini": member.URL})
		mux := http.NewServeMux()
		for _, r := range routes {
			mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
				c := server.Caller{Loopback: true}
				if access != "" {
					c = server.Caller{Kind: string(fleet.DeviceWeb), Access: access}
				}
				r.Handle(w, req.WithContext(server.WithCaller(req.Context(), c)))
			})
		}
		home := httptest.NewServer(mux)
		t.Cleanup(home.Close)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		header := http.Header{}
		if agent != "" {
			header.Set(app.AgentHeader, agent)
		}
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(home.URL, "http")+"/v1/sessions/s-1/stream?machine=mini",
			&websocket.DialOptions{HTTPHeader: header})
		if err != nil {
			t.Fatal(err)
		}
		conn.SetReadLimit(4 << 20)
		t.Cleanup(func() { _ = conn.CloseNow() })
		c := &client{t: t, conn: conn, frames: make(chan frame, 1024), err: make(chan error, 1)}
		go c.pump()
		c.json(session.StreamAttach{View: session.ViewTerminal, Cols: 100, Rows: 30})
		return c, held
	}
	caps := runtime.Caps{Source: session.SourceStream, Writable: true, Resizable: true}

	for _, tc := range []struct {
		name     string
		access   fleet.WebAccess // of a browser; empty: loopback
		agent    string
		writable bool
	}{
		{"full access", fleet.WebFull, "", true},
		{"read and answer", fleet.WebAnswer, "", false},
		{"an agent", "", "claude", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := newFakeSource(caps)
			c, _ := relay(t, src, tc.access, tc.agent)
			if at, ok := c.next().msg.(session.StreamAttached); !ok || at.Writable != tc.writable || at.Resizable != tc.writable {
				t.Fatalf("attached %+v", at)
			}
			c.until(isLease(session.HolderNone))
			c.input("ls")
			c.json(session.StreamSend{Text: "go"})
			c.json(session.StreamControl{Cols: 10, Rows: 10})
			if tc.writable {
				c.until(isLease(session.HolderYou))
				if _, typed, controls := src.state(); !slices.Equal(typed, []string{"ls", "go"}) || len(controls) != 1 {
					t.Fatal("writes", typed, controls)
				}
			} else {
				for range 3 {
					if e, ok := c.next().msg.(session.StreamError); !ok || e.Code != "notWritable" {
						t.Fatalf("error %+v", e)
					}
				}
			}
			// The ack reaches the member: it sends no more than its credit without one.
			block := strings.Repeat("x", 64<<10)
			for range 10 {
				src.out <- runtime.Chunk{Output: []byte(block)}
			}
			var last uint64
			for range 8 {
				last = c.next().seq
			}
			if _, err := c.read(300 * time.Millisecond); err == nil {
				t.Fatal("the member sent over the credit")
			}
			c.json(session.StreamAck{Seq: last})
			src.out <- runtime.Chunk{Ended: "exited"}
			c.until(func(f frame) bool { _, ok := f.msg.(session.StreamEnded); return ok })
			if _, err := c.read(5 * time.Second); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				t.Fatal("the close of the member did not pass", err)
			}
			if _, typed, controls := src.state(); !tc.writable && len(typed)+len(controls) != 0 {
				t.Fatal("a viewer with no write rights wrote", typed, controls)
			}
		})
	}

	t.Run("a removed browser", func(t *testing.T) {
		src := newFakeSource(caps)
		c, held := relay(t, src, fleet.WebFull, "")
		c.until(isLease(session.HolderNone))
		c.json(session.StreamControl{Cols: 10, Rows: 10})
		c.until(isLease(session.HolderYou))
		go (<-held).Close(closeRevoked, "revoked")
		if _, err := c.read(5 * time.Second); websocket.CloseStatus(err) != closeRevoked {
			t.Fatal(err)
		}
		// The socket of the member closes too: the member gives the size back.
		waitFor(t, func() bool { _, _, controls := src.state(); return len(controls) == 2 && controls[1] == nil })
	})

	t.Run("refusals", func(t *testing.T) {
		member := newServer(t, fakeOpener{}, time.Now)
		gone := httptest.NewServer(http.NotFoundHandler())
		gone.Close()
		old := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(old.Close)
		routes := termRoutes(book{}, fakeOpener{}, noHold, time.Now, members{"mini": member.URL, "off": gone.URL, "old": old.URL})
		mux := http.NewServeMux()
		for _, r := range routes {
			mux.HandleFunc(r.Pattern, r.Handle)
		}
		home := httptest.NewServer(mux)
		t.Cleanup(home.Close)
		for path, want := range map[string]string{
			"/v1/sessions/s-1/stream?machine=nas":   "404 No machine nas in the group.",
			"/v1/sessions/s-1/stream?machine=off":   "502 off does not answer.",
			"/v1/sessions/s-1/stream?machine=old":   "409 Update oversire on old.",
			"/v1/sessions/nope/stream?machine=mini": "404 no session",
		} {
			res, err := http.Get(home.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			var body struct{ Error string }
			_ = json.NewDecoder(res.Body).Decode(&body)
			res.Body.Close()
			if got := fmt.Sprintf("%d %s", res.StatusCode, body.Error); got != want {
				t.Errorf("%s: %q", path, got)
			}
		}
	})
}
