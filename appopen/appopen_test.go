package appopen

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type fakeRun struct {
	mu    sync.Mutex
	calls [][]string
	err   error
	hold  chan struct{}
}

func (r *fakeRun) Run(ctx context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string{exe}, args...))
	r.mu.Unlock()
	if r.hold != nil {
		<-r.hold
	}
	return nil, nil, r.err
}

func (r *fakeRun) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

type fakeRows struct {
	mu   sync.Mutex
	rows []wire.EventDraft
}

func (r *fakeRows) AddFor(_ wire.DaemonSession, d wire.EventDraft) {
	r.mu.Lock()
	r.rows = append(r.rows, d)
	r.mu.Unlock()
}

type rig struct {
	op        *Opener
	run       *fakeRun
	rows      *fakeRows
	connected atomic.Bool
	reaches   atomic.Bool // WaitConnected result
	exists    map[string]bool
	now       time.Time
	nowMu     sync.Mutex
}

// newRig makes an opener with an app in /Applications. A test with no app clears r.exists.
func newRig(t *testing.T, goos string) *rig {
	t.Helper()
	r := &rig{run: &fakeRun{}, rows: &fakeRows{},
		exists: map[string]bool{"/Applications/OverSire.app": true}}
	r.reaches.Store(true)
	r.now = time.Date(2026, 12, 9, 0, 17, 0, 0, time.UTC)
	r.op = New(Options{
		GOOS: goos, Run: r.run, Rows: r.rows, Machine: "mbp", Wait: 20 * time.Millisecond,
		Connected: r.connected.Load,
		WaitConnected: func(context.Context) bool {
			if r.reaches.Load() {
				r.connected.Store(true)
				r.nowMu.Lock()
				r.now = r.now.Add(6 * time.Second)
				r.nowMu.Unlock()
				return true
			}
			return false
		},
		Now:    func() time.Time { r.nowMu.Lock(); defer r.nowMu.Unlock(); return r.now },
		Apps:   []string{"/Applications/OverSire.app", "/Users/x/Applications/OverSire.app"},
		Exists: func(p string) bool { return r.exists[p] },
	})
	return r
}

var itemCreate = wire.AppOpenRequest{Command: "item create", Agent: "claude s1"}

func (r *rig) open() error {
	_, err := r.op.Open(context.Background(), itemCreate, "")
	return err
}

func TestOpenSharesOneOpen(t *testing.T) {
	r := newRig(t, "darwin")
	r.run.hold = make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- r.open() }()
	}
	for i := 0; r.run.count() == 0 && i < 200; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if !r.op.State().Opening {
		t.Fatal("not opening")
	}
	close(r.run.hold)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if r.run.count() != 1 || len(r.rows.rows) != 1 {
		t.Fatalf("%d runs, %d rows", r.run.count(), len(r.rows.rows))
	}
	if r.op.State().Opening {
		t.Fatal("still opening")
	}
}

func TestOpenTimeout(t *testing.T) {
	r := newRig(t, "darwin")
	r.reaches.Store(false)
	err := r.open()
	if !errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err.Error() != "The OverSire app did not connect in 30 s. Open it, then try again." {
		t.Fatal(err)
	}
	var p map[string]any
	json.Unmarshal(r.rows.rows[0].Payload, &p)
	if len(r.rows.rows) != 1 || p["result"] != "timeout" {
		t.Fatal(r.rows.rows)
	}
}

func TestOpenOpenFails(t *testing.T) {
	r := newRig(t, "darwin")
	r.run.err = errors.New("exit 1")
	err := r.open()
	if !errors.Is(err, ErrOpenFailed) || errors.Is(err, ErrNotFound) || err.Error() != "The OverSire app did not open. Open it, then try again." {
		t.Fatal(err)
	}
	var p map[string]any
	json.Unmarshal(r.rows.rows[0].Payload, &p)
	if len(r.rows.rows) != 1 || p["result"] != "failed" || r.rows.rows[0].Summary != "The OverSire app did not open for oversire item create." {
		t.Fatal(r.rows.rows)
	}
}

func TestOpenNoAppRefusesAtOnce(t *testing.T) {
	r := newRig(t, "darwin")
	r.exists = map[string]bool{}
	err := r.open()
	if !errors.Is(err, ErrNotFound) || err.Error() != "The OverSire app is not on this Mac. Install it, then try again." {
		t.Fatal(err)
	}
	if s := r.op.State(); r.run.count() != 0 || len(r.rows.rows) != 0 || s.Last != nil || s.Opening {
		t.Fatalf("%d runs, %d rows, %+v", r.run.count(), len(r.rows.rows), s)
	}
}

func TestOpenPrefersApplications(t *testing.T) {
	var calls [][]string
	for _, app := range []string{"/Applications/OverSire.app", "/Users/x/Applications/OverSire.app", ""} {
		r := newRig(t, "darwin")
		r.exists = map[string]bool{}
		if app != "" {
			r.exists[app] = true
		}
		err := r.open()
		calls = append(calls, r.run.calls...)
		if app == "" {
			// No app at a known path: the daemon runs no open.
			if !errors.Is(err, ErrNotFound) || r.run.count() != 0 {
				t.Fatal(err, r.run.count())
			}
			continue
		}
		if err != nil || r.run.count() != 1 {
			t.Fatal(app, err, r.run.count())
		}
		if got := strings.Join(r.run.calls[0], " "); got != "open -g "+app+" --args --background" {
			t.Fatal(got)
		}
	}
	// No call asks LaunchServices for the bundle id.
	for _, c := range calls {
		if slices.Contains(c, "-b") {
			t.Fatal(c)
		}
	}
}

