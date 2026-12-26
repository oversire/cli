package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

type fakeSessions []session.DaemonSession

func (f fakeSessions) All() []session.DaemonSession { return f }
func (f fakeSessions) Get(id string) (session.DaemonSession, bool) {
	for _, s := range f {
		if s.ID == id {
			return s, true
		}
	}
	return session.DaemonSession{}, false
}

type fakeVerifier struct {
	callers map[string]Caller
	revoked chan string
	mu      sync.Mutex
	seen    []string
}

func (f *fakeVerifier) Verify(token string) (Caller, bool) {
	c, ok := f.callers[token]
	return c, ok
}
func (f *fakeVerifier) Revoked() <-chan string { return f.revoked }
func (f *fakeVerifier) DeviceSeen(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, id)
}

type fakeHooks struct {
	mu     sync.Mutex
	calls  []string
	answer session.HookAnswer
}

func (f *fakeHooks) Ingest(_ context.Context, harness string, call session.HookCall) (session.HookAnswer, error) {
	if harness == "bad" {
		return session.HookAnswer{}, errors.New("unknown harness")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, harness+" "+call.Env.PaneKey+" "+string(call.Payload))
	return f.answer, nil
}

type serverRig struct {
	s     *Server
	log   *vendors.Hints
	v     *fakeVerifier
	hooks *fakeHooks
	loop  *httptest.Server // loopback listener with the guard
	net   *httptest.Server // Tailscale listener
}

func newFixture(t *testing.T, withVerifier bool) *serverRig {
	t.Helper()
	f := &serverRig{log: vendors.NewHints(10), hooks: &fakeHooks{}}
	f.v = &fakeVerifier{callers: map[string]Caller{
		"good": {DeviceID: "D1", Name: "mba app", Kind: "app", Machine: "mba"},
		"cli":  {DeviceID: "D2", Name: "oversire CLI on mba", Kind: "cli", Machine: "mba"},
	}, revoked: make(chan string, 1)}
	var v Verifier
	if withVerifier {
		v = f.v
	}
	info := func() notify.DaemonInfo {
		return notify.DaemonInfo{Machine: "mbp", Version: "test", Contract: 1, Roles: []string{"serve"}, Group: "g1", Home: "mbp"}
	}
	ses := fakeSessions{{ID: "s1", Machine: "mbp", Runtime: "cli", Harness: "claude", State: session.PhaseWorking}}
	f.s = NewServer(config.ServeConfig{}, info, v, f.log, ses, f.hooks)
	f.s.Log = discardLog()
	var guarded http.Handler
	f.loop = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { guarded.ServeHTTP(w, r) }))
	port := f.loop.Listener.Addr().(*net.TCPAddr).Port
	f.s.port = port
	guarded = f.s.listener("loopback", f.s.guard(port, f.s.loopMux))
	f.net = httptest.NewServer(f.s.listener("tailnet", f.s.netMux))
	t.Cleanup(func() {
		f.s.closeClients(websocket.StatusGoingAway, "end")
		f.loop.Close()
		f.net.Close()
	})
	return f
}

