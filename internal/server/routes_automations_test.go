package server_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/server"
)

func TestMemory(t *testing.T) {
	newMemory := func(t *testing.T) *automation.Memory {
		dir := t.TempDir()
		return automation.NewMemory(filepath.Join(dir, "automation"), automation.NewAdopter("", filepath.Join(dir, "adopted.json")))
	}
	old := newMemory(t)
	if err := old.Save("guard", map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for _, route := range server.NewAutomationMemory(old).Routes() {
		mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, req *http.Request) {
			kind := fleet.DeviceKind(req.Header.Get("Authorization")[len("Bearer "):]) // the token names the caller
			route.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Kind: string(kind)})))
		})
	}
	home, without := httptest.NewServer(mux), httptest.NewServer(http.NotFoundHandler())
	gone := httptest.NewServer(nil)
	gone.Close()
	t.Cleanup(home.Close)
	t.Cleanup(without.Close)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		server.WriteJSON(w, http.StatusOK, map[string]int{"../guard": 2})
	}))
	t.Cleanup(bad.Close)
	for _, c := range []struct {
		name, base     string
		kind           fleet.DeviceKind
		records        int
		offline, fails bool
	}{
		{name: "a copy to a new home", base: home.URL, kind: fleet.DeviceDaemon, records: 1},
		{name: "only a daemon reads it", base: home.URL, kind: fleet.DeviceCLI, fails: true},
		{name: "an old home with no route", base: without.URL, kind: fleet.DeviceDaemon},
		{name: "a home that is off", base: gone.URL, kind: fleet.DeviceDaemon, offline: true},
		{name: "a name with a path", base: bad.URL, kind: fleet.DeviceDaemon, fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMemory(t)
			records, offline, err := server.NewAutomationMemory(m).TakeHome(t.Context(), c.base, string(c.kind))
			if records != c.records || offline != c.offline || (err != nil) != c.fails {
				t.Errorf("records %d, offline %v: %v", records, offline, err)
			}
			got := map[string]int{}
			if err := m.Load("guard", &got); err != nil || got["n"] != c.records {
				t.Errorf("memory: %v %v", got, err)
			}
		})
	}
}
