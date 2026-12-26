package testmap

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
)

var t0 = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

type selectRig struct {
	dir    string
	maps   *fakeMaps
	ledger *fakeLedger
	sel    *Selector
	builds int
}

func newRig(t *testing.T, withMap bool) *selectRig {
	t.Helper()
	r := &selectRig{maps: &fakeMaps{}, ledger: &fakeLedger{}}
	r.dir = repo(t, map[string]string{
		"go.mod": "module example.com/m\n", "a/a.go": "package a\n", "b/b.go": "package b\n", "docs/x.md": "# x\n",
		"Contract/x.json": "{}\n", "scripts/s.sh": "echo\n",
	})
	graph := checks.TestGraph{Kind: checks.TestMapGo, Units: []checks.TestGraphUnit{
		{Name: "a", Label: "example.com/m/a", Reads: []checks.TestRead{{Path: "a"}, {Path: "go.mod"}}, Args: []string{"./a"}},
		{Name: "b", Label: "example.com/m/b", Reads: []checks.TestRead{{Path: "b"}, {Path: "a"}, {Path: "go.mod"}}, Args: []string{"./b"}},
	}, Imports: map[string][]string{"a": nil, "b": {"a"}}}
	ad := fakeGo{graph: graph, builds: &r.builds}
	if withMap {
		r.maps.m = &checks.TestMap{Repo: "o/m", Revision: 3, State: checks.TestMapActive,
			Suites: []checks.TestMapSuite{{ID: "go:.", Kind: checks.TestMapGo, Root: ".", Rules: DefaultRules()}}}
	}
	r.sel = NewSelector(r.maps, r.ledger, execGit{}, []Adapter{ad, aiSuite{}}, NewGraphCache(t.TempDir(), 10), "mbp", func() time.Time { return t0 })
	return r
}

func (r *selectRig) req(argv ...string) Request {
	return Request{Dir: r.dir, Root: r.dir, Repo: "o/m", Argv: argv, Inputs: "in"}
}

