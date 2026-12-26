package sessions

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

type memEvents struct {
	mu       sync.Mutex
	rows     []wire.EventDraft
	sessions []string
}

func (m *memEvents) AddSession(_ context.Context, session string, d wire.EventDraft) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, d)
	m.sessions = append(m.sessions, session)
}

func (m *memEvents) of(kind string) []wire.EventDraft {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []wire.EventDraft
	for _, d := range m.rows {
		if d.Kind == kind {
			out = append(out, d)
		}
	}
	return out
}

func accountsBook(t *testing.T, patches ...Patch) (*Book, string) {
	t.Helper()
	dir := t.TempDir()
	book, _ := newBook(filepath.Join(dir, "sessions.json"))
	for _, p := range patches {
		book.Apply(p)
	}
	return book, filepath.Join(dir, "session-accounts.json")
}

func claudePatch(id, harnessSession, account string) Patch {
	return Patch{ID: id, Source: SourceHook, At: t0, Harness: ptr("claude"), HarnessSession: ptr(harnessSession),
		State: ptr(wire.PhaseWorking), DefinedAccount: ptr(account)}
}

func TestAccountsExplicitWins(t *testing.T) {
	book, path := accountsBook(t, claudePatch("s1", "h1", "claude:btd"))
	a := NewAccounts(path, book, func() time.Time { return t0 })
	if acc, src, ok := a.Account("h1"); !ok || acc != "btd" || src != "defined" {
		t.Fatalf("defined: %q %q %v", acc, src, ok)
	}
	if _, err := a.Record(context.Background(), "h1", "personal"); err != nil {
		t.Fatal(err)
	}
	if acc, src, ok := a.Account("h1"); !ok || acc != "personal" || src != "cli" {
		t.Fatalf("explicit: %q %q %v", acc, src, ok)
	}
	// The file holds the explicit record, and a new daemon reads it.
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), `"account": "personal"`) {
		t.Fatalf("session-accounts.json %v %s", err, raw)
	}
	again := NewAccounts(path, book, func() time.Time { return t0 })
	if acc, src, ok := again.Account("h1"); !ok || acc != "personal" || src != "cli" {
		t.Fatalf("again: %q %q %v", acc, src, ok)
	}
}

func TestAccountsFromDefined(t *testing.T) {
	book, path := accountsBook(t, claudePatch("s1", "h1", "claude:btd"), claudePatch("s2", "h2", "codex:work"))
	a := NewAccounts(path, book, func() time.Time { return t0 })
	if acc, src, ok := a.Account("h1"); !ok || acc != "btd" || src != "defined" {
		t.Fatalf("h1: %q %q %v", acc, src, ok)
	}
	if acc, src, ok := a.Account("h2"); ok {
		t.Fatalf("a codex account is not a Claude account: %q %q %v", acc, src, ok)
	}
	if acc, src, ok := a.Account("nope"); ok {
		t.Fatalf("an unknown session: %q %q %v", acc, src, ok)
	}
}

func TestAccountsPruneOldRecords(t *testing.T) {
	book, path := accountsBook(t)
	recs := accountsFile{Records: []wire.SessionAccount{
		{Session: "h1", Account: "btd", Source: "cli", At: t0},
		{Session: "h2", Account: "personal", Source: "cli", At: t0.Add(-31 * 24 * time.Hour)},
	}}
	b, err := json.Marshal(recs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	a := NewAccounts(path, book, func() time.Time { return t0 })
	if acc, src, ok := a.Account("h1"); !ok || acc != "btd" || src != "cli" {
		t.Fatalf("h1: %q %q %v", acc, src, ok)
	}
	if acc, src, ok := a.Account("h2"); ok {
		t.Fatalf("a record of 31 days stayed: %q %q %v", acc, src, ok)
	}
}

func TestSessionAccountGetDefined(t *testing.T) {
	book, path := accountsBook(t, claudePatch("s1", "h1", "claude:btd"))
	a := NewAccounts(path, book, func() time.Time { return t0 })
	rec, err := a.Get("h1")
	if err != nil || rec.Account != "btd" || rec.Source != "defined" || !rec.At.Equal(t0) {
		t.Fatalf("defined: %v %+v", err, rec)
	}
	if _, err := a.Get("nope"); err == nil {
		t.Fatal("an unknown session has a record")
	}
	// The routes through a mux, so the path values are set.
	mux := http.NewServeMux()
	for _, rt := range webserver.SessionAccountRoutes(a) {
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
	book, path := accountsBook(t)
	a := NewAccounts(path, book, nil)
	loop, net := http.NewServeMux(), http.NewServeMux()
	for _, rt := range webserver.SessionAccountRoutes(a) {
		if rt.Access != webserver.LoopbackOnly {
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

func TestAccountsRecordWritesTheEvent(t *testing.T) {
	book, path := accountsBook(t)
	events := &memEvents{}
	a := NewAccounts(path, book, func() time.Time { return t0 }).WithEvents(events)
	if _, err := a.Record(context.Background(), "39b71979-1ce9-402b-8a6e-9d2f4c1b7e03", "btd"); err != nil {
		t.Fatal(err)
	}
	rows := events.of(wire.KindSessionAccountSet)
	if len(rows) != 1 || rows[0].ID != "session:39b71979-1ce9-402b-8a6e-9d2f4c1b7e03:account" || rows[0].ActorType != wire.ActorHuman || rows[0].Via != "cli" {
		t.Fatalf("rows %+v", rows)
	}
	if !strings.Contains(rows[0].Summary, "Session 39b71979 now holds the Claude account btd") {
		t.Fatalf("summary %q", rows[0].Summary)
	}
	if string(rows[0].Payload) != `{"account":"btd","source":"cli"}` {
		t.Fatalf("payload %s", rows[0].Payload)
	}
}
