//nolint:errcheck // a fake ignores a failed write; the test sees what arrives
package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

type fakeRuntimes struct {
	mu    sync.Mutex
	calls []string
	gate  chan struct{}
}

func (f *fakeRuntimes) IDs() []string      { return []string{"orca"} }
func (f *fakeRuntimes) Has(id string) bool { return id == "orca" }
func (f *fakeRuntimes) Do(ctx context.Context, o orders.WorkOrder) (*session.WorkOrderResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, o.ID)
	f.mu.Unlock()
	if f.gate != nil {
		<-f.gate
	}
	if o.ID == "boom" {
		return nil, errors.New("orca broke")
	}
	s := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "orca", ID: "local"}, ID: "w1"}, ID: "t1"}
	return &session.WorkOrderResult{Session: &s}, nil
}

func (f *fakeRuntimes) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeAllow struct{ refuse string }

func (a fakeAllow) Check(orders.WorkOrder) error {
	if a.refuse != "" {
		return errors.New(a.refuse)
	}
	return nil
}
func (a fakeAllow) Summary() orders.AllowSummary {
	return orders.AllowSummary{Runtimes: []string{"orca"}, Repos: 2, Agents: []string{"claude"}}
}

type nopStatus struct{}

func (nopStatus) Connected(time.Time) {}
func (nopStatus) Disconnected(error)  {}
func (nopStatus) Order(string)        {}

// fakeHub runs script for each connection. n counts from 1.
// At the end of the test, it stops the scripts and waits for them. A script that runs later cannot fail the test.
type fakeHub struct {
	srv     *httptest.Server
	mu      sync.Mutex
	conns   int
	header  string
	closed  bool
	scripts sync.WaitGroup
}

func newFakeHub(t *testing.T, status int, script func(ctx context.Context, c *websocket.Conn, n int)) *fakeHub {
	h := &fakeHub{}
	end, stop := context.WithCancel(context.Background())
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			http.Error(w, "closed", http.StatusServiceUnavailable)
			return
		}
		h.scripts.Add(1)
		defer h.scripts.Done()
		h.conns++
		n := h.conns
		h.header = r.Header.Get("Authorization")
		h.mu.Unlock()
		if r.URL.Path != "/v1/connect" {
			http.NotFound(w, r)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithCancel(r.Context())
		defer context.AfterFunc(end, cancel)()
		defer cancel()
		script(ctx, c, n)
	}))
	t.Cleanup(h.srv.Close)
	t.Cleanup(func() {
		h.mu.Lock()
		h.closed = true
		h.mu.Unlock()
		stop()
		done := make(chan struct{})
		go func() { h.scripts.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second): // a script that blocks on a test channel
		}
	})
	return h
}

func (h *fakeHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns
}

// next reads the next JSON message and skips ping frames.
//
//nolint:revive // t comes first in a test helper
func next(t *testing.T, ctx context.Context, c *websocket.Conn) session.Message {
	t.Helper()
	for {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, data, err := c.Read(ctx)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				t.Errorf("read: %v", err)
			}
			return nil
		}
		if string(data) == "ping" {
			continue
		}
		m, err := orders.DecodeMessage(data)
		if err != nil {
			t.Errorf("decode %s: %v", data, err)
		}
		return m
	}
}

func send(ctx context.Context, c *websocket.Conn, m session.Message) {
	b, _ := session.Encode(m)
	c.Write(ctx, websocket.MessageText, b)
}

func order(id string, expires time.Time) orders.Order {
	return orders.Order{Order: orders.WorkOrder{
		ID: id, Runner: "r1", Runtime: "orca", Suggestion: "s1", State: orders.StateSent,
		CreatedAt: time.Now().Add(-time.Minute), ExpiresAt: expires,
		Payload: session.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go"},
	}}
}

func client(t *testing.T, h *fakeHub, rt *fakeRuntimes, allow fakeAllow) *Client {
	c := NewClient(h.srv.URL, "tok", "0.1.0", rt, allow, OpenJournal(filepath.Join(t.TempDir(), "orders.json")), nopStatus{})
	c.Log = slog.New(slog.DiscardHandler)
	c.MinBackoff = 10 * time.Millisecond
	return c
}

func start(t *testing.T, c *Client) (stop func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not stop")
			return nil
		}
	}
}

