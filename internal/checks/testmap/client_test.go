package testmap_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/testmap"
	"github.com/oversire/cli/internal/core/event"
)

type fakeHome struct {
	base string
	self bool
}

func (h *fakeHome) MirrorHome() (string, string, bool) { return h.base, "tok", h.self }

func newClient(home testmap.Home, local, cache string) *testmap.Client {
	hc := &http.Client{}
	return testmap.NewClient(home, nil, local, cache, peer.New(hc), peer.NewForwarded(hc))
}

func TestClientOfflineCache(t *testing.T) {
	m := checks.TestMap{Repo: "o/m", Revision: 2, State: checks.TestMapActive}
	var auth, forwarded string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, forwarded = r.Header.Get("Authorization"), r.Header.Get("X-OverSire-Forwarded")
		_ = json.NewEncoder(w).Encode(checks.TestMapsPage{Maps: []checks.TestMapView{{TestMap: m}}})
	}))
	c := newClient(&fakeHome{base: srv.URL}, "", filepath.Join(t.TempDir(), "cache.json"))
	got, ok, err := c.Map(context.Background(), "o/m")
	if err != nil || !ok || got.Revision != 2 || auth != "Bearer tok" || forwarded != "1" {
		t.Fatalf("%v %v %+v %q %q", err, ok, got, auth, forwarded)
	}
	srv.Close()
	got, ok, err = c.Map(context.Background(), "o/m")
	if err != nil || !ok || got.Revision != 2 {
		t.Fatalf("offline: %v %v %+v", err, ok, got)
	}
	if _, ok, err := c.Map(context.Background(), "o/other"); err != nil || ok {
		t.Fatalf("offline, no cache: %v %v", err, ok)
	}
}

// The daemon of home gets no credential and no forwarded mark.
func TestClientOnHome(t *testing.T) {
	var auth, forwarded []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		auth, forwarded = r.Header.Values("Authorization"), r.Header.Values("X-OverSire-Forwarded")
	}))
	defer srv.Close()
	c := newClient(&fakeHome{base: "http://127.0.0.1:1", self: true}, srv.URL, "")
	if err := c.PutGraph(context.Background(), checks.TestGraph{Repo: "o/m"}); err != nil || auth != nil || forwarded != nil {
		t.Fatalf("%v %q %q", err, auth, forwarded)
	}
}

// homeAnswer serves one answer to the credential "tok". cut declares more bytes than it sends, so the read of the body
// fails.
func homeAnswer(t *testing.T, status int, body string, cut bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if cut {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+10))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestClientAnswers(t *testing.T) {
	const page = `{"maps":[{"repo":"o/m","revision":2,"state":"active","suites":[]}]}`
	for _, c := range []struct {
		name   string
		status int
		body   string
		cut    bool
		found  bool   // Map finds the map
		bad    bool   // Map and PutGraph give a *checks.HomeError with this status
		mapErr string // Map gives this error
	}{
		{name: "good", status: 200, body: page, found: true},
		{name: "empty body", status: 200},
		{name: "cut body with the value", status: 200, body: page, cut: true, found: true},
		{name: "cut body in the value", status: 200, body: page[:20], cut: true, mapErr: "unexpected end of JSON input"},
		{name: "not JSON", status: 200, body: "no", mapErr: "invalid character"},
		{name: "refusal with a text", status: 400, body: `{"error":"Bad repo."}`, bad: true, mapErr: "Bad repo."},
		{name: "refusal with no text", status: 500, body: "boom", bad: true, mapErr: "home answered 500"},
		{name: "cut refusal", status: 500, body: `{"error":"Bad."}`, cut: true, bad: true, mapErr: "Bad."},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := newClient(&fakeHome{base: homeAnswer(t, c.status, c.body, c.cut).URL}, "", "")
			_, found, err := cl.Map(context.Background(), "o/m")
			if found != c.found || (err == nil) != (c.mapErr == "") || err != nil && !strings.Contains(err.Error(), c.mapErr) {
				t.Fatalf("map: %v %v", found, err)
			}
			var he *checks.HomeError
			if errors.As(err, &he) != c.bad || c.bad && he.Status != c.status {
				t.Fatalf("map error: %#v", err)
			}
			// A call with no answer value reads no body.
			err = cl.PutGraph(context.Background(), checks.TestGraph{Repo: "o/m"})
			if errors.As(err, &he) != c.bad || !c.bad && err != nil {
				t.Fatalf("graph: %v", err)
			}
		})
	}
}