func call(t *testing.T, method, url string, body string, header ...string) (int, []byte) {
	t.Helper()
	resp := sendRequest(t, method, url, body, header...)
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// sendRequest does a request with the header pairs and gives the answer. It follows no redirect.
func sendRequest(t *testing.T, method, url string, body string, header ...string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			req.Host = header[i+1]
		} else {
			req.Header.Set(header[i], header[i+1])
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

const jsonCT = "application/json"

func TestRouteTable(t *testing.T) {
	f := newFixture(t, true)
	want := map[string]Access{
		"GET /v1/whoami": Public, "GET /v1/health": Member, "GET /v1/connect": Member, "GET /v1/events": Member,
		"GET /v1/stream": Member,
		"POST /v1/ack":   Member, "GET /v1/sessions": Member, "GET /v1/sessions/{id}": Member,
		"POST /v1/hooks/{harness}": HostOnly,
	}
	if len(f.s.routes) != len(want) {
		t.Fatalf("%d routes", len(f.s.routes))
	}
	for _, r := range f.s.routes {
		a, ok := want[r.Pattern]
		if !ok || a != r.Access || r.Handle == nil {
			t.Errorf("route %q access %d", r.Pattern, r.Access)
		}
		if r.Access != Member && r.Access != Public && r.Access != LoopbackOnly && r.Access != HostOnly {
			t.Errorf("route %q has no access mode", r.Pattern)
		}
		if r.Access == HostOnly {
			method, path, _ := strings.Cut(r.Pattern, " ")
			path = strings.ReplaceAll(path, "{harness}", "claude")
			for _, tok := range []string{"good", "cli"} {
				if code, _ := call(t, method, f.net.URL+path, "{}", "Authorization", "Bearer "+tok, "Content-Type", jsonCT); code != http.StatusNotFound {
					t.Errorf("%s on Tailscale with %s: %d", r.Pattern, tok, code)
				}
			}
		}
	}
	// Routes of other packages follow the same table.
	f.s.Handle(Route{Pattern: "GET /v1/questions", Access: Member, Handle: func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, 200, struct{}{}) }},
		Route{Pattern: "POST /v1/group/approve", Access: HostOnly, Handle: func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, 200, struct{}{}) }})
	if code, _ := call(t, "GET", f.net.URL+"/v1/questions", "", "Authorization", "Bearer good"); code != 200 {
		t.Fatal(code)
	}
	if code, _ := call(t, "POST", f.net.URL+"/v1/group/approve", "{}", "Authorization", "Bearer cli", "Content-Type", jsonCT); code != 404 {
		t.Fatal(code)
	}
	if code, _ := call(t, "POST", f.loop.URL+"/v1/group/approve", "{}", "Content-Type", jsonCT); code != 200 {
		t.Fatal(code)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/v1/store/ops", ""); code != 404 {
		t.Fatal("store ops before the store item:", code)
	}
}

// loopbackRoute adds a LoopbackOnly route that answers with its caller.
func (f *serverRig) loopbackRoute() {
	f.s.Handle(Route{Pattern: "POST /v1/local", Access: LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
		c, _ := CallerFrom(r.Context())
		WriteJSON(w, 200, map[string]any{"device": c.DeviceID, "loopback": c.Loopback, "local": c.Local()})
	}})
}

func TestCLICredentialUsesLoopbackOnlyRoutes(t *testing.T) {
	f := newFixture(t, true)
	f.loopbackRoute()
	code, b := call(t, "POST", f.net.URL+"/v1/local", "{}", "Authorization", "Bearer cli", "Content-Type", jsonCT)
	if code != 200 || !strings.Contains(string(b), `"device":"D2"`) || !strings.Contains(string(b), `"loopback":false`) || !strings.Contains(string(b), `"local":true`) {
		t.Fatalf("%d %s", code, b)
	}
	if code, b := call(t, "POST", f.loop.URL+"/v1/local", "{}", "Content-Type", jsonCT); code != 200 || !strings.Contains(string(b), `"loopback":true`) {
		t.Fatalf("loopback: %d %s", code, b)
	}
	if code, _ := call(t, "POST", f.net.URL+"/v1/local", "{}", "Content-Type", jsonCT); code != 404 {
		t.Fatal("no credential:", code)
	}
}

func TestHostOnlyRoutesAre404OnTailnet(t *testing.T) {
	f := newFixture(t, true)
	f.s.Handle(Route{Pattern: "POST /v1/host", Access: HostOnly, Handle: func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, 200, struct{}{}) }})
	for _, h := range [][]string{nil, {"Authorization", "Bearer cli"}, {"Authorization", "Bearer good"}, {"Authorization", "Bearer wrong"}} {
		h = append(h, "Content-Type", jsonCT)
		if code, _ := call(t, "POST", f.net.URL+"/v1/host", "{}", h...); code != 404 {
			t.Errorf("%v: %d", h, code)
		}
	}
	if code, _ := call(t, "POST", f.net.URL+"/v1/hooks/claude", "{}", "Authorization", "Bearer cli", "Content-Type", jsonCT); code != 404 {
		t.Fatal("hook ingest:", code)
	}
	if code, _ := call(t, "POST", f.loop.URL+"/v1/host", "{}", "Content-Type", jsonCT); code != 200 {
		t.Fatal("loopback:", code)
	}
}

func TestAppCredentialGets404OnLoopbackOnlyRoutes(t *testing.T) {
	f := newFixture(t, true)
	f.loopbackRoute()
	f.v.callers["daemon"] = Caller{DeviceID: "D3", Kind: "daemon", Machine: "mini"}
	for _, tok := range []string{"good", "daemon"} {
		if code, b := call(t, "POST", f.net.URL+"/v1/local", "{}", "Authorization", "Bearer "+tok, "Content-Type", jsonCT); code != 404 {
			t.Errorf("%s: %d %s", tok, code, b)
		}
	}
}