//nolint:revive // t comes first in a test helper
func welcome(t *testing.T, ctx context.Context, c *websocket.Conn) orders.Hello {
	m := next(t, ctx, c)
	if m == nil {
		return orders.Hello{}
	}
	hello, ok := m.(orders.Hello)
	if !ok {
		t.Errorf("first message %#v", m)
		return orders.Hello{}
	}
	send(ctx, c, orders.Welcome{Device: "r1", Contract: 1})
	return hello
}

func TestHelloAndOrderFlow(t *testing.T) {
	rt := &fakeRuntimes{}
	got := make(chan []session.Message, 1)
	var hello orders.Hello
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		hello = welcome(t, ctx, c)
		send(ctx, c, order("o1", time.Now().Add(time.Hour)))
		got <- []session.Message{next(t, ctx, c), next(t, ctx, c)}
		<-ctx.Done()
	})
	stop := start(t, client(t, h, rt, fakeAllow{}))
	msgs := <-got
	stop()

	want := orders.Hello{Version: "0.1.0", Contract: 1, Runtimes: []string{"orca"}, OS: runtime.GOOS + "/" + runtime.GOARCH,
		Allow: &orders.AllowSummary{Runtimes: []string{"orca"}, Repos: 2, Agents: []string{"claude"}}}
	if hello.Version != want.Version || hello.Contract != 1 || !slices.Equal(hello.Runtimes, want.Runtimes) || hello.OS != want.OS || hello.Allow.Repos != 2 {
		t.Fatalf("hello %#v", hello)
	}
	if h.header != "Bearer tok" {
		t.Fatalf("header %q", h.header)
	}
	if a, ok := msgs[0].(orders.Ack); !ok || a.Order != "o1" {
		t.Fatalf("first %#v", msgs[0])
	}
	r, ok := msgs[1].(orders.Result)
	if !ok || r.State != orders.ResultDone || r.Result.Session.ID != "t1" {
		t.Fatalf("second %#v", msgs[1])
	}
	if rt.count() != 1 {
		t.Fatal("runtime calls", rt.calls)
	}
}

func TestRuntimeErrorFails(t *testing.T) {
	rt := &fakeRuntimes{}
	got := make(chan session.Message, 2)
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		welcome(t, ctx, c)
		send(ctx, c, order("boom", time.Now().Add(time.Hour)))
		got <- next(t, ctx, c)
		got <- next(t, ctx, c)
		<-ctx.Done()
	})
	stop := start(t, client(t, h, rt, fakeAllow{}))
	<-got
	r := (<-got).(orders.Result)
	stop()
	if r.State != orders.ResultFailed || r.Result.Error != "orca broke" {
		t.Fatalf("%#v", r)
	}
}

func TestExpiredOrderNeverRuns(t *testing.T) {
	rt := &fakeRuntimes{}
	got := make(chan session.Message, 1)
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		welcome(t, ctx, c)
		send(ctx, c, order("o3", time.Now().Add(-time.Second)))
		got <- next(t, ctx, c)
		<-ctx.Done()
	})
	stop := start(t, client(t, h, rt, fakeAllow{}))
	m := <-got
	stop()
	if r, ok := m.(orders.Result); !ok || r.State != orders.ResultExpired || r.Result != nil {
		t.Fatalf("%#v", m)
	}
	if rt.count() != 0 {
		t.Fatal("an expired order ran")
	}
}

func TestHeldOrderNeverRuns(t *testing.T) {
	rt := &fakeRuntimes{}
	got := make(chan session.Message, 1)
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		welcome(t, ctx, c)
		held := order("o5", time.Now().Add(time.Hour))
		held.Order.State = orders.StateHeld
		send(ctx, c, held)
		send(ctx, c, order("o6", time.Now().Add(-time.Second)))
		got <- next(t, ctx, c)
		<-ctx.Done()
	})
	stop := start(t, client(t, h, rt, fakeAllow{}))
	m := <-got
	stop()
	if r, ok := m.(orders.Result); !ok || r.Order != "o6" {
		t.Fatalf("the held order sent a message: %#v", m)
	}
	if rt.count() != 0 {
		t.Fatal("a held order ran")
	}
}

