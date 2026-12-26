package testmap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func openBook(t *testing.T) *Book {
	t.Helper()
	b, err := Open(filepath.Join(t.TempDir(), "testmaps.db"), func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func goSuite(rules ...wire.TestMapRule) []wire.TestMapSuite {
	return []wire.TestMapSuite{{ID: "go:.", Kind: wire.TestMapGo, Root: ".", Rules: append(DefaultRules(), rules...)}}
}

var human = Actor{Type: wire.ActorHuman, Via: "app@mbp"}

func TestBookPutRevisions(t *testing.T) {
	b := openBook(t)
	m, err := b.Put("o/m", 0, wire.TestMap{State: wire.TestMapActive, Suites: goSuite()}, system, wire.MapCreated)
	if err != nil || m.Revision != 1 {
		t.Fatalf("%v %+v", err, m)
	}
	m, err = b.Put("o/m", 1, wire.TestMap{State: wire.TestMapActive, Suites: goSuite(wire.TestMapRule{Glob: "Contract/**", Target: wire.TargetAll})}, human, wire.MapEdited)
	if err != nil || m.Revision != 2 {
		t.Fatalf("%v %+v", err, m)
	}
	h, err := b.History("o/m", 0)
	if err != nil || len(h) != 2 || h[0].Revision != 2 || h[0].Via != "app@mbp" || h[1].Action != wire.MapCreated || len(h[0].Map.Suites) != 1 {
		t.Fatalf("%v %+v", err, h)
	}
	if _, err := b.Put("o/m", 0, wire.TestMap{State: wire.TestMapActive, Suites: goSuite(wire.TestMapRule{Glob: "../x", Target: wire.TargetAll})}, human, wire.MapEdited); !errors.Is(err, ErrStale) {
		t.Fatalf("stale base: %v", err)
	}
	if _, err := b.Put("o/m", 2, wire.TestMap{State: wire.TestMapActive, Suites: goSuite(wire.TestMapRule{Glob: "../x", Target: wire.TargetAll})}, human, wire.MapEdited); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad glob: %v", err)
	}
}

func TestBookRestore(t *testing.T) {
	b := openBook(t)
	_, _ = b.Put("o/m", 0, wire.TestMap{State: wire.TestMapActive, Suites: goSuite()}, system, wire.MapCreated)
	_, _ = b.Put("o/m", 1, wire.TestMap{State: wire.TestMapOff, Suites: goSuite()}, human, wire.MapEdited)
	m, err := b.Restore("o/m", 1, 2, human)
	if err != nil || m.Revision != 3 || m.State != wire.TestMapActive {
		t.Fatalf("%v %+v", err, m)
	}
	if _, err := b.Restore("o/m", 1, 2, human); !errors.Is(err, ErrStale) {
		t.Fatalf("stale restore: %v", err)
	}
}

func TestBookKeeps100(t *testing.T) {
	b := openBook(t)
	state := []wire.TestMapState{wire.TestMapActive, wire.TestMapOff}
	for i := 0; i < 105; i++ {
		if _, err := b.Put("o/m", i, wire.TestMap{State: state[i%2], Suites: goSuite()}, human, wire.MapEdited); err != nil {
			t.Fatal(err)
		}
	}
	h, _ := b.History("o/m", 0)
	if len(h) != 100 || h[0].Revision != 105 || h[99].Revision != 6 {
		t.Fatalf("kept %d, newest %d, oldest %d", len(h), h[0].Revision, h[len(h)-1].Revision)
	}
}

func TestBookProposeDecide(t *testing.T) {
	b := openBook(t)
	ai := Actor{Type: wire.ActorAgent, Name: "ai:claude", Via: "daemon"}
	m, err := b.Propose("o/m", wire.TestMapProposal{Mode: "draft", Suites: goSuite()}, ai)
	if err != nil || m.Revision != 1 || m.State != wire.TestMapOff || m.Pending == nil {
		t.Fatalf("%v %+v", err, m)
	}
	m, err = b.Decide("o/m", 1, false, nil, human)
	if err != nil || m.Pending != nil || m.Revision != 1 {
		t.Fatalf("reject %v %+v", err, m)
	}
	if _, err := b.Decide("o/m", 1, true, nil, human); !errors.Is(err, ErrNoProposal) {
		t.Fatalf("no proposal: %v", err)
	}
	_, _ = b.Propose("o/m", wire.TestMapProposal{Mode: "draft", Suites: goSuite()}, ai)
	m, err = b.Decide("o/m", 1, true, nil, human)
	if err != nil || m.Revision != 2 || m.State != wire.TestMapActive || m.Pending != nil {
		t.Fatalf("approve %v %+v", err, m)
	}
	if h, _ := b.History("o/m", 1); h[0].Action != wire.MapApproved {
		t.Fatalf("history %+v", h)
	}
}

func TestBookSettings(t *testing.T) {
	b := openBook(t)
	s, err := b.Settings("o/m")
	if err != nil || s.Repo != "o/m" || s.PushCheck != wire.PushCheckWarn {
		t.Fatalf("defaults %v %+v", err, s)
	}
	s.PushCheck = wire.PushCheckBlock
	if s, err = b.PutSettings(s, human); err != nil || s.UpdatedAt.IsZero() {
		t.Fatalf("%v %+v", err, s)
	}
	if got, _ := b.Settings("o/m"); got.PushCheck != wire.PushCheckBlock {
		t.Fatalf("got %+v", got)
	}
	if _, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "bad"}, human); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad repo: %v", err)
	}
}