func TestBadCredentialOnLoopbackOnlyRouteIs401(t *testing.T) {
	f := newFixture(t, true)
	f.loopbackRoute()
	for _, h := range []string{"Bearer wrong", "Bearer ", "cli"} {
		if code, _ := call(t, "POST", f.net.URL+"/v1/local", "{}", "Authorization", h, "Content-Type", jsonCT); code != 401 {
			t.Errorf("%q: %d", h, code)
		}
	}
	delete(f.v.callers, "cli") // revoked
	if code, _ := call(t, "POST", f.net.URL+"/v1/local", "{}", "Authorization", "Bearer cli", "Content-Type", jsonCT); code != 401 {
		t.Fatal("revoked:", code)
	}
}

func TestTailnetCallMarksTheDeviceSeen(t *testing.T) {
	f := newFixture(t, true)
	f.loopbackRoute()
	call(t, "GET", f.net.URL+"/v1/sessions", "", "Authorization", "Bearer good")
	call(t, "POST", f.net.URL+"/v1/local", "{}", "Authorization", "Bearer cli", "Content-Type", jsonCT)
	call(t, "GET", f.net.URL+"/v1/sessions", "", "Authorization", "Bearer wrong")
	call(t, "GET", f.loop.URL+"/v1/sessions", "")
	f.v.mu.Lock()
	defer f.v.mu.Unlock()
	if strings.Join(f.v.seen, ",") != "D1,D2" {
		t.Fatalf("seen %v", f.v.seen)
	}
}

func TestLoopbackGuard(t *testing.T) {
	f := newFixture(t, true)
	port := strconv.Itoa(f.s.port)
	cases := []struct {
		name, method, path, body string
		header                   []string
		code                     int
	}{
		{"plain", "GET", "/v1/whoami", "", nil, 200},
		{"localhost", "GET", "/v1/whoami", "", []string{"Host", "localhost:" + port}, 200},
		{"ipv6 host", "GET", "/v1/whoami", "", []string{"Host", "[::1]:" + port}, 200},
		{"origin", "GET", "/v1/whoami", "", []string{"Origin", "https://x"}, 403},
		{"rebinding host", "GET", "/v1/whoami", "", []string{"Host", "evil.example:" + port}, 403},
		{"other port", "GET", "/v1/whoami", "", []string{"Host", "127.0.0.1:1"}, 403},
		{"post text", "POST", "/v1/ack", `{"seq":1}`, []string{"Content-Type", "text/plain"}, 403},
		{"post form", "POST", "/v1/ack", `{"seq":1}`, []string{"Content-Type", "application/x-www-form-urlencoded"}, 403},
		{"post no type", "POST", "/v1/ack", `{"seq":1}`, nil, 403},
		{"post json", "POST", "/v1/ack", `{"seq":1}`, []string{"Content-Type", "application/json; charset=utf-8"}, 200},
		{"origin on 404", "GET", "/nothing", "", []string{"Origin", "https://x"}, 403},
		{"delete of MCP with no body", "DELETE", "/v1/mcp", "", nil, 404}, // the guard lets it pass; the fixture has no such route
		{"delete with no type", "DELETE", "/v1/ack", "", nil, 403},
	}
	for _, c := range cases {
		if code, b := call(t, c.method, f.loop.URL+c.path, c.body, c.header...); code != c.code {
			t.Errorf("%s: %d %s", c.name, code, b)
		}
	}
}

// webHit answers the path of the request, so a test sees that the handler ran.
func webHit(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, 200, map[string]string{"path": r.URL.Path})
}

func TestGuardAllowsSameOriginOnWebPaths(t *testing.T) {
	f := newFixture(t, true)
	port := strconv.Itoa(f.s.port)
	f.s.HandleWeb([]string{"/_t/", "/bridge/"}, http.HandlerFunc(webHit))
	for _, path := range []string{"/_t/x", "/bridge/confirm"} {
		// The host page posts a comment from the daemon origin, with a form body.
		if code, b := call(t, "POST", f.loop.URL+path, "text=hi", "Origin", "http://127.0.0.1:"+port, "Content-Type", "text/plain"); code != 200 {
			t.Errorf("%s same origin: %d %s", path, code, b)
		}
		for _, origin := range []string{"http://evil.example", "null"} {
			if code, _ := call(t, "POST", f.loop.URL+path, "text=hi", "Origin", origin, "Content-Type", "text/plain"); code != 403 {
				t.Errorf("%s origin %q: %d", path, origin, code)
			}
		}
		if code, _ := call(t, "GET", f.loop.URL+path, "", "Host", "evil.example:"+port); code != 403 {
			t.Errorf("%s rebinding host: %d", path, code)
		}
	}
}

