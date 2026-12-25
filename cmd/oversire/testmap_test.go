package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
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

func init() {
	coverRoute("PUT /v1/test-maps", "testmap set")
	coverRoute("GET /v1/test-maps/history", "testmap history")
	coverRoute("GET /v1/test-maps/revision", "testmap show --revision")
	coverRoute("GET /v1/test-maps/outline", "testmap outline")
	coverRoute("POST /v1/test-maps/restore", "testmap restore")
	coverRoute("POST /v1/test-maps/proposal", "testmap propose")
	coverRoute("POST /v1/test-maps/decide", "testmap decide")
	coverRoute("POST /v1/test-maps/ask", "testmap ask")
}

// mapDaemon serves the test map routes at revision 3 and records each write.
type mapDaemon struct {
	method, path, query string
	body                []byte
	state               wire.TestMapState
	pending             *wire.TestMapProposal
}

func (d *mapDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m := wire.TestMap{Repo: "o/m", Revision: 3, State: d.state, Pending: d.pending, Suites: []wire.TestMapSuite{{ID: "go:.", Kind: wire.TestMapGo, Root: "."}}}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/test-maps":
		json.NewEncoder(w).Encode(wire.TestMapsPage{Maps: []wire.TestMapView{{TestMap: m}}})
		return
	case r.Method == http.MethodGet && r.URL.Path == "/v1/test-maps/history":
		at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
		json.NewEncoder(w).Encode(wire.TestMapHistory{Revisions: []wire.TestMapRevision{{Repo: "o/m", Revision: 3, At: at, Actor: "flarco", Action: wire.MapEdited, Summary: "added a rule"}}})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/test-maps/revision":
		json.NewEncoder(w).Encode(wire.TestMapRevision{Repo: "o/m", Revision: 2, Action: wire.MapCreated, Actor: "oversire", Map: m})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/test-maps/outline":
		json.NewEncoder(w).Encode(wire.TestMapOutline{Repo: "o/m", Paths: []string{"a.go", "b/c.go"}, Dirs: []wire.TestDirCount{{Dir: "b/", Files: 1}}, Manifests: []string{"go.mod"}})
	default:
		d.method, d.path, d.query = r.Method, r.URL.Path, r.URL.RawQuery
		d.body, _ = io.ReadAll(r.Body)
		m.Revision = 4
		json.NewEncoder(w).Encode(m)
	}
}

func writeTempFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "map.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTestmapHistoryRestore(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &mapDaemon{state: wire.TestMapActive}
	fakeDaemon(t, c, d)
	ctx := context.Background()
	if err := c.testmap(ctx, []string{"history", "--repo", "o/m", "--limit", "5"}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "flarco") || !strings.Contains(s, "added a rule") {
		t.Errorf("history %q", s)
	}
	out.Reset()
	if err := c.testmap(ctx, []string{"show", "--repo", "o/m", "--revision", "2"}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "o/m  rev 2  created  oversire") || !strings.Contains(s, "suite go:.") {
		t.Errorf("revision %q", s)
	}
	out.Reset()
	if err := c.testmap(ctx, []string{"restore", "2", "--repo", "o/m", "--project", "OVERSIRE"}); err != nil {
		t.Fatal(err)
	}
	var got wire.TestMapRestore
	json.Unmarshal(d.body, &got)
	if d.method != "POST" || d.path != "/v1/test-maps/restore" || d.query != "repo=o%2Fm" || got != (wire.TestMapRestore{Revision: 2, Base: 3, Project: "OVERSIRE"}) {
		t.Errorf("restore %s %s %s %+v", d.method, d.path, d.query, got)
	}
	if !strings.Contains(out.String(), "o/m: revision 4, active, 1 suites.") {
		t.Errorf("out %q", out.String())
	}
	if err := c.testmap(ctx, []string{"restore", "--repo", "o/m", "--base", "1", "5"}); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(d.body, &got)
	if got.Base != 1 || got.Revision != 5 {
		t.Errorf("--base %+v", got)
	}
	for _, bad := range [][]string{{"restore", "--repo", "o/m"}, {"restore", "x", "--repo", "o/m"}, {"show", "--repo", "o/m", "--revision", "-1"}} {
		if err := c.testmap(ctx, bad); exitCode(err) != 2 {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

func TestTestmapDecide(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &mapDaemon{state: wire.TestMapOff, pending: &wire.TestMapProposal{Mode: "draft", Suites: []wire.TestMapSuite{}}}
	fakeDaemon(t, c, d)
	ctx := context.Background()
	if err := c.testmap(ctx, []string{"decide", "accept", "--repo", "o/m", "--file", writeTempFile(t, `{"suites":[{"id":"go:.","kind":"go","root":"."}]}`)}); err != nil {
		t.Fatal(err)
	}
	var got wire.TestMapDecide
	json.Unmarshal(d.body, &got)
	if d.path != "/v1/test-maps/decide" || !got.Approve || got.Base != 3 || len(got.Suites) != 1 {
		t.Errorf("accept %s %+v", d.path, got)
	}
	if !strings.Contains(out.String(), "A proposal (draft) waits.") {
		t.Errorf("out %q", out.String())
	}
	if err := c.testmap(ctx, []string{"decide", "reject", "--repo", "o/m"}); err != nil {
		t.Fatal(err)
	}
	got = wire.TestMapDecide{}
	json.Unmarshal(d.body, &got)
	if got.Approve || got.Suites != nil {
		t.Errorf("reject %+v", got)
	}
	if err := c.testmap(ctx, []string{"decide", "maybe", "--repo", "o/m"}); exitCode(err) != 2 {
		t.Errorf("maybe: %v", err)
	}
}

func TestTestmapAsk(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &mapDaemon{state: wire.TestMapActive, pending: &wire.TestMapProposal{Mode: "check", Suites: []wire.TestMapSuite{}}}
	fakeDaemon(t, c, d)
	if err := c.testmap(context.Background(), []string{"ask", "o/m", "--mode", "check"}); err != nil {
		t.Fatal(err)
	}
	if d.path != "/v1/test-maps/ask" || d.query != "mode=check&repo=o%2Fm" || !strings.Contains(out.String(), "A proposal (check) waits.") {
		t.Errorf("%s %s %q", d.path, d.query, out.String())
	}
	if err := c.testmap(context.Background(), []string{"ask", "o/m", "--mode", "guess"}); exitCode(err) != 2 {
		t.Error(err)
	}
}

func TestTestmapSet(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &mapDaemon{state: wire.TestMapOff}
	fakeDaemon(t, c, d)
	ctx := context.Background()
	file := writeTempFile(t, `{"suites":[{"id":"go:.","kind":"go","root":"."}]}`)
	if err := c.testmap(ctx, []string{"set", "--repo", "o/m", "--file", file, "--json"}); err != nil {
		t.Fatal(err)
	}
	var put wire.TestMapPut
	json.Unmarshal(d.body, &put)
	if d.method != "PUT" || d.path != "/v1/test-maps" || put.Base != 3 || put.State != wire.TestMapOff || len(put.Suites) != 1 {
		t.Errorf("set %s %s %+v", d.method, d.path, put)
	}
	var m wire.TestMap
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m.Revision != 4 {
		t.Errorf("json %v %s", err, out.String())
	}
	if err := c.testmap(ctx, []string{"set", "--repo", "o/m", "--base", "0", "--file", writeTempFile(t, `{"state":"active","suites":[]}`)}); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(d.body, &put)
	if put.Base != 0 || put.State != wire.TestMapActive {
		t.Errorf("--base %+v", put)
	}
	// stdin
	c2, _, _ := testCLI(t, `{"suites":[]}`)
	fakeDaemon(t, c2, d)
	if err := c2.testmap(ctx, []string{"set", "--repo", "o/m", "--file", "-"}); err != nil {
		t.Fatal(err)
	}
	// propose
	if err := c.testmap(ctx, []string{"propose", "--repo", "o/m", "--mode", "draft", "--engine", "m1", "--project", "OVERSIRE", "--file", writeTempFile(t, `{"suites":[],"notes":["n"]}`)}); err != nil {
		t.Fatal(err)
	}
	var p wire.TestMapProposal
	json.Unmarshal(d.body, &p)
	if d.path != "/v1/test-maps/proposal" || d.query != "project=OVERSIRE&repo=o%2Fm" || p.Mode != "draft" || p.Base != 3 || p.Engine != "m1" || len(p.Notes) != 1 {
		t.Errorf("propose %s %s %+v", d.path, d.query, p)
	}
	for _, bad := range [][]string{{"set", "--repo", "o/m"}, {"propose", "--repo", "o/m", "--file", file}, {"propose", "--repo", "o/m", "--file", file, "--mode", "x"}} {
		if err := c.testmap(ctx, bad); exitCode(err) != 2 {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if err := c.testmap(ctx, []string{"set", "--repo", "o/m", "--file", writeTempFile(t, `{nope`)}); exitCode(err) != 2 {
		t.Errorf("bad JSON: %v", err)
	}
}

func TestTestmapOutline(t *testing.T) {
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, &mapDaemon{})
	ctx := context.Background()
	if err := c.testmap(ctx, []string{"outline", "--repo", "o/m"}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "o/m  2 paths in 1 folders") || !strings.Contains(s, "go.mod") || !strings.Contains(s, "b/") {
		t.Errorf("outline %q", s)
	}
	out.Reset()
	if err := c.testmap(ctx, []string{"outline", "--repo", "o/m", "--json"}); err != nil {
		t.Fatal(err)
	}
	var o wire.TestMapOutline
	if err := json.Unmarshal(out.Bytes(), &o); err != nil || len(o.Paths) != 2 {
		t.Errorf("json %v %s", err, out.String())
	}
}
