package testmap

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// OpenDB gives a core.db with the tables of the test maps, after the copy of the old files of dir.
func OpenDB(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := MoveState(t.Context(), dir, db); err != nil {
		t.Fatal(err)
	}
	return db
}

func openBook(t *testing.T) *Book {
	t.Helper()
	return NewBook(OpenDB(t, t.TempDir()), func() time.Time { return t0 })
}

func goSuite(rules ...checks.TestMapRule) []checks.TestMapSuite {
	return []checks.TestMapSuite{{ID: "go:.", Kind: checks.TestMapGo, Root: ".", Rules: append(DefaultRules(), rules...)}}
}

var (
	human  = Actor{Type: event.ActorHuman, Via: "app@mbp"}
	system = Actor{Type: event.ActorSystem, Name: "oversire", Via: "daemon"}
)

func TestBookPutRevisions(t *testing.T) {
	b := openBook(t)
	m, err := b.Put("o/m", 0, checks.TestMap{State: checks.TestMapActive, Suites: goSuite()}, system, checks.MapCreated)
	if err != nil || m.Revision != 1 {
		t.Fatalf("%v %+v", err, m)
	}
	m, err = b.Put("o/m", 1, checks.TestMap{State: checks.TestMapActive, Suites: goSuite(checks.TestMapRule{Glob: "Contract/**", Target: checks.TargetAll})}, human, checks.MapEdited)
	if err != nil || m.Revision != 2 {
		t.Fatalf("%v %+v", err, m)
	}
	h, err := b.History("o/m", 0)
	if err != nil || len(h) != 2 || h[0].Revision != 2 || h[0].Via != "app@mbp" || h[1].Action != checks.MapCreated || len(h[0].Map.Suites) != 1 {
		t.Fatalf("%v %+v", err, h)
	}
	if _, err := b.Put("o/m", 0, checks.TestMap{State: checks.TestMapActive, Suites: goSuite(checks.TestMapRule{Glob: "../x", Target: checks.TargetAll})}, human, checks.MapEdited); !errors.Is(err, ErrStale) {
		t.Fatalf("stale base: %v", err)
	}
	if _, err := b.Put("o/m", 2, checks.TestMap{State: checks.TestMapActive, Suites: goSuite(checks.TestMapRule{Glob: "../x", Target: checks.TargetAll})}, human, checks.MapEdited); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad glob: %v", err)
	}
}

func TestBookRestore(t *testing.T) {
	b := openBook(t)
	_, _ = b.Put("o/m", 0, checks.TestMap{State: checks.TestMapActive, Suites: goSuite()}, system, checks.MapCreated)
	_, _ = b.Put("o/m", 1, checks.TestMap{State: checks.TestMapOff, Suites: goSuite()}, human, checks.MapEdited)
	m, err := b.Restore("o/m", 1, 2, human)
	if err != nil || m.Revision != 3 || m.State != checks.TestMapActive {
		t.Fatalf("%v %+v", err, m)
	}
	if _, err := b.Restore("o/m", 1, 2, human); !errors.Is(err, ErrStale) {
		t.Fatalf("stale restore: %v", err)
	}
}

func TestBookKeeps100(t *testing.T) {
	b := openBook(t)
	state := []checks.TestMapState{checks.TestMapActive, checks.TestMapOff}
	for i := 0; i < 105; i++ {
		if _, err := b.Put("o/m", i, checks.TestMap{State: state[i%2], Suites: goSuite()}, human, checks.MapEdited); err != nil {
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
	ai := Actor{Type: event.ActorAgent, Name: "ai:claude", Via: "daemon"}
	m, err := b.Propose("o/m", checks.TestMapProposal{Mode: "draft", Suites: goSuite()}, ai)
	if err != nil || m.Revision != 1 || m.State != checks.TestMapOff || m.Pending == nil {
		t.Fatalf("%v %+v", err, m)
	}
	m, err = b.Decide("o/m", 1, false, nil, human)
	if err != nil || m.Pending != nil || m.Revision != 1 {
		t.Fatalf("reject %v %+v", err, m)
	}
	if _, err := b.Decide("o/m", 1, true, nil, human); !errors.Is(err, ErrNoProposal) {
		t.Fatalf("no proposal: %v", err)
	}
	_, _ = b.Propose("o/m", checks.TestMapProposal{Mode: "draft", Suites: goSuite()}, ai)
	m, err = b.Decide("o/m", 1, true, nil, human)
	if err != nil || m.Revision != 2 || m.State != checks.TestMapActive || m.Pending != nil {
		t.Fatalf("approve %v %+v", err, m)
	}
	if h, _ := b.History("o/m", 1); h[0].Action != checks.MapApproved {
		t.Fatalf("history %+v", h)
	}
}

func TestBookSettings(t *testing.T) {
	b := openBook(t)
	s, err := b.Settings("o/m")
	if err != nil || s.Repo != "o/m" || s.PushCheck != checks.PushCheckWarn {
		t.Fatalf("defaults %v %+v", err, s)
	}
	s.PushCheck = checks.PushCheckBlock
	if s, err = b.PutSettings(s, human); err != nil || s.UpdatedAt.IsZero() {
		t.Fatalf("%v %+v", err, s)
	}
	if got, _ := b.Settings("o/m"); got.PushCheck != checks.PushCheckBlock {
		t.Fatalf("got %+v", got)
	}
	if _, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "bad"}, human); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad repo: %v", err)
	}
}

func TestPutSettingsChecksLinks(t *testing.T) {
	b := openBook(t)
	for _, l := range []string{"o/n", "../x", "../../x", "../a/b", "Org-1/na.me"} {
		if _, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "o/m", Links: []string{l}}, human); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
	}
	for _, l := range []string{"", "x", "o/", "/n", "a/b/c", "../../../x", "..", "../", "../..", "../a/../b", "./x", "/abs/x", "o/..", "o/n m"} {
		_, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "o/m", Links: []string{l}}, human)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "is not owner/name or a path such as ../name.") {
			t.Fatalf("%q: %v", l, err)
		}
	}
}

func TestBookSettingsPins(t *testing.T) {
	b := openBook(t)
	got, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "o/m", Pins: []string{"node@22.19.0", "golangci-lint@2.14.0", "npm:@biomejs/biome@1.9.4"}}, human)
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
	if _, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "o/m", Pins: []string{}}, human); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := b.read().QueryRowContext(t.Context(), `SELECT body FROM testmap_settings WHERE repo = ?`, "o/m").Scan(&body); err != nil || strings.Contains(body, "pins") {
		t.Fatalf("%s %v", body, err)
	}
}

func TestPutSettingsWrappers(t *testing.T) {
	b := openBook(t)
	got, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "o/m", Wrappers: []string{"./scripts/x.sh", "a/../scripts/b.sh", "scripts/x.sh"}}, human)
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
		if _, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "o/m", Wrappers: bad}, human); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if _, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "o/m", Wrappers: many[:32]}, human); err != nil {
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
			got, err := b.PutSettings(checks.VerifyRepoSettings{Repo: "o/m", OS: c.os}, human)
			if errors.Is(err, ErrInvalid) != c.bad || !c.bad && (err != nil || !slices.Equal(got.OS, c.want)) {
				t.Fatalf("%v %v", got.OS, err)
			}
		})
	}
}
