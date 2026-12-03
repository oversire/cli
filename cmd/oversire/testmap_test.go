package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func TestTestmapExplainJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = "/src/m"
	var got wire.TestMapExplain
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/test-maps/explain" {
			http.NotFound(w, r)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
		json.NewEncoder(w).Encode(wire.VerifySelection{Mode: wire.SelectSome, Suite: "go:.", Revision: 3, Argv: []string{"go", "test", "./b"},
			Units: []wire.UnitState{{Name: "a", State: wire.UnitCached, PassAt: &at, PassMachine: "mini"}, {Name: "b", State: wire.UnitRun}}})
	}))
	if err := c.testmap(context.Background(), []string{"explain", "--json", "--", "go", "test", "./..."}); err != nil {
		t.Fatal(err)
	}
	if got.Dir != "/src/m" || strings.Join(got.Argv, " ") != "go test ./..." {
		t.Fatalf("request %+v", got)
	}
	var sel wire.VerifySelection
	if err := json.Unmarshal(out.Bytes(), &sel); err != nil || sel.Mode != wire.SelectSome || len(sel.Units) != 2 {
		t.Fatalf("%v %s", err, out)
	}
	out.Reset()
	if err := c.testmap(context.Background(), []string{"explain", "--", "go", "test", "./..."}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "Mode: some  suite go:.  rev 3") || !strings.Contains(s, "passed on mini") {
		t.Fatalf("text %q", s)
	}
}

func TestTestmapShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/test-maps" || r.URL.Query().Get("repo") != "o/m" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(wire.TestMapsPage{Maps: []wire.TestMapView{{
			TestMap: wire.TestMap{Repo: "o/m", Revision: 2, State: wire.TestMapActive, Suites: []wire.TestMapSuite{{ID: "go:.", Kind: wire.TestMapGo, Root: ".",
				Rules: []wire.TestMapRule{{Glob: "docs/**", Target: wire.TargetNone, Source: wire.SourceDefault}}}}},
			Graphs:   []wire.TestGraph{{Suite: "go:.", Units: []wire.TestGraphUnit{{Name: "a"}, {Name: "b"}}}},
			Unmapped: &wire.TestUnmapped{Files: 3, Dirs: []wire.TestDirCount{{Dir: "scripts/", Files: 3}}},
		}}})
	}))
	if err := c.testmap(context.Background(), []string{"show", "--repo", "o/m"}); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"o/m  rev 2  active", "suite go:.", "2 units", "docs/**", "-> none", "Unmapped: 3 files in scripts/"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %q", want, s)
		}
	}
	if err := c.testmap(context.Background(), []string{"nope"}); err == nil {
		t.Error("an unknown subcommand gave no error")
	}
}
