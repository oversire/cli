package testmap

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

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
	c := NewClient(home, nil, "", filepath.Join(t.TempDir(), "cache.json"), srv.Client())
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
