package server_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

func TestSessionAccountRoutes(t *testing.T) {
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	dir := t.TempDir()
	book := session.NewBook("mini", filepath.Join(dir, "sessions.json"), nil, clock)
	state, harness, account := session.PhaseWorking, "h1", "claude:btd"
	book.Apply(session.Patch{ID: "s1", Source: session.FromHook, At: now, HarnessSession: &harness, State: &state, DefinedAccount: &account})
	a := session.NewAccounts(filepath.Join(dir, "session-accounts.json"), book, clock)
	// The routes through a mux, so the path values are set.
	mux := http.NewServeMux()
	for _, rt := range server.SessionAccountRoutes(a) {
		mux.Handle(rt.Pattern, rt.Handle)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/session-accounts/h1", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"account":"btd"`) || !strings.Contains(w.Body.String(), `"source":"defined"`) {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/session-accounts/nope", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "No account is recorded for nope.") {
		t.Fatalf("unknown: %d %s", w.Code, w.Body)
	}
	// A record through the route answers the record, and the next get shows it.
	body := `{"account":"personal"}`
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/v1/session-accounts/h1", strings.NewReader(body)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"source":"cli"`) {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/session-accounts/h1", nil))
	if !strings.Contains(w.Body.String(), `"account":"personal"`) {
		t.Fatalf("after put: %s", w.Body)
	}
	// A bad name is a 400 that names the rule.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/v1/session-accounts/h1", strings.NewReader(`{"account":"BTD"}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "lower-case") {
		t.Fatalf("bad name: %d %s", w.Code, w.Body)
	}
}

func TestAccountRoutesLoopbackOnly(t *testing.T) {
	book := session.NewBook("mini", "", nil, nil)
	a := session.NewAccounts(filepath.Join(t.TempDir(), "session-accounts.json"), book, nil)
	loop, net := http.NewServeMux(), http.NewServeMux()
	for _, rt := range server.SessionAccountRoutes(a) {
		if rt.Access != server.LoopbackOnly {
			t.Errorf("%s is not loopback only", rt.Pattern)
		}
		loop.HandleFunc(rt.Pattern, rt.Handle)
	}
	srv := httptest.NewServer(net)
	defer srv.Close()
	// A request that does not come from the loopback has no route: 404.
	for _, tc := range [][2]string{{http.MethodGet, "/v1/session-accounts/h1"}, {http.MethodPut, "/v1/session-accounts/h1"}} {
		req, err := http.NewRequest(tc[0], srv.URL+tc[1], strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s on the tailnet: %d", tc[0], resp.StatusCode)
		}
	}
	// On the loopback the route records.
	w := httptest.NewRecorder()
	loop.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/v1/session-accounts/h1", strings.NewReader(`{"account":"btd"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("loopback put: %d %s", w.Code, w.Body)
	}
}