func TestGuardAllowsNullOriginReads(t *testing.T) {
	f := newFixture(t, true)
	f.s.HandleWeb([]string{"/a/", "/_t/", "/h/"}, http.HandlerFunc(webHit))
	// A sandboxed page sends Origin: null for its module scripts and its fetches. The content
	// of a page and the public library are signed, so a read passes.
	for _, path := range []string{"/a/cap/canvas.json", "/_t/elements@1/canvas.js"} {
		for _, method := range []string{"GET", "HEAD"} {
			if code, _ := call(t, method, f.loop.URL+path, "", "Origin", "null"); code != 200 {
				t.Errorf("%s %s with Origin: null: %d", method, path, code)
			}
		}
	}
	// A write, another web path, and /v1 stay refused.
	if code, _ := call(t, "POST", f.loop.URL+"/a/cap/x", "{}", "Origin", "null", "Content-Type", jsonCT); code != 403 {
		t.Errorf("a POST on /a/ with Origin: null: %d", code)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/h/cap/", "", "Origin", "null"); code != 403 {
		t.Errorf("a GET on /h/ with Origin: null: %d", code)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/v1/artifacts", "", "Origin", "null"); code != 403 {
		t.Errorf("a GET on /v1 with Origin: null: %d", code)
	}
}

func TestGuardRefusesOriginOnV1(t *testing.T) {
	f := newFixture(t, true)
	port := strconv.Itoa(f.s.port)
	f.s.HandleWeb([]string{"/a/"}, http.HandlerFunc(webHit))
	f.s.Handle(Route{Pattern: "POST /v1/artifacts/put", Access: HostOnly, Handle: webHit})
	if code, _ := call(t, "POST", f.loop.URL+"/v1/artifacts/put", "{}", "Origin", "http://127.0.0.1:"+port, "Content-Type", jsonCT); code != 403 {
		t.Fatal("a same-origin Origin reached /v1:", code)
	}
}

func TestGuardRefusesBrowserFetchOnV1(t *testing.T) {
	f := newFixture(t, true)
	f.s.HandleWeb([]string{"/a/"}, http.HandlerFunc(webHit))
	f.s.Handle(Route{Pattern: "GET /v1/artifacts", Access: Member, Handle: webHit})
	for _, site := range []string{"same-origin", "same-site", "cross-site"} {
		if code, _ := call(t, "GET", f.loop.URL+"/v1/artifacts", "", "Sec-Fetch-Site", site); code != 403 {
			t.Errorf("Sec-Fetch-Site %s: %d", site, code)
		}
	}
	for _, site := range []string{"", "none"} {
		if code, _ := call(t, "GET", f.loop.URL+"/v1/artifacts", "", "Sec-Fetch-Site", site); code != 200 {
			t.Errorf("Sec-Fetch-Site %q: %d", site, code)
		}
	}
}

func TestHandleWebIsPublicOnTailnet(t *testing.T) {
	f := newFixture(t, true)
	hit := http.HandlerFunc(webHit)
	f.s.HandleWeb([]string{"/a/", "/_t/", "/h/", "/artifacts/", "/share/", "/bridge", "/bridge/confirm"}, hit)
	f.s.Handle(Route{Pattern: "GET /v1/artifacts", Access: Member, Handle: hit})
	for _, path := range []string{"/a/abc/x.html", "/_t/t.css", "/h/abc/", "/artifacts/0123456789abcdef0123456789abcdef", "/share/abcdefghijklmnopqrstuvwxyz", "/share/abcdefghijklmnopqrstuvwxyz/export", "/bridge", "/bridge/confirm"} {
		if code, b := call(t, "GET", f.net.URL+path, ""); code != 200 {
			t.Errorf("%s with no credential: %d %s", path, code, b)
		}
	}
	if code, _ := call(t, "GET", f.net.URL+"/v1/artifacts", ""); code != 401 {
		t.Errorf("/v1 with no credential: %d", code)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/a/abc/x.html", ""); code != 200 {
		t.Errorf("/a on loopback: %d", code)
	}
}