func (r *selectRig) run(t *testing.T, req Request) checks.VerifySelection {
	t.Helper()
	sel, err := r.sel.Select(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return sel
}

func keysOf(sel checks.VerifySelection) map[string]string {
	out := map[string]string{}
	for _, u := range sel.Units {
		out[u.Name] = u.Key
	}
	return out
}

func (r *selectRig) pass(sel checks.VerifySelection, unit, machine string, at time.Time) {
	for _, u := range sel.Units {
		if u.Name == unit {
			_ = r.ledger.AddUnitPasses(context.Background(), []checks.UnitPass{{Key: u.Key, Repo: "o/m", Suite: sel.Suite, Unit: unit, Run: "vr_1", Machine: machine, At: at}})
		}
	}
}

func TestSelectSkipsPassedUnits(t *testing.T) {
	r := newRig(t, true)
	first := r.run(t, r.req("go", "test", "./..."))
	if first.Mode != checks.SelectAll || first.RunKey == "" || len(first.Units) != 2 {
		t.Fatalf("first %+v", first)
	}
	r.pass(first, "a", "mini", t0)
	sel := r.run(t, r.req("go", "test", "./..."))
	if sel.Mode != checks.SelectSome || strings.Join(sel.Argv, " ") != "go test ./b" {
		t.Fatalf("sel %+v", sel)
	}
	if sel.Units[0].State != checks.UnitCached || sel.Units[0].PassMachine != "mini" || sel.Units[1].State != checks.UnitRun {
		t.Fatalf("units %+v", sel.Units)
	}
}

func TestSelectAllPassedCached(t *testing.T) {
	r := newRig(t, true)
	first := r.run(t, r.req("go", "test", "./..."))
	r.pass(first, "a", "mini", t0)
	r.pass(first, "b", "mba", t0.Add(time.Minute))
	sel := r.run(t, r.req("go", "test", "./..."))
	at, machine := NewestPass(sel)
	if sel.Mode != checks.SelectCached || sel.RunKey == "" || machine != "mba" || !at.Equal(t0.Add(time.Minute)) {
		t.Fatalf("sel %+v", sel)
	}
}

func TestSelectUnmappedRunsAll(t *testing.T) {
	r := newRig(t, true)
	before := r.run(t, r.req("go", "test", "./..."))
	if before.Unmapped == 0 {
		t.Fatalf("no unmapped files: %+v", before)
	}
	writeFiles(t, r.dir, map[string]string{"scripts/s.sh": "echo 2\n"})
	after := keysOf(r.run(t, r.req("go", "test", "./...")))
	for name, k := range keysOf(before) {
		if after[name] == k {
			t.Errorf("the key of %s did not change", name)
		}
	}
}

func TestSelectNoneRule(t *testing.T) {
	r := newRig(t, true)
	before := keysOf(r.run(t, r.req("go", "test", "./...")))
	writeFiles(t, r.dir, map[string]string{"docs/x.md": "# changed\n"})
	after := keysOf(r.run(t, r.req("go", "test", "./...")))
	for name, k := range before {
		if after[name] != k {
			t.Errorf("the key of %s changed", name)
		}
	}
}

func TestSelectAllRule(t *testing.T) {
	r := newRig(t, true)
	r.maps.m.Suites[0].Rules = append(r.maps.m.Suites[0].Rules, checks.TestMapRule{Glob: "Contract/**", Target: checks.TargetAll})
	before := keysOf(r.run(t, r.req("go", "test", "./...")))
	writeFiles(t, r.dir, map[string]string{"Contract/x.json": "{\"a\":1}\n"})
	after := keysOf(r.run(t, r.req("go", "test", "./...")))
	if after["a"] == before["a"] || after["b"] == before["b"] {
		t.Fatalf("keys %v -> %v", before, after)
	}
}

func TestSelectUnitRule(t *testing.T) {
	r := newRig(t, true)
	r.maps.m.Suites[0].Rules = append(r.maps.m.Suites[0].Rules, checks.TestMapRule{Glob: "Contract/**", Target: checks.TargetUnits, Units: []string{"b"}})
	before := keysOf(r.run(t, r.req("go", "test", "./...")))
	writeFiles(t, r.dir, map[string]string{"Contract/x.json": "{\"a\":1}\n"})
	after := keysOf(r.run(t, r.req("go", "test", "./...")))
	if after["a"] != before["a"] || after["b"] == before["b"] {
		t.Fatalf("keys %v -> %v", before, after)
	}
}

func TestSelectFlagsInKey(t *testing.T) {
	r := newRig(t, true)
	plain := keysOf(r.run(t, r.req("go", "test", "./...")))
	race := keysOf(r.run(t, r.req("go", "test", "-race", "./...")))
	if plain["a"] == race["a"] {
		t.Fatal("-race did not change the key")
	}
}

func TestSelectFull(t *testing.T) {
	r := newRig(t, true)
	first := r.run(t, r.req("go", "test", "./..."))
	r.pass(first, "a", "mini", t0)
	req := r.req("go", "test", "./...")
	req.Full = true
	sel := r.run(t, req)
	if sel.Mode != checks.SelectFull || strings.Join(sel.Argv, " ") != "go test ./..." || sel.Units[0].State != checks.UnitRun || sel.Units[0].PassAt == nil {
		t.Fatalf("sel %+v", sel)
	}
}

func TestSelectOff(t *testing.T) {
	r := newRig(t, true)
	for _, argv := range [][]string{{"make", "test"}, {"go", "test", "example.com/m/a"}} {
		if sel := r.run(t, r.req(argv...)); sel.Mode != checks.SelectOff || sel.Reason == "" {
			t.Errorf("%v: %+v", argv, sel)
		}
	}
	r.maps.m.State = checks.TestMapOff
	if sel := r.run(t, r.req("go", "test", "./...")); sel.Mode != checks.SelectOff || !strings.Contains(sel.Reason, "off") {
		t.Errorf("map off: %+v", sel)
	}
	// No map and no build system.
	empty := newRig(t, false)
	empty.sel.adapters = []Adapter{aiSuite{}}
	if sel := empty.run(t, empty.req("go", "test", "./...")); sel.Mode != checks.SelectOff || empty.maps.creates != 0 {
		t.Errorf("no adapter: %+v", sel)
	}
	// swift test --filter is not a known form.
	if _, ok := newSwiftPM(nil).Match([]string{"swift", "test", "--filter", "X"}); ok {
		t.Error("swift test --filter matched")
	}
}

func TestSelectCreatesMap(t *testing.T) {
	r := newRig(t, false)
	r.run(t, r.req("go", "test", "./..."))
	sel := r.run(t, r.req("go", "test", "./..."))
	if r.maps.creates != 1 || sel.Mode != checks.SelectAll || r.maps.m.Suites[0].ID != "go:." {
		t.Fatalf("creates %d sel %+v", r.maps.creates, sel)
	}
}

func TestSelectStaleGraphRebuilds(t *testing.T) {
	r := newRig(t, true)
	r.run(t, r.req("go", "test", "./..."))
	r.run(t, r.req("go", "test", "./..."))
	if r.builds != 1 {
		t.Fatalf("builds %d with no change", r.builds)
	}
	if len(r.maps.graphs) != 1 || r.maps.graphs[0].Suite != "go:." || r.maps.graphs[0].Branch != "main" {
		t.Fatalf("graphs to home %+v", r.maps.graphs)
	}
	// A removed package leaves no unit. A command that names only that package gets no selection.
	if err := os.RemoveAll(filepath.Join(r.dir, "b")); err != nil {
		t.Fatal(err)
	}
	ad := r.sel.adapters[0].(fakeGo)
	ad.graph.Units = ad.graph.Units[:1]
	r.sel.adapters[0] = ad
	if sel := r.run(t, r.req("go", "test", "./...")); r.builds != 2 || len(sel.Units) != 1 || sel.Units[0].Name != "a" {
		t.Fatalf("builds %d, units %+v after a removed package", r.builds, sel.Units)
	}
	if sel := r.run(t, r.req("go", "test", "./b")); sel.Mode != checks.SelectOff || sel.Reason == "" {
		t.Fatalf("only the removed package: %+v", sel)
	}
	writeFiles(t, r.dir, map[string]string{"go.mod": "module example.com/m\n\ngo 1.22\n"})
	r.run(t, r.req("go", "test", "./..."))
	if r.builds != 3 {
		t.Fatalf("builds %d after a go.mod change", r.builds)
	}
}

func TestRunKeyOrder(t *testing.T) {
	argv := []string{"go", "test", "./a", "./b"}
	if RunKey(argv, []string{"k1", "k2"}) != RunKey(argv, []string{"k2", "k1"}) {
		t.Fatal("the order changed the key")
	}
	if RunKey(argv, []string{"k1"}) == RunKey(argv, []string{"k2"}) {
		t.Fatal("other units gave the same key")
	}
}

func TestDonePass(t *testing.T) {
	r := newRig(t, true)
	sel := r.run(t, r.req("go", "test", "./..."))
	done, err := r.sel.Done(context.Background(), sel, Outcome{Repo: "o/m", Passed: true, Run: "vr_2", Machine: "mbp", At: t0})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ledger.passes) != 2 || done.Units[0].State != checks.UnitPassed || done.Units[1].State != checks.UnitPassed {
		t.Fatalf("passes %v units %+v", r.ledger.passes, done.Units)
	}
}