func TestBookTakeHome(t *testing.T) {
	old := openBook(t)
	_, _ = old.Put("o/m", 0, wire.TestMap{State: wire.TestMapActive, Suites: goSuite()}, system, wire.MapCreated)
	_, _ = old.Put("o/m", 1, wire.TestMap{State: wire.TestMapOff, Suites: goSuite()}, human, wire.MapEdited)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		e, _ := old.Export()
		_ = json.NewEncoder(w).Encode(e)
	}))
	defer srv.Close()
	b := openBook(t)
	n, offline, err := b.TakeHome(context.Background(), srv.URL, "tok")
	if err != nil || offline || n == 0 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	if h, _ := b.History("o/m", 0); len(h) != 2 {
		t.Fatalf("history %+v", h)
	}
	// The old home is offline: the cache seeds the maps.
	cache := filepath.Join(t.TempDir(), "cache.json")
	data, _ := json.Marshal(cacheFile{Maps: map[string]wire.TestMap{"o/c": {Repo: "o/c", Revision: 4, State: wire.TestMapActive, Suites: goSuite()}}})
	if err := os.WriteFile(cache, data, 0o600); err != nil {
		t.Fatal(err)
	}
	seeded := openBook(t)
	seeded.CachePath = cache
	late, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	n, offline, err = seeded.TakeHome(late, "http://127.0.0.1:1", "tok")
	if err != nil || !offline || n != 1 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	if m, ok, _ := seeded.Map("o/c"); !ok || m.Revision != 4 {
		t.Fatalf("seeded %+v", m)
	}
}

func TestPutSettingsChecksLinks(t *testing.T) {
	b := openBook(t)
	for _, l := range []string{"o/n", "../x", "../../x", "../a/b", "Org-1/na.me"} {
		if _, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "o/m", Links: []string{l}}, human); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
	}
	for _, l := range []string{"", "x", "o/", "/n", "a/b/c", "../../../x", "..", "../", "../..", "../a/../b", "./x", "/abs/x", "o/..", "o/n m"} {
		_, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "o/m", Links: []string{l}}, human)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "is not owner/name or a path such as ../name.") {
			t.Fatalf("%q: %v", l, err)
		}
	}
}

func TestBookSettingsPins(t *testing.T) {
	b := openBook(t)
	got, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "o/m", Pins: []string{"node@22.19.0", "golangci-lint@2.14.0", "npm:@biomejs/biome@1.9.4"}}, human)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"golangci-lint@2.14.0", "node@22.19.0", "npm:@biomejs/biome@1.9.4"}
	if !slices.Equal(got.Pins, want) {
		t.Fatalf("pins %v", got.Pins)
	}
	back, err := b.Settings("o/m")
	if err != nil || !slices.Equal(back.Pins, want) {
		t.Fatalf("%+v %v", back, err)
	}
	if _, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "o/m", Pins: []string{}}, human); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := b.db.QueryRow(`SELECT body FROM settings WHERE repo = ?`, "o/m").Scan(&body); err != nil || strings.Contains(body, "pins") {
		t.Fatalf("%s %v", body, err)
	}
}

func TestPutSettingsWrappers(t *testing.T) {
	b := openBook(t)
	got, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "o/m", Wrappers: []string{"./scripts/x.sh", "a/../scripts/b.sh", "scripts/x.sh"}}, human)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"scripts/b.sh", "scripts/x.sh"}; !slices.Equal(got.Wrappers, want) {
		t.Fatalf("wrappers %v", got.Wrappers)
	}
	back, err := b.Settings("o/m")
	if err != nil || !slices.Equal(back.Wrappers, got.Wrappers) {
		t.Fatalf("%+v %v", back, err)
	}
	many := make([]string, 33)
	for i := range many {
		many[i] = fmt.Sprintf("s%d.sh", i)
	}
	for _, bad := range [][]string{{"/abs"}, {"../x"}, {".."}, {""}, {"."}, {"a/../../x"}, many} {
		if _, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "o/m", Wrappers: bad}, human); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if _, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "o/m", Wrappers: many[:32]}, human); err != nil {
		t.Fatal(err)
	}
}

func TestBookSettingsOS(t *testing.T) {
	b := openBook(t)
	for _, c := range []struct {
		name     string
		os, want []string
		bad      bool
	}{
		{"any", []string{"any"}, []string{"linux", "mac", "windows"}, false},
		{"order and duplicates", []string{"mac", "linux", "mac"}, []string{"linux", "mac"}, false},
		{"empty", []string{}, nil, false},
		{"unknown", []string{"mac", "bsd"}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := b.PutSettings(wire.VerifyRepoSettings{Repo: "o/m", OS: c.os}, human)
			if errors.Is(err, ErrInvalid) != c.bad || !c.bad && (err != nil || !slices.Equal(got.OS, c.want)) {
				t.Fatalf("%v %v", got.OS, err)
			}
		})
	}
}
