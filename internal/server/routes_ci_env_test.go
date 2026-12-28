package server_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/server"
)

var ciT0 = checkstest.T0()

// ciEnv is a feed, a book and an index on them. online is the answer of the online func.
type ciEnv struct {
	t      *testing.T
	feed   *checkstest.Feed
	book   *ci.Book
	x      *ci.Index
	clk    *clock
	mu     sync.Mutex
	online bool
}

func (e *ciEnv) isOnline() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.online
}

func (e *ciEnv) setOnline(v bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.online = v
}

func newCIEnv(t *testing.T) *ciEnv {
	t.Helper()
	e := &ciEnv{t: t, feed: checkstest.NewFeed(), clk: &clock{t: ciT0}, online: true}
	db := fleettest.DB(t, t.TempDir())
	if err := ci.MoveBook(t.Context(), t.TempDir(), db, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	e.book = ci.NewBook(db, e.clk.now)
	e.x = ci.NewIndex(e.feed, e.book, e.isOnline, e.clk.now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.x.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return e
}

// put writes docs to the feed and waits until the index has them.
func (e *ciEnv) put(docs ...checks.FeedDoc) {
	e.t.Helper()
	changed := e.x.Changed()
	e.feed.Put(docs...)
	e.x.Wake()
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		e.t.Fatal("the index did not read the feed")
	}
}

// ciRan is one app call of the CI.
type ciRan struct {
	Who    event.Actor
	Action string
	Args   json.RawMessage
	Agent  string
}

// ciCaller answers the app calls of a test. It records them.
type ciCaller struct {
	mu    sync.Mutex
	calls []ciRan
	reply func(c ciRan) (ci.CallResult, error)
}

func (f *ciCaller) Command(_ context.Context, who event.Actor, id, agent string, args json.RawMessage) (ci.CallResult, error) {
	c := ciRan{who, id, args, agent}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	reply := f.reply
	f.mu.Unlock()
	if reply == nil {
		return ci.CallResult{OK: true}, nil
	}
	return reply(c)
}

func (f *ciCaller) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c.Action)
	}
	return out
}

func okData(v any) func(ciRan) (ci.CallResult, error) {
	return func(ciRan) (ci.CallResult, error) {
		b, _ := json.Marshal(v)
		return ci.CallResult{OK: true, Data: b}, nil
	}
}

// appSays is an app call that did not succeed.
func appSays(res ci.CallResult) func(ciRan) (ci.CallResult, error) {
	return func(ciRan) (ci.CallResult, error) { return res, nil }
}

// ciReader is the daemon reader. It records its calls.
type ciReader struct {
	mu     sync.Mutex
	active bool
	calls  []string
}

func (f *ciReader) record(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *ciReader) Active() bool { return f.active }

func (f *ciReader) Refresh(context.Context, string) error { f.record("ci.refresh"); return nil }

func (f *ciReader) Jobs(context.Context, string, string, int) (checks.CIJobsDoc, error) {
	f.record("ci.jobs")
	return checks.CIJobsDoc{}, nil
}

func (f *ciReader) Log(context.Context, string, string) (string, error) {
	f.record("ci.log")
	return "2026-11-21T14:00:00Z ##[group]x\n2026-11-21T14:00:01Z \x1b[31mboom\x1b[0m\n", nil
}

func (f *ciReader) Workflows(context.Context, string) (checks.CIWorkflows, error) {
	f.record("ci.workflows")
	return checks.CIWorkflows{}, nil
}

func (f *ciReader) Watch([]checks.CIWatch) { f.record("ci.watches") }

// ciAPI is the routes of a ciEnv behind an httptest server.
type ciAPI struct {
	*ciEnv
	calls *ciCaller
	desk  *ci.Desk
	logs  *ci.Logs
	read  *ciReader
	srv   *httptest.Server
	open  map[string]int // open findings by repo
}

func ciSelf() fleet.GroupMember { return fleet.GroupMember{Machine: "mbp"} }

func newCIAPI(t *testing.T) *ciAPI {
	t.Helper()
	a := &ciAPI{ciEnv: newCIEnv(t), calls: &ciCaller{}, read: &ciReader{}, open: map[string]int{}}
	lim := ci.NewLimiter(20*time.Second, a.clk.now)
	a.logs = ci.NewLogs(a.book, a.x, a.calls, a.read, lim, ciSelf)
	a.desk = ci.NewDesk(a.x, a.calls, a.read, lim, ciSelf, func(repo string) int { return a.open[repo] })
	a.desk.FreshWait = 20 * time.Millisecond
	a.srv = httptest.NewServer(a.mux())
	t.Cleanup(a.srv.Close)
	return a
}

func (a *ciAPI) mux() http.Handler {
	return ciMux(server.NewCI(a.x, a.desk, a.logs).Routes(server.NewForward(homeIs{machine: "mbp", home: "mbp"}, http.DefaultClient)))
}

func ciMux(routes []server.Route) *http.ServeMux {
	mux := http.NewServeMux()
	for _, r := range routes {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	return mux
}

func (a *ciAPI) get(path string) (int, []byte, http.Header) {
	a.t.Helper()
	resp, err := http.Get(a.srv.URL + path)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

// getJSON expects status want and decodes the body into v.
func (a *ciAPI) getJSON(path string, want int, v any) {
	a.t.Helper()
	code, b, _ := a.get(path)
	if code != want {
		a.t.Fatalf("GET %s: %d %s, want %d", path, code, b, want)
	}
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			a.t.Fatalf("GET %s: %v: %s", path, err, b)
		}
	}
}

func (a *ciAPI) errText(path string, want int) string {
	a.t.Helper()
	var e struct{ Error string }
	a.getJSON(path, want, &e)
	return e.Error
}

// ciSeeded gives an api with a tracked repo o/r and a running run on main.
func ciSeeded(t *testing.T) *ciAPI {
	t.Helper()
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", checkstest.Run("9001", "test", "in_progress", "", checkstest.SHA1, "main")))
	return a
}
