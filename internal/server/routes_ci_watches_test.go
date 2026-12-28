package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	agentpkg "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

// newCIWatches gives the watches of a home that tracks o/r with a running run on main and its PR.
func newCIWatches(t *testing.T) (*ciAPI, *ci.Watches) {
	t.Helper()
	a := ciSeeded(t)
	a.put(checkstest.Doc("code.prs", "o/r", checks.CIPRsDoc{PRs: []checks.CIPullRef{{Number: 212, HeadRefName: "feat", HeadSha: checkstest.SHA1}}}))
	w := ci.NewWatches(a.x, a.clk.now)
	w.Reader = &ciReader{}
	return a, w
}

func watchRoutes(w *ci.Watches, machine string, fwd *server.Forward) []server.Route {
	return server.NewCIWatches(w, func() string { return machine }).Routes(fwd)
}

// notifyHome is the sessions, the sender and the home of a Notifier. Its CI runs and never ends.
type notifyHome struct {
	mu  sync.Mutex
	err error
}

func (*notifyHome) Get(id string) (session.DaemonSession, bool) {
	runtimes := map[string]string{"s1": agentpkg.RuntimeOversire, "c1": agentpkg.RuntimeCLI}
	r, ok := runtimes[id]
	return session.DaemonSession{ID: id, Runtime: r}, ok
}

func (*notifyHome) CanSend(s session.DaemonSession) bool { return s.Runtime != agentpkg.RuntimeCLI }

func (*notifyHome) Deliver(context.Context, session.DaemonSession, string) error { return nil }

func (*notifyHome) Wait(ctx context.Context, _ ci.WaitQuery) (checks.CIRollup, error) {
	return checks.CIRollup{Repo: "o/r", State: checks.CIRunning, Rev: "r1"}, ctx.Err()
}

func (h *notifyHome) AddWatch(context.Context, checks.CIWatchRequest) (checks.CIWatchAnswer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return checks.CIWatchAnswer{}, h.err
}

func (h *notifyHome) fail(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.err = err
}

func TestWatchesRoutes(t *testing.T) {
	_, w := newCIWatches(t)
	mux := http.NewServeMux()
	for _, r := range watchRoutes(w, "mbp", server.NewForward(homeIs{machine: "mbp", home: "mbp"}, http.DefaultClient)) {
		mux.HandleFunc(r.Pattern, func(rw http.ResponseWriter, req *http.Request) {
			// A member caller on a daemon credential.
			r.Handle(rw, req.WithContext(server.WithCaller(req.Context(), server.Caller{DeviceID: "d1", Kind: string(fleet.DeviceDaemon), Machine: "mba"})))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	post := func(body string) (int, string) {
		resp, err := http.Post(srv.URL+"/v1/ci/watches", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		_, _ = b.ReadFrom(resp.Body)
		return resp.StatusCode, b.String()
	}
	code, body := post(`{"repo":"o/r","ref":"#212"}`)
	var ans checks.CIWatchAnswer
	if _ = json.Unmarshal([]byte(body), &ans); code != 200 || ans.Watch == nil || ans.Watch.Machine != "mba" {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := post(`{"repo":"o/other","ref":"main"}`); code != 404 || !strings.Contains(body, "does not track") {
		t.Fatalf("untracked: %d %s", code, body)
	}
	if code, body := post(`{"repo":"o/r","ref":"#999"}`); code != 200 || strings.Contains(body, `"watch"`) {
		t.Fatalf("unknown ref: %d %s", code, body)
	}
	if code, _ := post(`{"repo":"o/r","ref":"main","ttl":9000}`); code != 400 {
		t.Fatalf("ttl: %d", code)
	}
	if code, _ := post(`{"repo":"o/r"`); code != 400 {
		t.Fatalf("bad body: %d", code)
	}
	resp, err := http.Get(srv.URL + "/v1/ci/watches")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list []checks.CIWatch
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil || len(list) != 1 || list[0].SHA != checkstest.SHA1 {
		t.Fatalf("%v %+v", err, list)
	}
}

func TestWatchesRoutesForwardBody(t *testing.T) {
	a, home := newCIWatches(t)
	var s seen
	hs := httptest.NewServer(s.wrap(ciMux(watchRoutes(home, "mbp", server.NewForward(homeIs{machine: "mbp", home: "mbp"}, http.DefaultClient)))))
	t.Cleanup(hs.Close)
	mem := ci.NewWatches(a.x, a.clk.now)
	m := httptest.NewServer(ciMux(watchRoutes(mem, "mba", server.NewForward(homeIs{machine: "mba", home: "mbp", base: hs.URL, token: "tok"}, &http.Client{Timeout: 5 * time.Second}))))
	t.Cleanup(m.Close)
	resp, err := http.Post(m.URL+"/v1/ci/watches", "application/json", strings.NewReader(`{"repo":"o/r","ref":"main"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(home.List()) != 1 || len(mem.List()) != 0 {
		t.Fatalf("%d home %d member %d", resp.StatusCode, len(home.List()), len(mem.List()))
	}
	if r := s.reqs[0]; r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get(server.ForwardedHeader) != "1" {
		t.Fatalf("%s %v", r.Method, r.Header)
	}
}

func TestNotifierRoutes(t *testing.T) {
	homeFake := &notifyHome{}
	n := ci.NewNotifier(homeFake, homeFake, homeFake, homeFake, fleettest.DB(t, t.TempDir()), time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = n.Resume(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	routes := server.NewCINotify(n).Routes()
	mux := http.NewServeMux()
	for _, r := range routes {
		if r.Access != server.LoopbackOnly {
			t.Fatalf("%s: access %v", r.Pattern, r.Access)
		}
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	post := func(body string) (int, string) {
		resp, err := http.Post(srv.URL+"/v1/ci/notify", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := post(`{"repo":"o/r","ref":"main","notify":{"session":"s1"}}`); code != 200 || !strings.Contains(body, `"notify":"queued"`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := post(`{"repo":"o/r","ref":"main","notify":{"session":"c1"}}`); code != 422 || !strings.Contains(body, "without --notify") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := post(`{"repo":"o/r","ref":"main","notify":{"session":"zz"}}`); code != 422 {
		t.Fatalf("%d", code)
	}
	if code, _ := post(`{"repo":"o/r","ref":"main"}`); code != 400 {
		t.Fatalf("%d", code)
	}
	if code, body := post(`{"repo":"o/r","ref":"main","until":"x","notify":{"session":"s1"}}`); code != 400 || !strings.Contains(body, "Give until as job, run or all.") {
		t.Fatalf("%d %s", code, body)
	}
	resp, err := http.Get(srv.URL + "/v1/ci/notify")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var jobs []ci.NotifyJob
	if err := json.NewDecoder(resp.Body).Decode(&jobs); err != nil || len(jobs) != 1 || jobs[0].Session != "s1" {
		t.Fatalf("%v %+v", err, jobs)
	}
	// Last: the running job of s1 also gets this answer, and then it ends.
	homeFake.fail(&checks.HomeError{Status: 404, Text: "OverSire does not track o/r."})
	if code, body := post(`{"repo":"o/r","ref":"dev","notify":{"session":"s1"}}`); code != 404 || !strings.Contains(body, "does not track") {
		t.Fatalf("%d %s", code, body)
	}
}