func TestAllowListRefusalStartsNothing(t *testing.T) {
	rt := &fakeRuntimes{}
	got := make(chan session.Message, 2)
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		welcome(t, ctx, c)
		send(ctx, c, order("o2", time.Now().Add(time.Hour)))
		got <- next(t, ctx, c)
		o := order("o4", time.Now().Add(time.Hour))
		o.Order.Runtime = "oversire"
		send(ctx, c, o)
		got <- next(t, ctx, c)
		<-ctx.Done()
	})
	stop := start(t, client(t, h, rt, fakeAllow{refuse: "The allow list has no repo /w."}))
	first, second := (<-got).(orders.Result), (<-got).(orders.Result)
	stop()
	if first.State != orders.ResultFailed || first.Result.Error != "The allow list has no repo /w." {
		t.Fatalf("%#v", first)
	}
	if second.State != orders.ResultFailed || second.Result.Error != "This runner has no runtime oversire." {
		t.Fatalf("%#v", second)
	}
	if rt.count() != 0 {
		t.Fatal("a refused order ran")
	}
}

func TestResentFinishedOrderDoesNotRunTwice(t *testing.T) {
	rt := &fakeRuntimes{}
	got := make(chan session.Message, 3)
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		welcome(t, ctx, c)
		o := order("o1", time.Now().Add(time.Hour))
		send(ctx, c, o)
		got <- next(t, ctx, c)
		got <- next(t, ctx, c)
		send(ctx, c, o)
		got <- next(t, ctx, c)
		<-ctx.Done()
	})
	stop := start(t, client(t, h, rt, fakeAllow{}))
	<-got
	<-got
	again := <-got
	stop()
	if r, ok := again.(orders.Result); !ok || r.State != orders.ResultDone || r.Result.Session == nil {
		t.Fatalf("re-sent order gave %#v", again)
	}
	if rt.count() != 1 {
		t.Fatalf("runtime calls %v", rt.calls)
	}
}

func TestReconnectAfterDropAndFlushResult(t *testing.T) {
	rt := &fakeRuntimes{gate: make(chan struct{})}
	got := make(chan session.Message, 3)
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		welcome(t, ctx, c)
		if n == 1 {
			send(ctx, c, order("o1", time.Now().Add(time.Hour)))
			got <- next(t, ctx, c)
			c.Close(websocket.StatusGoingAway, "hibernate")
			close(rt.gate)
			return
		}
		got <- next(t, ctx, c)
		<-ctx.Done()
	})
	stop := start(t, client(t, h, rt, fakeAllow{}))
	ack := <-got
	r := <-got
	stop()
	if _, ok := ack.(orders.Ack); !ok {
		t.Fatalf("%#v", ack)
	}
	if res, ok := r.(orders.Result); !ok || res.Order != "o1" || res.State != orders.ResultDone {
		t.Fatalf("the result after the reconnect: %#v", r)
	}
	if h.count() < 2 {
		t.Fatal("no reconnect")
	}
}

func TestPingAndIgnoredFrames(t *testing.T) {
	pinged := make(chan bool, 1)
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		welcome(t, ctx, c)
		c.Write(ctx, websocket.MessageText, []byte("pong"))
		c.Write(ctx, websocket.MessageText, []byte(`{"type":"store","head":3}`))
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if string(data) == "ping" {
				pinged <- true
				<-ctx.Done()
				return
			}
		}
	})
	c := client(t, h, &fakeRuntimes{}, fakeAllow{})
	c.PingEvery = 20 * time.Millisecond
	stop := start(t, c)
	select {
	case <-pinged:
	case <-time.After(5 * time.Second):
		t.Fatal("no ping")
	}
	stop()
	if h.count() != 1 {
		t.Fatal("pong or an unknown type broke the connection")
	}
}

func TestRefusedStops(t *testing.T) {
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		next(t, ctx, c)
		send(ctx, c, orders.Refused{Reason: "This runner knows work-order schema 0.", Contracts: []int{2}})
		c.Close(websocket.StatusPolicyViolation, "refused")
	})
	err := client(t, h, &fakeRuntimes{}, fakeAllow{}).Run(context.Background())
	var refused *RefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "Update the runner") {
		t.Fatalf("got %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if h.count() != 1 {
		t.Fatalf("%d connects after refused", h.count())
	}
}