func TestDoneFailParsed(t *testing.T) {
	r := newRig(t, true)
	sel := r.run(t, r.req("go", "test", "./..."))
	out := "ok  \texample.com/m/a\t0.1s\nFAIL\texample.com/m/b\t0.2s\nFAIL\n"
	done, err := r.sel.Done(context.Background(), sel, Outcome{Repo: "o/m", Output: []byte(out), Run: "vr_2", Machine: "mbp", At: t0})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ledger.passes) != 1 || r.ledger.passes[keysOf(sel)["a"]].Unit != "a" || done.Units[1].State != checks.UnitFailed {
		t.Fatalf("passes %v units %+v", r.ledger.passes, done.Units)
	}
}

func TestDoneSuspect(t *testing.T) {
	r := newRig(t, true)
	first := r.run(t, r.req("go", "test", "./..."))
	r.pass(first, "b", "mini", t0)
	req := r.req("go", "test", "./...")
	req.Full = true
	sel := r.run(t, req)
	out := "ok  \texample.com/m/a\t0.1s\nFAIL\texample.com/m/b\t0.2s\n"
	done, err := r.sel.Done(context.Background(), sel, Outcome{Repo: "o/m", Output: []byte(out), Run: "vr_3", Machine: "mbp", At: t0})
	if err != nil {
		t.Fatal(err)
	}
	if done.Units[1].State != checks.UnitSuspect || len(r.maps.suspects) != 1 || r.maps.suspects[0].Unit != "b" || r.maps.suspects[0].Run != "vr_3" {
		t.Fatalf("units %+v suspects %+v", done.Units, r.maps.suspects)
	}
}

func TestBuildNoBranch(t *testing.T) {
	r := newRig(t, true)
	var git execGit
	if _, err := git.Run(context.Background(), r.dir, "checkout", "-q", "--detach"); err != nil {
		t.Fatal(err)
	}
	r.run(t, r.req("go", "test", "./..."))
	if r.builds != 1 || len(r.maps.graphs) != 0 {
		t.Fatalf("a detached HEAD sent a graph: builds %d graphs %+v", r.builds, r.maps.graphs)
	}
	g, ok := r.sel.graphs.Newest("o/m", "go:.")
	if !ok || g.Branch != "" || len(g.Base) != 40 {
		t.Fatalf("graph %+v", g)
	}
}
