package testmap

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/checks"
)

func TestMatchGlob(t *testing.T) {
	for _, c := range []struct {
		glob, path string
		want       bool
	}{
		{"**/*.md", "README.md", true},
		{"**/*.md", "docs/a/b.md", true},
		{"docs/**", "docs/a/b.txt", true},
		{"docs/**", "src/docs/a", false},
		{"*.go", "a.go", true},
		{"*.go", "x/a.go", false},
		{"LICENSE?", "LICENSE1", true},
		{"LICENSE?", "LICENSE", false},
		{"Contract/", "Contract/schema/a.json", true},
		{"Contract/", "Contracts/a.json", false},
	} {
		if got := MatchGlob(c.glob, c.path); got != c.want {
			t.Errorf("MatchGlob(%q, %q) = %v", c.glob, c.path, got)
		}
	}
	for _, bad := range []string{"", "../x", "a/../b", "/etc/**", strings.Repeat("a", 201)} {
		if CheckGlob(bad) == nil {
			t.Errorf("CheckGlob(%q) gave no error", bad)
		}
	}
	if err := CheckGlob("Sources/**/*.swift"); err != nil {
		t.Error(err)
	}
}

func TestCheckMap(t *testing.T) {
	ok := checks.TestMap{Repo: "o/r", State: checks.TestMapActive, Suites: []checks.TestMapSuite{{ID: "go:.", Kind: checks.TestMapGo, Root: ".", Rules: DefaultRules()}}}
	if err := Check(ok); err != nil {
		t.Fatal(err)
	}
	bad := ok
	bad.Suites = []checks.TestMapSuite{{ID: "ai:.", Kind: checks.TestMapAI, Root: ".", Command: []string{"make", "test"},
		Units: []checks.TestMapUnit{{Name: "a", Globs: []string{"a/**"}}, {Name: "a", Globs: []string{"b/**"}}}}}
	if Check(bad) == nil {
		t.Error("two units with one name")
	}
	bad.Suites[0].Units = bad.Suites[0].Units[:1]
	bad.Suites[0].Rules = []checks.TestMapRule{{Glob: "x/**", Target: checks.TargetUnits, Units: []string{"nope"}}}
	if Check(bad) == nil {
		t.Error("a rule names an unknown unit")
	}
}

func TestDiffSummary(t *testing.T) {
	a := checks.TestMap{Suites: []checks.TestMapSuite{{ID: "go:.", Rules: DefaultRules()}}}
	b := a
	b.Suites = []checks.TestMapSuite{{ID: "go:.", Rules: append(DefaultRules(), checks.TestMapRule{Glob: "scripts/**", Target: checks.TargetNone},
		checks.TestMapRule{Glob: "wire/**", Target: checks.TargetUnits, Units: []string{"wire"}})}}
	ch := Diff(a, b)
	if ch.Summary() != "2 rules added" || len(ch.Added()) != 2 || ch.Added()[1] != "go:. wire/** -> wire" {
		t.Fatalf("change %+v %q", ch, ch.Summary())
	}
}

func TestDetect(t *testing.T) {
	files := []string{"oversire/Package.swift", "cli/go.mod", "cli/testdata/x/go.mod", "cloud/package.json", "cloud/package-lock.json",
		"Cargo.toml", "vendor/x/go.mod", "README.md", "cli/testdata/x/Package.swift", "cli/testdata/x/package.json",
		"cli/testdata/x/package-lock.json", "cli/testdata/x/Cargo.toml", "cli/testdata/x/App.xcodeproj/project.pbxproj"}
	suites := Detect(Adapters(nil), files)
	var ids []string
	for _, s := range suites {
		ids = append(ids, s.ID)
		if len(s.Rules) == 0 {
			t.Errorf("%s has no default rules", s.ID)
		}
	}
	for _, want := range []string{"swiftpm:oversire", "go:cli", "node:cloud", "cargo:."} {
		if !slices.Contains(ids, want) {
			t.Errorf("suites %v have no %s", ids, want)
		}
	}
	if slices.Contains(ids, "go:vendor/x") || slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(id, "testdata") }) {
		t.Errorf("suites %v hold a vendored or testdata module", ids)
	}
}