// The row names the command and the caller: a human or an agent, on this Mac or with a paired CLI.
func TestOpenRow(t *testing.T) {
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		agent, client string
		actorType     wire.ActorType
		via           string
	}{
		{"claude s1", "", wire.ActorAgent, "cli"},
		{"", "mba", wire.ActorHuman, "cli@mba"},
	} {
		r := newRig(t, "darwin")
		if _, err := r.op.Open(context.Background(), wire.AppOpenRequest{Command: "app open", Agent: tc.agent}, tc.client); err != nil {
			t.Fatal(err)
		}
		d := r.rows.rows[0]
		if d.Kind != wire.KindAppOpened || d.ActorType != tc.actorType || d.Actor != tc.agent || d.Via != tc.via {
			t.Fatalf("%+v", d)
		}
		if d.Summary != "Opened the OverSire app for oversire app open. Ready in 6 s." || d.ID != "appopen:mbp:1796775420000" {
			t.Fatal(d.Summary, d.ID)
		}
		if p := cat.Problems(d); len(p) > 0 {
			t.Fatal(p)
		}
	}
}

func TestOpenNeedsMac(t *testing.T) {
	for _, goos := range []string{"", "linux"} {
		r := newRig(t, goos)
		if err := r.open(); !errors.Is(err, ErrCannotOpen) || r.run.count() != 0 || r.op.State().CanOpen {
			t.Fatal(goos, err)
		}
	}
}

func TestOpenConnectedDoesNothing(t *testing.T) {
	r := newRig(t, "darwin")
	r.connected.Store(true)
	if err := r.open(); err != nil || r.run.count() != 0 {
		t.Fatal(err, r.run.count())
	}
}

func TestStateKeepsLast(t *testing.T) {
	r := newRig(t, "darwin")
	if r.op.State().Last != nil {
		t.Fatal("last before an open")
	}
	r.open()
	s := r.op.State()
	if s.Last == nil || s.Last.Command != "item create" || s.Last.Result != wire.AppOpenOK || s.Last.WaitMs != 6000 || s.Last.Agent != "claude s1" || !s.Connected {
		t.Fatalf("%+v", s)
	}
}

func TestRoutesLoopbackOnly(t *testing.T) {
	r := newRig(t, "darwin")
	loopMux, netMux := http.NewServeMux(), http.NewServeMux()
	for _, rt := range r.op.Routes() {
		if rt.Access != server.LoopbackOnly {
			t.Errorf("%s is not loopback only", rt.Pattern)
		}
		loopMux.HandleFunc(rt.Pattern, rt.Handle)
		if rt.Access != server.LoopbackOnly {
			netMux.HandleFunc(rt.Pattern, rt.Handle)
		}
	}
	net := httptest.NewServer(netMux)
	defer net.Close()
	for _, tc := range [][2]string{{"GET", "/v1/app"}, {"POST", "/v1/app/open"}} {
		req, _ := http.NewRequest(tc[0], net.URL+tc[1], strings.NewReader("{}"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s on Tailscale: %d", tc[0], tc[1], resp.StatusCode)
		}
	}
	loop := httptest.NewServer(loopMux)
	defer loop.Close()
	do := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, loop.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b strings.Builder
		buf := make([]byte, 512)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return resp.StatusCode, b.String()
	}
	if code, body := do("GET", "/v1/app", ""); code != 200 || !strings.Contains(body, `"canOpen":true`) {
		t.Fatal(code, body)
	}
	if code, body := do("POST", "/v1/app/open", ""); code != 200 || !strings.Contains(body, `"connected":true`) {
		t.Fatal(code, body)
	}
	r.connected.Store(false)
	r.reaches.Store(false)
	if code, body := do("POST", "/v1/app/open", `{"command":"app open"}`); code != 503 || !strings.Contains(body, "did not connect in 30 s") {
		t.Fatal(code, body)
	}
}

func TestOpenRouteNoAppIs503(t *testing.T) {
	r := newRig(t, "darwin")
	r.exists = map[string]bool{}
	mux := http.NewServeMux()
	for _, rt := range r.op.Routes() {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/v1/app/open", "application/json", strings.NewReader(`{"command":"app open"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "The OverSire app is not on this Mac.") {
		t.Fatal(resp.StatusCode, string(body))
	}
	if r.run.count() != 0 || len(r.rows.rows) != 0 {
		t.Fatalf("%d runs, %d rows", r.run.count(), len(r.rows.rows))
	}
}

func TestStateCanOpenNeedsAnApp(t *testing.T) {
	r := newRig(t, "darwin")
	r.exists = map[string]bool{}
	if r.op.State().CanOpen {
		t.Fatal("canOpen with no app and no app connected")
	}
	r.exists["/Applications/OverSire.app"] = true
	if !r.op.State().CanOpen {
		t.Fatal("canOpen is false with an app in /Applications")
	}
	// A dev app outside Applications keeps the toggle on when it is connected.
	r.exists = map[string]bool{}
	r.connected.Store(true)
	if !r.op.State().CanOpen {
		t.Fatal("canOpen is false with an app connected")
	}
}