func TestTailnetAuth(t *testing.T) {
	f := newFixture(t, true)
	for _, h := range [][]string{nil, {"Authorization", "Bearer wrong"}, {"Authorization", "good"}, {"Authorization", "Bearer "}} {
		if code, _ := call(t, "GET", f.net.URL+"/v1/sessions", "", h...); code != 401 {
			t.Errorf("%v: %d", h, code)
		}
	}
	if code, _ := call(t, "GET", f.net.URL+"/v1/sessions", "", "Authorization", "Bearer good"); code != 200 {
		t.Fatal(code)
	}
	// Revoked: the verifier no longer knows the token.
	delete(f.v.callers, "good")
	if code, _ := call(t, "GET", f.net.URL+"/v1/sessions", "", "Authorization", "Bearer good"); code != 401 {
		t.Fatal("revoked:", code)
	}
	f.v.callers["good"] = Caller{DeviceID: "D1", Loopback: true}
	var d notify.DaemonInfo
	_, b := call(t, "GET", f.net.URL+"/v1/whoami", "", "Authorization", "Bearer good")
	_ = json.Unmarshal(b, &d)
	if d.Device != "D1" || d.Machine != "mbp" {
		t.Fatalf("%s", b)
	}
	_, b = call(t, "GET", f.net.URL+"/v1/whoami", "")
	d = notify.DaemonInfo{}
	_ = json.Unmarshal(b, &d)
	if d.Device != "" {
		t.Fatalf("whoami without a credential: %s", b)
	}
}

func TestNoGroup(t *testing.T) {
	f := newFixture(t, false)
	if code, _ := call(t, "GET", f.net.URL+"/v1/whoami", ""); code != 200 {
		t.Fatal(code)
	}
	for _, p := range []string{"/v1/sessions", "/v1/events", "/v1/health"} {
		if code, _ := call(t, "GET", f.net.URL+p, "", "Authorization", "Bearer good"); code != 401 {
			t.Errorf("%s: %d", p, code)
		}
	}
	if code, _ := call(t, "GET", f.loop.URL+"/v1/sessions", ""); code != 200 {
		t.Fatal("loopback:", code)
	}
}

func TestRoutes(t *testing.T) {
	f := newFixture(t, true)
	f.log.Append(vendors.ProviderEvent{ID: "e1", Schema: 1})
	f.log.Append(vendors.ProviderEvent{ID: "e2", Schema: 1})

	var info notify.DaemonInfo
	_, b := call(t, "GET", f.loop.URL+"/v1/whoami", "")
	_ = json.Unmarshal(b, &info)
	if info.Machine != "mbp" || info.Group != "g1" || info.Listen.Loopback != "127.0.0.1:"+strconv.Itoa(f.s.port) || info.Device != "" {
		t.Fatalf("whoami %s", b)
	}

	var page vendors.EventsPage
	_, b = call(t, "GET", f.loop.URL+"/v1/events?after=1&limit=10&schema=1", "")
	_ = json.Unmarshal(b, &page)
	if len(page.Events) != 1 || page.Events[0].ID != "e2" || page.Head != 2 || page.Next != 2 {
		t.Fatalf("events %s", b)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/v1/events?schema=9", ""); code != 400 {
		t.Fatal("schema 9:", code)
	}
	_, b = call(t, "GET", f.loop.URL+"/v1/events?limit=1", "")
	_ = json.Unmarshal(b, &page)
	if len(page.Events) != 1 || !page.More {
		t.Fatalf("limit %s", b)
	}

	if code, _ := call(t, "POST", f.net.URL+"/v1/ack", `{"seq":2}`, "Authorization", "Bearer good"); code != 200 {
		t.Fatal(code)
	}
	call(t, "POST", f.net.URL+"/v1/ack", `{"seq":1}`, "Authorization", "Bearer good")
	if code, _ := call(t, "POST", f.loop.URL+"/v1/ack", `{"seq":-1}`, "Content-Type", jsonCT); code != 400 {
		t.Fatal(code)
	}
	if code, _ := call(t, "POST", f.loop.URL+"/v1/ack", `{}`, "Content-Type", jsonCT); code != 400 {
		t.Fatal(code)
	}

	_, b = call(t, "GET", f.loop.URL+"/v1/sessions", "")
	var sp session.DaemonSessionsPage
	_ = json.Unmarshal(b, &sp)
	if len(sp.Sessions) != 1 || sp.Sessions[0].ID != "s1" {
		t.Fatalf("sessions %s", b)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/v1/sessions/s1", ""); code != 200 {
		t.Fatal(code)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/v1/sessions/nope", ""); code != 404 {
		t.Fatal(code)
	}

	f.s.Health = func() HealthSources { return HealthSources{Hooks: "live", Orca: "off", Hub: "failed: refused"} }
	f.s.started = time.Now().Add(-90 * time.Second)
	var h Health
	_, b = call(t, "GET", f.loop.URL+"/v1/health", "")
	_ = json.Unmarshal(b, &h)
	if !h.OK || h.Uptime < 89 || h.Sources.Hub != "failed: refused" || h.Sources.Hooks != "live" {
		t.Fatalf("health %s", b)
	}

	code, b := call(t, "POST", f.loop.URL+"/v1/hooks/claude", `{"env":{"paneKey":"p1"},"payload":{"hook_event_name":"Stop"}}`, "Content-Type", jsonCT)
	if code != 200 || strings.TrimSpace(string(b)) != "{}" || len(f.hooks.calls) != 1 || f.hooks.calls[0] != `claude p1 {"hook_event_name":"Stop"}` {
		t.Fatalf("hook %d %s %v", code, b, f.hooks.calls)
	}
	if code, _ := call(t, "POST", f.loop.URL+"/v1/hooks/bad", `{"payload":{}}`, "Content-Type", jsonCT); code != 400 {
		t.Fatal(code)
	}
	if code, _ := call(t, "POST", f.loop.URL+"/v1/hooks/claude", `{`, "Content-Type", jsonCT); code != 400 {
		t.Fatal(code)
	}
}