func TestUnauthorizedStops(t *testing.T) {
	h := newFakeHub(t, http.StatusUnauthorized, nil)
	err := client(t, h, &fakeRuntimes{}, fakeAllow{}).Run(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("got %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if h.count() != 1 {
		t.Fatalf("%d connects after 401", h.count())
	}
}

func TestBadOrderFails(t *testing.T) {
	got := make(chan session.Message, 1)
	h := newFakeHub(t, 0, func(ctx context.Context, c *websocket.Conn, n int) {
		welcome(t, ctx, c)
		// An order with no body has no ID for an answer.
		c.Write(ctx, websocket.MessageText, []byte(`{"type":"order"}`))
		c.Write(ctx, websocket.MessageText, []byte(`{"type":"order","order":null}`))
		c.Write(ctx, websocket.MessageText, []byte(`{"type":"order","order":{"id":"o9","op":"shell","payload":{"cmd":"x"}}}`))
		got <- next(t, ctx, c)
		<-ctx.Done()
	})
	rt := &fakeRuntimes{}
	stop := start(t, client(t, h, rt, fakeAllow{}))
	m := <-got
	stop()
	if r, ok := m.(orders.Result); !ok || r.Order != "o9" || r.State != orders.ResultFailed {
		t.Fatalf("%#v", m)
	}
	if rt.count() != 0 {
		t.Fatal("a bad order ran")
	}
}

func TestConnectURL(t *testing.T) {
	if got := ConnectURL("https://hub.example/"); got != "wss://hub.example/v1/connect" {
		t.Fatal(got)
	}
	if got := ConnectURL("http://127.0.0.1:8787"); got != "ws://127.0.0.1:8787/v1/connect" {
		t.Fatal(got)
	}
}

func TestJournalKeepsTheLast500(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")
	j := OpenJournal(path)
	for i := range JournalSize + 5 {
		j.Put(orders.Result{Order: "o" + string(rune('a'+i%26)) + strings.Repeat("x", i/26), State: orders.ResultDone}, session.OpSessionStart)
	}
	j = OpenJournal(path)
	if len(j.entries) != JournalSize {
		t.Fatal(len(j.entries))
	}
	if _, ok := j.Get("oa"); ok {
		t.Fatal("the oldest entry stays")
	}
}

func TestJournalKeepsReadsInMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")
	j := OpenJournal(path)
	j.Put(orders.Result{Order: "start", State: orders.ResultDone}, session.OpSessionStart)
	j.Put(orders.Result{Order: "read", State: orders.ResultDone}, session.OpSessionRead)
	j.Put(orders.Result{Order: "history", State: orders.ResultDone}, session.OpSessionHistory)
	if _, ok := j.Get("read"); !ok {
		t.Fatal("a read is not in memory")
	}
	if n := len(j.Unsent()); n != 3 {
		t.Fatal(n)
	}
	j.MarkSent("read")
	if n := len(j.Unsent()); n != 2 {
		t.Fatal(n)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), `"start"`) || strings.Contains(string(b), `"read"`) || strings.Contains(string(b), `"history"`) {
		t.Fatalf("%s %v", b, err)
	}
	for i := range readSize + 5 {
		j.Put(orders.Result{Order: fmt.Sprint("r", i)}, session.OpSessionRead)
	}
	if _, ok := j.Get("r0"); ok || len(j.reads) != readSize {
		t.Fatal(len(j.reads))
	}
}

func TestJournalDropsOldReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")
	old := `[{"result":{"order":"r","state":"done","result":{"lines":["a"]}},"sent":true},
		{"result":{"order":"s","state":"done","result":{"paneKey":"p"}},"sent":true}]`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	j := OpenJournal(path)
	if _, ok := j.Get("r"); ok || len(j.entries) != 1 {
		t.Fatalf("%+v", j.entries)
	}
}

func TestJournalParallelWritesKeepTheLastState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")
	j := OpenJournal(path)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() { j.Put(orders.Result{Order: fmt.Sprint("o", i)}, session.OpSessionStart) })
	}
	wg.Wait()
	if n := len(OpenJournal(path).entries); n != 40 {
		t.Fatal(n)
	}
}