func TestAISuiteRewrite(t *testing.T) {
	units := []checks.TestGraphUnit{{Name: "api", Args: []string{"TEST=api"}}, {Name: "web", Args: []string{"TEST=web"}}}
	got := aiSuite{}.Rewrite([]string{"make", "test"}, Match{Whole: true}, units)
	if strings.Join(got, " ") != "make test TEST=api TEST=web" {
		t.Fatalf("argv %v", got)
	}
	got = aiSuite{}.Rewrite([]string{"make", "test"}, Match{Whole: true}, []checks.TestGraphUnit{{Name: "all"}})
	if strings.Join(got, " ") != "make test" {
		t.Fatalf("argv %v", got)
	}
}

func TestSwiftPMBuild(t *testing.T) {
	data, err := os.ReadFile("testdata/swiftpm/describe.json")
	if err != nil {
		t.Fatal(err)
	}
	run := &cannedRunner{out: map[string][]byte{"swift": data}}
	g, err := newSwiftPM(run).Build(context.Background(), "/repo/oversire")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.calls) != 1 || !slices.Contains(run.calls[0], "describe") {
		t.Fatalf("calls %v", run.calls)
	}
	// A build in the same folder holds the SwiftPM lock (OVERSIRE-645).
	if i := slices.Index(run.calls[0], "--ignore-lock"); i < 0 || i > slices.Index(run.calls[0], "describe") {
		t.Fatalf("describe waits for the build lock: %v", run.calls[0])
	}
	var contract *checks.TestGraphUnit
	for i := range g.Units {
		if g.Units[i].Name == "ContractTests" {
			contract = &g.Units[i]
		}
	}
	if contract == nil {
		t.Fatalf("no ContractTests in %d units", len(g.Units))
	}
	if !slices.Contains(contract.Reads, checks.TestRead{Path: "Tests/ContractTests", Deep: true}) ||
		!slices.Contains(contract.Reads, checks.TestRead{Path: "Sources/OverSireCore", Deep: true}) ||
		!slices.Contains(contract.Reads, checks.TestRead{Path: "Package.swift"}) {
		t.Fatalf("reads %+v", contract.Reads)
	}
	for _, u := range g.Units {
		if strings.HasSuffix(u.Name, "Template") || u.Name == "OverSireCore" {
			t.Errorf("unit %s is not a test target", u.Name)
		}
	}
}

func TestSwiftPMMatchRewrite(t *testing.T) {
	a := newSwiftPM(nil)
	m, ok := a.Match([]string{"swift", "test"})
	if !ok || !m.Whole {
		t.Fatalf("swift test: %+v %v", m, ok)
	}
	if _, ok := a.Match([]string{"swift", "test", "--filter", "X"}); ok {
		t.Error("swift test --filter X matched")
	}
	got := a.Rewrite([]string{"swift", "test"}, m, []checks.TestGraphUnit{{Name: "B"}, {Name: "A"}})
	if strings.Join(got, " ") != `swift test --filter ^(A|B)\.` {
		t.Fatalf("argv %v", got)
	}
}

func TestSwiftPMResults(t *testing.T) {
	out := `Test Case '-[ContractTests.ContractTests testA]' passed (0.01 seconds).
/x/Tests/OverSireCoreTests/A.swift:9: error: -[OverSireCoreTests.ATests testB] : XCTAssertEqual failed
Test Case '-[OverSireCoreTests.ATests testB]' failed (0.02 seconds).
Test Case '-[OverSireCoreTests.ATests testC]' passed (0.01 seconds).
`
	p, f := newSwiftPM(nil).Results([]byte(out))
	if !slices.Equal(p, []string{"ContractTests"}) || !slices.Equal(f, []string{"OverSireCoreTests"}) {
		t.Fatalf("passed %v failed %v", p, f)
	}
	p, f = newSwiftPM(nil).Results([]byte("error: compile failed\nerror: fatalError\n"))
	if len(p) != 0 {
		t.Fatalf("a build failure gave passes %v %v", p, f)
	}
}