func dial(t *testing.T, base string, header http.Header) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/v1/connect", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func read(t *testing.T, conn *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, b, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// waitClients waits until the server knows n sockets, so that a frame does not go out before the accept.
func waitClients(t *testing.T, s *Server, n int) {
	t.Helper()
	for i := 0; i < 200; i++ {
		s.mu.Lock()
		got := len(s.clients)
		s.mu.Unlock()
		if got == n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("not %d clients", n)
}

func TestShimSocket(t *testing.T) {
	f := newFixture(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.s.revokeLoop(ctx)

	shown := make(chan Screen, 1)
	f.s.OnScreen(func(s Screen) { shown <- s })
	local := dial(t, f.loop.URL, nil)
	remote := dial(t, f.net.URL, http.Header{"Authorization": {"Bearer good"}})
	waitClients(t, f.s, 2)

	if err := local.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if m := read(t, local); m != "pong" {
		t.Fatal(m)
	}

	// A row of the events tells the shim nothing.
	f.log.Append(vendors.ProviderEvent{ID: "e1", Schema: 1})
	f.s.NotifyShim(map[string]string{"type": "group"})
	for _, c := range []*websocket.Conn{local, remote} {
		if m := read(t, c); m != `{"type":"group"}` {
			t.Fatal(m)
		}
	}

	if err := local.Write(ctx, websocket.MessageText, []byte(`{"type":"client","notices":true}`)); err != nil {
		t.Fatal(err)
	}
	screen := <-shown
	for _, kind := range []string{"statusLight", "notice", "noticeRemoved", "openRoute"} {
		if !f.s.SendScreen(screen.ID, map[string]string{"type": kind}) {
			t.Fatal("not sent:", kind)
		}
		if m := read(t, local); m != `{"type":"`+kind+`"}` {
			t.Fatal(m)
		}
	}

	f.v.revoked <- "D1"
	rctx, rdone := context.WithTimeout(ctx, 30*time.Second)
	defer rdone()
	_, _, err := remote.Read(rctx)
	if websocket.CloseStatus(err) != app.CloseRevoked {
		t.Fatal("revoke:", err)
	}
	waitClients(t, f.s, 1)
}

func TestHasCallerMatches(t *testing.T) {
	f := newFixture(t, true)
	loopback := func(c Caller) bool { return c.Loopback }
	if f.s.HasCaller(loopback) {
		t.Fatal("a caller with no socket")
	}
	dial(t, f.net.URL, http.Header{"Authorization": {"Bearer good"}})
	waitClients(t, f.s, 1)
	if f.s.HasCaller(loopback) {
		t.Fatal("a Tailscale client is not on loopback")
	}
	dial(t, f.loop.URL, nil)
	waitClients(t, f.s, 2)
	if !f.s.HasCaller(loopback) {
		t.Fatal("no loopback client")
	}
	if f.s.HasCaller(func(c Caller) bool { return c.DeviceID == "other" }) {
		t.Fatal("a device that is not connected")
	}
}

func TestWebSocketAuth(t *testing.T) {
	f := newFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.net.URL, "http")+"/v1/connect", nil)
	if err == nil || resp == nil || resp.StatusCode != 401 {
		t.Fatal(err, resp)
	}
	_, resp, err = websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.loop.URL, "http")+"/v1/connect",
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://x"}}})
	if err == nil || resp == nil || resp.StatusCode != 403 {
		t.Fatal(err, resp)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestRebind(t *testing.T) {
	f := newFixture(t, true)
	f.s.port = freePort(t)
	a := netip.MustParseAddr("127.0.0.1")
	f.s.rebind([]netip.Addr{a, netip.IPv4Unspecified()})
	defer f.s.rebind(nil)
	if len(f.s.nets) != 1 {
		t.Fatalf("listeners %v", f.s.nets)
	}
	addr := f.s.Listen().Tailscale
	if addr != "127.0.0.1:"+strconv.Itoa(f.s.port) {
		t.Fatal(addr)
	}
	if code, _ := call(t, "GET", "http://"+addr+"/v1/sessions", ""); code != 401 {
		t.Fatal(code)
	}
	f.s.rebind([]netip.Addr{a})
	if len(f.s.nets) != 1 {
		t.Fatal("rebind made a second listener")
	}
	f.s.rebind(nil)
	if _, err := http.Get("http://" + addr + "/v1/whoami"); err == nil {
		t.Fatal("listener still open")
	}
	if f.s.Listen().Tailscale != "" {
		t.Fatal("tailscale address after close")
	}
}

type staticAddrs []netip.Addr

func (s staticAddrs) Addrs(context.Context) ([]netip.Addr, error) { return s, nil }

func TestRun(t *testing.T) {
	port := freePort(t)
	off := false
	s := NewServer(config.ServeConfig{Port: port, Tailscale: &off}, func() notify.DaemonInfo { return notify.DaemonInfo{Machine: "mbp"} },
		nil, vendors.NewHints(10), fakeSessions{}, nil)
	s.Log = discardLog()
	s.tailnet = staticAddrs{netip.MustParseAddr("127.0.0.1")} // unused: Tailscale is off
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	var code int
	for i := 0; i < 200 && code != 200; i++ {
		if resp, err := http.Get(base + "/v1/whoami"); err == nil {
			code = resp.StatusCode
			resp.Body.Close()
		} else {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if code != 200 {
		t.Fatal("no answer")
	}
	if s.Listen().Tailscale != "" {
		t.Fatal("tailnet listener with Tailscale off")
	}
	body, _ := json.Marshal(session.HookCall{Payload: json.RawMessage(`{}`)})
	resp, err := http.Post(base+"/v1/hooks/claude", jsonCT, bytes.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatal("hooks off:", err, resp)
	}
	resp.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run does not stop")
	}
	if _, err := http.Get(base + "/v1/whoami"); err == nil {
		t.Fatal("loopback still open")
	}
}

func discardLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestCallerTrusted(t *testing.T) {
	cases := []struct {
		name string
		c    Caller
		want bool
	}{
		{"loopback", Caller{Loopback: true}, true},
		{"app", Caller{DeviceID: "a-1", Kind: string(fleet.DeviceApp), Machine: "mba"}, true},
		{"daemon", Caller{DeviceID: "d-1", Kind: string(fleet.DeviceDaemon), Machine: "mba"}, false},
		{"no caller", Caller{}, false},
	}
	for _, c := range cases {
		if got := c.c.Trusted(); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if c, _ := CallerFrom(context.Background()); c.Trusted() {
		t.Error("a context with no caller is trusted")
	}
}

func TestHookRouteWritesTheAnswer(t *testing.T) {
	f := newFixture(t, true)
	f.hooks.answer = session.HookAnswer{Limited: true, Resume: &session.ResumeOrder{ID: "p1", SessionID: "ses_1", Text: "continue", Go: true}}
	body, _ := json.Marshal(session.HookCall{Payload: json.RawMessage(`{}`)})
	code, b := call(t, "POST", f.loop.URL+"/v1/hooks/opencode", string(body), "Content-Type", jsonCT)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	var got session.HookAnswer
	if err := json.Unmarshal(b, &got); err != nil || !got.Limited || got.Resume == nil || !got.Resume.Go || got.Resume.ID != "p1" {
		t.Fatalf("answer %s", b)
	}
	f.hooks.answer = session.HookAnswer{}
	code, b = call(t, "POST", f.loop.URL+"/v1/hooks/opencode", string(body), "Content-Type", jsonCT)
	if code != http.StatusOK || strings.TrimSpace(string(b)) != "{}" {
		t.Fatalf("%d %s", code, b)
	}
}

func TestSessionListLowersLimitedForOldReaders(t *testing.T) {
	f := newFixture(t, true)
	resets := time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)
	f.s.sessions = fakeSessions{{ID: "s1", Machine: "mbp", Runtime: "cli", Harness: "opencode", State: session.PhaseLimited, Cwd: "/work",
		Limit: &session.SessionLimit{Provider: "zai-coding-plan", Code: "1308", ResetsAt: &resets, Resume: session.LimitPlanned, InRow: 0, Cap: 3}}}
	for _, scheme := range []string{"", "?schema=2"} {
		code, b := call(t, "GET", f.loop.URL+"/v1/sessions"+scheme, "")
		var page session.DaemonSessionsPage
		if code != 200 || json.Unmarshal(b, &page) != nil || len(page.Sessions) != 1 {
			t.Fatalf("%s: %d %s", scheme, code, b)
		}
		s := page.Sessions[0]
		if s.State != session.PhaseDone || s.Reason != session.ReasonError || s.Limit == nil || s.Limit.Provider != "zai-coding-plan" {
			t.Fatalf("%s: %+v", scheme, s)
		}
		code, b = call(t, "GET", f.loop.URL+"/v1/sessions/s1"+scheme, "")
		var one session.DaemonSession
		if code != 200 || json.Unmarshal(b, &one) != nil || one.State != session.PhaseDone || one.Reason != session.ReasonError {
			t.Fatalf("single %s: %d %s", scheme, code, b)
		}
	}
	code, b := call(t, "GET", f.loop.URL+"/v1/sessions?schema=3", "")
	var page session.DaemonSessionsPage
	if code != 200 || json.Unmarshal(b, &page) != nil || len(page.Sessions) != 1 || page.Sessions[0].State != session.PhaseLimited {
		t.Fatalf("schema 3: %d %s", code, b)
	}
	code, _ = call(t, "GET", f.loop.URL+"/v1/sessions/s1?schema=3", "")
	if code != 200 {
		t.Fatalf("single schema 3: %d", code)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/v1/sessions?schema=9", ""); code != 400 {
		t.Fatalf("schema 9: %d", code)
	}
	if code, _ := call(t, "GET", f.loop.URL+"/v1/sessions/s1?schema=9", ""); code != 400 {
		t.Fatalf("single schema 9: %d", code)
	}
}

func TestWebMount(t *testing.T) {
	f := newFixture(t, true)
	port := strconv.Itoa(f.s.port)
	f.s.HandleWeb([]string{"/ui/", "/{$}"}, NewWebApp(fstest.MapFS{"index.html": {Data: []byte("app")}}, f.s.PageOrigin))
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(url string, header ...string) int {
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i+1 < len(header); i += 2 {
			if header[i] == "Host" {
				req.Host = header[i+1]
			} else {
				req.Header.Set(header[i], header[i+1])
			}
		}
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, c := range []struct {
		name, url string
		header    []string
		want      int
	}{
		{"root on loopback, no credential", f.loop.URL + "/", nil, 302},
		{"app on loopback", f.loop.URL + "/ui/", nil, 200},
		{"root on the tailnet, no credential", f.net.URL + "/", nil, 302},
		{"app on the tailnet", f.net.URL + "/ui/work", nil, 200},
		{"a link from another site", f.loop.URL + "/", []string{"Sec-Fetch-Site", "cross-site"}, 302},
		{"/v1 from the app page", f.loop.URL + "/v1/health", []string{"Sec-Fetch-Site", "same-origin"}, 403},
		{"/{$} relaxes no other path", f.loop.URL + "/v1/health", []string{"Origin", "http://127.0.0.1:" + port}, 403},
		{"/v1 on the tailnet", f.net.URL + "/v1/health", nil, 401},
		{"a foreign host", f.loop.URL + "/ui/", []string{"Host", "evil.example:" + port}, 403},
	} {
		if got := get(c.url, c.header...); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