func TestClientNoAnswer(t *testing.T) {
	put := func(base string) error {
		return newClient(&fakeHome{base: base}, "", "").PutGraph(context.Background(), checks.TestGraph{Repo: "o/m"})
	}
	var he *checks.HomeError
	err := put("http://127.0.0.1:1")
	if !errors.As(err, &he) || he.Status != 0 || !testmap.Offline(err) ||
		!strings.HasPrefix(he.Text, `home is offline: Put "http://127.0.0.1:1/v1/test-maps/graph?repo=o%2Fm": `) {
		t.Fatalf("no answer: %v", err)
	}
	if err := put("http://[::1"); err == nil || errors.As(err, &he) {
		t.Fatalf("bad URL: %v", err)
	}
	if err := put(""); err == nil || err.Error() != "The group has no home." {
		t.Fatalf("no home: %v", err)
	}
}

func TestBookTakeHome(t *testing.T) {
	open := func() *testmap.Book {
		t.Helper()
		b, err := testmap.Open(filepath.Join(t.TempDir(), "testmaps.db"), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = b.Close() })
		b.Peers = peer.New(&http.Client{})
		return b
	}
	old := open()
	for base, state := range []checks.TestMapState{checks.TestMapActive, checks.TestMapOff} {
		if _, err := old.Put("o/m", base, checks.TestMap{State: state}, testmap.Actor{Type: event.ActorHuman}, checks.MapEdited); err != nil {
			t.Fatal(err)
		}
	}
	e, err := old.Export()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	export := string(data)
	cache := filepath.Join(t.TempDir(), "cache.json")
	if err := os.WriteFile(cache, []byte(`{"maps":{"o/c":{"repo":"o/c","revision":4,"state":"active","suites":[]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	late, stop := context.WithDeadline(context.Background(), time.Now())
	defer stop()
	ctxs := map[string]context.Context{"": context.Background(), "late": late, "canceled": canceled}
	for _, c := range []struct {
		name    string
		status  int
		body    string
		cut     bool
		base    string // "" is the server
		ctx     string // a key of ctxs
		offline bool   // the maps come from the cache
		err     error
	}{
		{name: "good", status: 200, body: export},
		{name: "empty body", status: 200, offline: true},
		{name: "cut body with the value", status: 200, body: export, cut: true},
		{name: "cut body in the value", status: 200, body: export[:20], cut: true, offline: true},
		{name: "not JSON", status: 200, body: "no", offline: true},
		{name: "not 2xx", status: 404, body: export, offline: true},
		{name: "no answer", base: "http://127.0.0.1:1", offline: true},
		{name: "time limit", base: "http://127.0.0.1:1", ctx: "late", offline: true},
		{name: "canceled", base: "http://127.0.0.1:1", ctx: "canceled", err: context.Canceled},
		{name: "bad URL", base: "http://[::1", ctx: "canceled", offline: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.base == "" {
				c.base = homeAnswer(t, c.status, c.body, c.cut).URL
			}
			b := open()
			b.CachePath = cache
			n, offline, err := b.TakeHome(ctxs[c.ctx], c.base, "tok")
			if !errors.Is(err, c.err) || offline != c.offline || (n > 0) != (c.err == nil) {
				t.Fatalf("%d %v %v", n, offline, err)
			}
			switch {
			case c.err != nil:
			case c.offline:
				if m, ok, _ := b.Map("o/c"); !ok || m.Revision != 4 {
					t.Fatalf("seeded %+v", m)
				}
			default:
				if h, _ := b.History("o/m", 0); len(h) != 2 {
					t.Fatalf("history %+v", h)
				}
			}
		})
	}
}