func runnerSession(id string, state session.RunnerSessionState, at time.Time) session.RunnerSession {
	return session.RunnerSession{
		ID: id, Runner: "r1", Order: "o1", Agent: "claude", Repo: "/w", State: state, StartedAt: at, UpdatedAt: at,
		Session: session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "local"}, ID: "w/ENG-4"}, ID: id},
	}
}

func TestSessionReportsAndResendAfterWelcome(t *testing.T) {
	got := make(chan session.Message, 8)
	var c *Client
	at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	h := newFakeHub(t, 0, func(ctx context.Context, conn *websocket.Conn, n int) {
		welcome(t, ctx, conn)
		switch n {
		case 1:
			got <- next(t, ctx, conn)
			c.Report(runnerSession("s-1", session.SessionWorking, at.Add(time.Second)))
			got <- next(t, ctx, conn)
			conn.Close(websocket.StatusGoingAway, "hibernate")
		case 2:
			got <- next(t, ctx, conn)
			c.Report(runnerSession("s-1", session.SessionDone, at.Add(2*time.Second)))
			got <- next(t, ctx, conn)
			conn.Close(websocket.StatusGoingAway, "hibernate")
		case 3:
			ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
			if _, data, err := conn.Read(ctx); err == nil && string(data) != "ping" {
				got <- session.Unknown{Kind: string(data)}
			}
			<-ctx.Done()
		}
	})
	c = client(t, h, &fakeRuntimes{}, fakeAllow{})
	c.Report(runnerSession("s-1", session.SessionQueued, at))
	stop := start(t, c)
	var states []session.RunnerSessionState
	for range 4 {
		select {
		case m := <-got:
			s, ok := m.(orders.Session)
			if !ok || s.Session.ID != "s-1" {
				t.Fatalf("got %#v", m)
			}
			states = append(states, s.Session.State)
		case <-time.After(5 * time.Second):
			t.Fatal("no session frame")
		}
	}
	for h.count() < 3 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond)
	stop()
	want := []session.RunnerSessionState{session.SessionQueued, session.SessionWorking, session.SessionWorking, session.SessionDone}
	if !slices.Equal(states, want) {
		t.Fatalf("states %v, want %v", states, want)
	}
	select {
	case m := <-got:
		t.Fatalf("a sent done session went out again: %#v", m)
	default:
	}
}

func TestPathsReportWaitsForWelcomeAndKeepsTheLatest(t *testing.T) {
	got := make(chan session.Message, 4)
	item := session.ItemRef{Project: session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "ocral"}, ID: "p1"}, ID: "i1", Key: "ENG-1", URL: "u"}
	at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	h := newFakeHub(t, 0, func(ctx context.Context, conn *websocket.Conn, n int) {
		welcome(t, ctx, conn)
		got <- next(t, ctx, conn)
		<-ctx.Done()
	})
	c := client(t, h, &fakeRuntimes{}, fakeAllow{})
	c.ReportPaths("o1", session.NewItemPaths(item, []string{"a.go"}, at))
	c.ReportPaths("o1", session.NewItemPaths(item, []string{"a.go", "b.go"}, at.Add(time.Second)))
	stop := start(t, c)
	defer stop()
	select {
	case m := <-got:
		p, ok := m.(orders.Paths)
		if !ok || p.Order != "o1" || !slices.Equal(p.Paths.Paths, []string{"a.go", "b.go"}) {
			t.Fatalf("got %#v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no paths frame")
	}
}

func TestReportsPostTheReport(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/alerts/report" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		w.WriteHeader(status)
		w.Write([]byte(`{"settings":{"enabled":true,"requests":["plan"],"includeText":false},"everySec":60,"outcomes":[],"cursor":7}`))
	}))
	defer srv.Close()
	h := NewReports(srv.URL+"/", "tok")
	ans, err := h.Report(context.Background(), alerts.WaitReport{Machine: "mbp", At: time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)})
	if err != nil || ans.Cursor != 7 || !ans.Settings.Enabled {
		t.Fatal(ans, err)
	}
	status = http.StatusUnauthorized
	if _, err := h.Report(context.Background(), alerts.WaitReport{}); !errors.Is(err, alerts.ErrUnauthorized) {
		t.Fatal(err)
	}
	status = http.StatusForbidden
	if _, err := h.Report(context.Background(), alerts.WaitReport{}); !errors.Is(err, alerts.ErrRefused) {
		t.Fatal(err)
	}
}
