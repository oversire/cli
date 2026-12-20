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

	"github.com/oversire/cli/appcall"
	"github.com/oversire/cli/config"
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
	paths     config.Paths
	connected atomic.Bool
	reaches   atomic.Bool // WaitConnected result
	exists    map[string]bool
	now       time.Time
	nowMu     sync.Mutex
}

// newRig makes an opener with an app in /Applications. A test with no app clears r.exists.
func newRig(t *testing.T, goos string) *rig {
	t.Helper()
	r := &rig{run: &fakeRun{}, rows: &fakeRows{}, paths: config.Paths{Dir: t.TempDir()},
		exists: map[string]bool{"/Applications/OverSire.app": true}}
	r.reaches.Store(true)
	r.now = time.Date(2026, 12, 9, 0, 17, 0, 0, time.UTC)
	r.op = New(Options{
		Paths: r.paths, GOOS: goos, Run: r.run, Rows: r.rows, Machine: "mbp", Wait: 20 * time.Millisecond,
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

func (r *rig) setAuto(t *testing.T, on bool) {
	t.Helper()
	if err := r.paths.SaveConfig(config.Config{App: &config.AppConfig{AutoOpen: &on}}); err != nil {
		t.Fatal(err)
	}
}

var itemCreate = wire.AppCall{Action: "item.create", Args: json.RawMessage(`{"title":"Secret title"}`), Command: "item create", Agent: "claude s1"}

func TestOpenForSharesOneOpen(t *testing.T) {
	r := newRig(t, "darwin")
	r.run.hold = make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- r.op.OpenFor(context.Background(), itemCreate) }()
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

func TestOpenForConnectedDoesNothing(t *testing.T) {
	r := newRig(t, "darwin")
	r.connected.Store(true)
	if err := r.op.OpenFor(context.Background(), itemCreate); err != nil || r.run.count() != 0 {
		t.Fatal(err, r.run.count())
	}
}

func TestOpenForOffGivesNoApp(t *testing.T) {
	r := newRig(t, "darwin")
	r.setAuto(t, false)
	if err := r.op.OpenFor(context.Background(), itemCreate); !errors.Is(err, appcall.ErrNoApp) {
		t.Fatal(err)
	}
	if r.run.count() != 0 || len(r.rows.rows) != 0 {
		t.Fatal("it ran")
	}
}

func TestOpenForNotMacGivesNoApp(t *testing.T) {
	for _, goos := range []string{"", "linux"} {
		r := newRig(t, goos)
		if err := r.op.OpenFor(context.Background(), itemCreate); !errors.Is(err, appcall.ErrNoApp) || r.run.count() != 0 {
			t.Fatal(goos, err)
		}
		if r.op.State().CanOpen {
			t.Fatal("canOpen on " + goos)
		}
	}
}

func TestOpenForTimeout(t *testing.T) {
	r := newRig(t, "darwin")
	r.reaches.Store(false)
	err := r.op.OpenFor(context.Background(), itemCreate)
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

func TestOpenForOpenFails(t *testing.T) {
	r := newRig(t, "darwin")
	r.run.err = errors.New("exit 1")
	err := r.op.OpenFor(context.Background(), itemCreate)
	if !errors.Is(err, ErrOpenFailed) || errors.Is(err, ErrNotFound) || err.Error() != "The OverSire app did not open. Open it, then try again." {
		t.Fatal(err)
	}
	var p map[string]any
	json.Unmarshal(r.rows.rows[0].Payload, &p)
	if len(r.rows.rows) != 1 || p["result"] != "failed" || r.rows.rows[0].Summary != "The OverSire app did not open for oversire item create." {
		t.Fatal(r.rows.rows)
	}
}

func TestOpenForNoAppRefusesAtOnce(t *testing.T) {
	r := newRig(t, "darwin")
	r.exists = map[string]bool{}
	err := r.op.OpenFor(context.Background(), itemCreate)
	if !errors.Is(err, ErrNotFound) || !errors.Is(err, appcall.ErrNotOnMac) || err.Error() != "The OverSire app is not on this Mac. Install it, then try again." {
		t.Fatal(err)
	}
	if s := r.op.State(); r.run.count() != 0 || len(r.rows.rows) != 0 || s.Last != nil || s.Opening {
		t.Fatalf("%d runs, %d rows, %+v", r.run.count(), len(r.rows.rows), s)
	}
}

func TestOpenForNoAppWinsOverAutoOpenOff(t *testing.T) {
	r := newRig(t, "darwin")
	r.exists = map[string]bool{}
	r.setAuto(t, false)
	err := r.op.OpenFor(context.Background(), itemCreate)
	if !errors.Is(err, ErrNotFound) || errors.Is(err, appcall.ErrNoApp) || r.run.count() != 0 {
		t.Fatal(err)
	}
}

func TestOpenForPrefersApplications(t *testing.T) {
	var calls [][]string
	for _, app := range []string{"/Applications/OverSire.app", "/Users/x/Applications/OverSire.app", ""} {
		r := newRig(t, "darwin")
		r.exists = map[string]bool{}
		if app != "" {
			r.exists[app] = true
		}
		err := r.op.OpenFor(context.Background(), itemCreate)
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

func TestRowNamesCommandNotArgs(t *testing.T) {
	r := newRig(t, "darwin")
	if err := r.op.OpenFor(context.Background(), itemCreate); err != nil {
		t.Fatal(err)
	}
	d := r.rows.rows[0]
	if d.Kind != wire.KindAppOpened || d.ActorType != wire.ActorSystem || d.Actor != "auto-open" || d.Via != "daemon" {
		t.Fatalf("%+v", d)
	}
	if d.Summary != "Opened the OverSire app for oversire item create. Ready in 6 s." || strings.Contains(string(d.Payload)+d.Summary, "Secret") {
		t.Fatal(d.Summary, string(d.Payload))
	}
	if d.ID != "appopen:mbp:1796775420000" {
		t.Fatal(d.ID)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if p := cat.Problems(d); len(p) > 0 {
		t.Fatal(p)
	}
}

func TestSettingIsLive(t *testing.T) {
	r := newRig(t, "darwin")
	if _, err := r.op.SetAutoOpen(wire.AppOpenSettings{AutoOpen: false}); err != nil {
		t.Fatal(err)
	}
	if err := r.op.OpenFor(context.Background(), itemCreate); !errors.Is(err, appcall.ErrNoApp) {
		t.Fatal(err)
	}
	// A hand edit of config.json applies with no restart.
	r.setAuto(t, true)
	if err := r.op.OpenFor(context.Background(), itemCreate); err != nil || r.run.count() != 1 {
		t.Fatal(err, r.run.count())
	}
}

func TestPutWritesSettingsChangedOnChange(t *testing.T) {
	r := newRig(t, "darwin")
	set := func(on bool, via string) wire.AppOpenState {
		s, err := r.op.SetAutoOpen(wire.AppOpenSettings{AutoOpen: on, Via: via})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := set(false, "app@mbp"); s.AutoOpen {
		t.Fatal(s)
	}
	if len(r.rows.rows) != 1 {
		t.Fatal(r.rows.rows)
	}
	d := r.rows.rows[0]
	if d.Kind != "settings.changed" || d.ActorType != wire.ActorHuman || d.Via != "app@mbp" {
		t.Fatalf("%+v", d)
	}
	var p map[string]any
	json.Unmarshal(d.Payload, &p)
	if p["section"] != "startup" || p["from"] != "mbp" || !slices.Equal(p["keys"].([]any), []any{"autoOpen"}) {
		t.Fatal(p)
	}
	cat, _ := wire.LoadEventCatalog()
	if pr := cat.Problems(d); len(pr) > 0 {
		t.Fatal(pr)
	}
	set(false, "cli")
	if len(r.rows.rows) != 1 {
		t.Fatal("off to off wrote a row")
	}
	set(true, "")
	if len(r.rows.rows) != 2 || r.rows.rows[1].Via != "cli" {
		t.Fatal(r.rows.rows)
	}
}

func TestStateKeepsLast(t *testing.T) {
	r := newRig(t, "darwin")
	if r.op.State().Last != nil {
		t.Fatal("last before an open")
	}
	r.op.OpenFor(context.Background(), itemCreate)
	s := r.op.State()
	if s.Last == nil || s.Last.Command != "item create" || s.Last.Result != wire.AppOpenOK || s.Last.WaitMs != 6000 || s.Last.Agent != "claude s1" || !s.Connected {
		t.Fatalf("%+v", s)
	}
}

func TestOpenCommandOpensWhenOff(t *testing.T) {
	r := newRig(t, "darwin")
	r.setAuto(t, false)
	s, err := r.op.Open(context.Background(), wire.AppOpenRequest{Command: "app open", Agent: "claude s1"})
	if err != nil || !s.Connected || r.run.count() != 1 {
		t.Fatal(s, err)
	}
	d := r.rows.rows[0]
	if d.ActorType != wire.ActorAgent || d.Actor != "claude s1" || d.Via != "cli" {
		t.Fatalf("%+v", d)
	}
	r = newRig(t, "linux")
	if _, err := r.op.Open(context.Background(), wire.AppOpenRequest{}); !errors.Is(err, ErrCannotOpen) {
		t.Fatal(err)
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
	for _, tc := range [][2]string{{"GET", "/v1/app"}, {"PUT", "/v1/app/settings"}, {"POST", "/v1/app/open"}} {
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
	if code, body := do("PUT", "/v1/app/settings", `{"autoOpen":false,"via":"cli"}`); code != 200 || !strings.Contains(body, `"autoOpen":false`) {
		t.Fatal(code, body)
	}
	if code, _ := do("PUT", "/v1/app/settings", `{"autoOpen":false,"x":1}`); code != 400 {
		t.Fatal(code)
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

func TestOpenForARemoteCallOpensTheApp(t *testing.T) {
	r := newRig(t, "darwin")
	call := itemCreate
	call.Client = &wire.MemberCaller{Machine: "mba", Name: "oversire CLI on mba", Device: "D9"}
	if err := r.op.OpenFor(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	if r.run.count() != 1 || len(r.rows.rows) != 1 {
		t.Fatalf("%d runs, %d rows", r.run.count(), len(r.rows.rows))
	}
	d := r.rows.rows[0]
	var p map[string]any
	json.Unmarshal(d.Payload, &p)
	if p["client"] != "mba" || p["trigger"] != "app-call" {
		t.Fatal(string(d.Payload))
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if pr := cat.Problems(d); len(pr) > 0 {
		t.Fatal(pr)
	}
}
