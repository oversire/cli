package testmap

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/checks"
)

func TestCargoBuild(t *testing.T) {
	data, err := os.ReadFile("testdata/cargo/metadata.json")
	if err != nil {
		t.Fatal(err)
	}
	run := &cannedRunner{out: map[string][]byte{"cargo": data}}
	g, err := newCargo(run).Build(context.Background(), "/ROOT")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.calls) != 1 || !slices.Contains(run.calls[0], "--no-deps") || !slices.Contains(run.calls[0], filepath.Join("/ROOT", "Cargo.toml")) {
		t.Fatalf("calls = %v", run.calls)
	}
	var names []string
	for _, u := range g.Units {
		names = append(names, u.Name+"="+u.Label)
	}
	if !slices.Equal(names, []string{"app=app", "gen=gen", "my-core=my_core"}) {
		t.Fatalf("units = %v", names)
	}
	gen := g.Units[1]
	if !slices.Equal(gen.Deps, []string{"app", "my-core"}) {
		t.Fatalf("gen deps = %v", gen.Deps)
	}
	want := []checks.TestRead{
		{Path: ".cargo/config.toml"}, {Path: "Cargo.lock"}, {Path: "Cargo.toml"},
		{Path: "crates/app", Deep: true}, {Path: "crates/core", Deep: true},
		{Path: "rust-toolchain"}, {Path: "rust-toolchain.toml"}, {Path: "tools/gen", Deep: true},
	}
	if !reflect.DeepEqual(gen.Reads, want) {
		t.Fatalf("gen reads = %+v", gen.Reads)
	}
	if core := g.Units[2]; len(core.Deps) != 0 || core.Reads[3] != (checks.TestRead{Path: "crates/core", Deep: true}) {
		t.Fatalf("core = %+v", core)
	}
}

func TestCargoDetect(t *testing.T) {
	files := []string{"Cargo.toml", "crates/a/Cargo.toml", "target/x/Cargo.toml"}
	if got := newCargo(nil).Detect(files); !slices.Equal(got, []string{"."}) {
		t.Fatalf("roots = %v", got)
	}
	files = []string{"rust/Cargo.toml", "rust/b/Cargo.toml", "tools/c/Cargo.toml"}
	if got := newCargo(nil).Detect(files); !slices.Equal(got, []string{"rust", "tools/c"}) {
		t.Fatalf("roots = %v", got)
	}
}

func TestCargoMatch(t *testing.T) {
	c := newCargo(nil)
	m, ok := c.Match([]string{"cargo", "test", "--workspace", "--features", "x", "parse", "--", "--nocapture"})
	if !ok || !m.Whole || !slices.Equal(m.Flags, []string{"--features", "x", "parse", "--", "--nocapture"}) {
		t.Fatalf("workspace = %+v %v", m, ok)
	}
	m, ok = c.Match([]string{"cargo", "+nightly", "test", "-p", "app", "--package=gen"})
	if !ok || m.Whole || !slices.Equal(m.Units, []string{"app", "gen"}) {
		t.Fatalf("packages = %+v %v", m, ok)
	}
	for _, argv := range [][]string{
		{"cargo", "build"},
		{"cargo", "test", "--workspace", "--exclude", "gen"},
		{"cargo", "test", "-p", "app@0.1.0"},
		{"cargo", "test", "--manifest-path", "x/Cargo.toml"},
	} {
		if _, ok := c.Match(argv); ok {
			t.Errorf("%v: match", argv)
		}
	}
}

func TestCargoRewrite(t *testing.T) {
	units := []checks.TestGraphUnit{{Name: "my-core"}, {Name: "app"}}
	argv := []string{"cargo", "test", "--workspace", "--release", "--", "--nocapture"}
	got := newCargo(nil).Rewrite(argv, Match{Whole: true}, units)
	want := []string{"cargo", "test", "-p", "app", "-p", "my-core", "--release", "--", "--nocapture"}
	if !slices.Equal(got, want) {
		t.Fatalf("rewrite = %v", got)
	}
}

func TestCargoResults(t *testing.T) {
	green := `     Running unittests src/lib.rs (target/debug/deps/app-36cef0fed6c4072a)

test result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s

     Running tests/it.rs (target/debug/deps/it-3fe270428408d624)
test it ... ok

test result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s

     Running unittests src/lib.rs (target/debug/deps/my_core-eb30ecaf14d7eaea)
test result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s

   Doc-tests app
test result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s
`
	p, f := newCargo(nil).Results([]byte(green))
	if !slices.Equal(p, []string{"app", "it", "my_core"}) || len(f) != 0 {
		t.Fatalf("green: passed %v failed %v", p, f)
	}
	red := `     Running unittests src/lib.rs (target/debug/deps/app-36cef0fed6c4072a)
test result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s
     Running unittests src/lib.rs (target/debug/deps/my_core-eb30ecaf14d7eaea)
test t::ok ... FAILED
test result: FAILED. 0 passed; 1 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s
error: test failed, to rerun pass ` + "`-p my-core --lib`"
	p, f = newCargo(nil).Results([]byte(red))
	if len(p) != 0 || !slices.Equal(f, []string{"my-core", "my_core"}) {
		t.Fatalf("red: passed %v failed %v", p, f)
	}
	p, f = newCargo(nil).Results([]byte("error: could not compile `my-core` (lib) due to 1 previous error\n"))
	if len(p) != 0 || !slices.Equal(f, []string{"my-core"}) {
		t.Fatalf("no build: passed %v failed %v", p, f)
	}
}