func TestGoBuild(t *testing.T) {
	data, err := os.ReadFile("testdata/go/list.json")
	if err != nil {
		t.Fatal(err)
	}
	g, err := goGraph(data, "/ROOT")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Units) != 2 || g.Units[0].Name != "a" || g.Units[1].Name != "b" {
		t.Fatalf("units %+v", g.Units)
	}
	b := g.Units[1]
	if b.Label != "example.com/m/b" || !slices.Equal(b.Args, []string{"./b"}) {
		t.Fatalf("b %+v", b)
	}
	for _, r := range []checks.TestRead{{Path: "b"}, {Path: "b/testdata", Deep: true}, {Path: "a"}, {Path: "c"}, {Path: "go.mod"}} {
		if !slices.Contains(b.Reads, r) {
			t.Errorf("b reads %+v, not %+v", b.Reads, r)
		}
	}
	if !slices.Contains(g.Imports["b"], "a") || !slices.Contains(g.Imports["b"], "c") {
		t.Errorf("imports %v", g.Imports)
	}
}

func TestGoStale(t *testing.T) {
	dir := t.TempDir()
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(dir+"/"+p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/m\n")
	write("b/b.go", "package b\nimport \"example.com/m/a\"\nvar X = a.Y + 1\n")
	g := checks.TestGraph{Imports: map[string][]string{"a": nil, "b": {"a"}, "c": nil}}
	a := newGoList(nil)
	if stale, err := a.Stale(context.Background(), dir, g, []string{"b/b.go"}); err != nil || stale {
		t.Fatalf("a body edit: %v %v", stale, err)
	}
	write("b/b.go", "package b\nimport (\"example.com/m/a\"; \"example.com/m/c\")\nvar X = a.Y + c.Z\n")
	if stale, _ := a.Stale(context.Background(), dir, g, []string{"b/b.go"}); !stale {
		t.Fatal("a new import is not stale")
	}
	if stale, _ := a.Stale(context.Background(), dir, g, []string{"d/new.go"}); !stale {
		t.Fatal("a new package is not stale")
	}
}

func TestGoMatch(t *testing.T) {
	a := newGoList(nil)
	m, ok := a.Match([]string{"go", "test", "-race", "./..."})
	if !ok || !m.Whole || !slices.Equal(m.Flags, []string{"-race"}) {
		t.Fatalf("./...: %+v %v", m, ok)
	}
	m, ok = a.Match([]string{"go", "test", "-run", "TestX", "./x/...", "./y"})
	if !ok || m.Whole || !slices.Equal(m.Units, []string{"x/...", "y"}) || !slices.Equal(m.Flags, []string{"-run", "TestX"}) {
		t.Fatalf("units: %+v %v", m, ok)
	}
	if _, ok := a.Match([]string{"go", "test", "example.com/m/a"}); ok {
		t.Error("an import path matched")
	}
	got := a.Rewrite([]string{"go", "test", "-race", "./...", "-args", "-v"}, m, []checks.TestGraphUnit{{Name: "b"}, {Name: "."}})
	if strings.Join(got, " ") != "go test -race . ./b -args -v" {
		t.Fatalf("argv %v", got)
	}
}

func TestGoResults(t *testing.T) {
	out := "ok  \texample.com/m/a\t0.01s\nFAIL\texample.com/m/b\t0.02s\n?   \texample.com/m/c\t[no test files]\nFAIL\n"
	p, f := newGoList(nil).Results([]byte(out))
	if !slices.Equal(p, []string{"example.com/m/a", "example.com/m/c"}) || !slices.Equal(f, []string{"example.com/m/b"}) {
		t.Fatalf("passed %v failed %v", p, f)
	}
}
