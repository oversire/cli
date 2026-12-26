package testmap

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

type fakeHome struct {
	base string
	self bool
}

func (h *fakeHome) MirrorHome() (string, string, bool) { return h.base, "tok", h.self }

func TestClientOfflineCache(t *testing.T) {
	m := wire.TestMap{Repo: "o/m", Revision: 2, State: wire.TestMapActive, Suites: goSuite()}
	var forwarded string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded = r.Header.Get("X-OverSire-Forwarded")
		_ = json.NewEncoder(w).Encode(wire.TestMapsPage{Maps: []wire.TestMapView{{TestMap: m}}})
	}))
	home := &fakeHome{base: srv.URL}
	c := newTestClient(home, filepath.Join(t.TempDir(), "cache.json"), srv.Client())
	got, ok, err := c.Map(context.Background(), "o/m")
	if err != nil || !ok || got.Revision != 2 || forwarded != "1" {
		t.Fatalf("%v %v %+v %q", err, ok, got, forwarded)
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

func newTestClient(home Home, cache string, hc *http.Client) *Client {
	return NewClient(home, nil, "", cache, hc)
}

// The daemon of home gets no credential and no forwarded mark.
func TestClientOnHome(t *testing.T) {
	var auth, forwarded []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		auth, forwarded = r.Header.Values("Authorization"), r.Header.Values("X-OverSire-Forwarded")
	}))
	defer srv.Close()
	c := NewClient(&fakeHome{base: "http://127.0.0.1:1", self: true}, nil, srv.URL, "", srv.Client())
	if err := c.PutGraph(context.Background(), wire.TestGraph{Repo: "o/m"}); err != nil || auth != nil || forwarded != nil {
		t.Fatalf("%v %q %q", err, auth, forwarded)
	}
}

// homeAnswer serves one answer. cut declares more bytes than it sends, so the read of the body fails.
func homeAnswer(t *testing.T, status int, body string, cut bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
		bad    bool   // Map and PutGraph give a *HomeError with this status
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
			srv := homeAnswer(t, c.status, c.body, c.cut)
			cl := newTestClient(&fakeHome{base: srv.URL}, "", srv.Client())
			_, found, err := cl.Map(context.Background(), "o/m")
			if found != c.found || (err == nil) != (c.mapErr == "") || err != nil && !strings.Contains(err.Error(), c.mapErr) {
				t.Fatalf("map: %v %v", found, err)
			}
			var he *HomeError
			if errors.As(err, &he) != c.bad || c.bad && he.Status != c.status {
				t.Fatalf("map error: %#v", err)
			}
			// A call with no answer value reads no body.
			err = cl.PutGraph(context.Background(), wire.TestGraph{Repo: "o/m"})
			if errors.As(err, &he) != c.bad || !c.bad && err != nil {
				t.Fatalf("graph: %v", err)
			}
		})
	}
}

func TestClientNoAnswer(t *testing.T) {
	cl := newTestClient(&fakeHome{base: "http://127.0.0.1:1"}, "", &http.Client{})
	err := cl.PutGraph(context.Background(), wire.TestGraph{Repo: "o/m"})
	var he *HomeError
	if !errors.As(err, &he) || he.Status != 0 || !Offline(err) || !strings.HasPrefix(he.Text, `home is offline: Put "http://127.0.0.1:1/v1/test-maps/graph?repo=o%2Fm": `) {
		t.Fatalf("no answer: %v", err)
	}
	cl = newTestClient(&fakeHome{base: "http://[::1"}, "", &http.Client{})
	if err := cl.PutGraph(context.Background(), wire.TestGraph{}); err == nil || errors.As(err, &he) {
		t.Fatalf("bad URL: %v", err)
	}
	cl = newTestClient(&fakeHome{}, "", &http.Client{})
	if err := cl.PutGraph(context.Background(), wire.TestGraph{}); err == nil || err.Error() != "The group has no home." {
		t.Fatalf("no home: %v", err)
	}
}

func TestBookTakeHomeAnswers(t *testing.T) {
	const export = `{"maps":[{"repo":"o/m","revision":2,"state":"active","suites":[]}],"revisions":[],"settings":[]}`
	cache := writeCache(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	late, stop := context.WithDeadline(context.Background(), time.Now())
	defer stop()
	for _, c := range []struct {
		name    string
		status  int
		body    string
		cut     bool
		base    string // "" is the server
		ctx     context.Context
		offline bool // the maps come from the cache
		err     error
	}{
		{name: "good", status: 200, body: export},
		{name: "empty body", status: 200, offline: true},
		{name: "cut body with the value", status: 200, body: export, cut: true},
		{name: "cut body in the value", status: 200, body: export[:20], cut: true, offline: true},
		{name: "not JSON", status: 200, body: "no", offline: true},
		{name: "not 2xx", status: 404, body: export, offline: true},
		{name: "no answer", base: "http://127.0.0.1:1", offline: true},
		{name: "time limit", base: "http://127.0.0.1:1", ctx: late, offline: true},
		{name: "canceled", base: "http://127.0.0.1:1", ctx: canceled, err: context.Canceled},
		{name: "bad URL", base: "http://[::1", ctx: canceled, offline: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.base == "" {
				c.base = homeAnswer(t, c.status, c.body, c.cut).URL
			}
			if c.ctx == nil {
				c.ctx = context.Background()
			}
			b := openBook(t)
			b.CachePath = cache
			n, offline, err := b.TakeHome(c.ctx, c.base, "tok")
			if !errors.Is(err, c.err) || offline != c.offline || (n == 1) != (c.err == nil) {
				t.Fatalf("%d %v %v", n, offline, err)
			}
			if c.err != nil {
				return
			}
			want := "o/m"
			if c.offline {
				want = "o/c"
			}
			if _, ok, _ := b.Map(want); !ok {
				t.Fatalf("no map of %s", want)
			}
		})
	}
}

// writeCache writes a map cache with the map o/c.
func writeCache(t *testing.T) string {
	t.Helper()
	cache := filepath.Join(t.TempDir(), "cache.json")
	c := &Client{cache: cache}
	c.remember(wire.TestMap{Repo: "o/c", Revision: 4, State: wire.TestMapActive, Suites: goSuite()})
	return cache
}
