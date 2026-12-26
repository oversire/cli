package verify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMatchEachTool(t *testing.T) {
	for _, in := range []string{
		"go test ./...", "go build ./cmd/oversire", "go vet ./...",
		"swift test --filter X", "swift build -c release",
		"xcodebuild test -scheme A", "xcodebuild -scheme A build", "xcodebuild build-for-testing", "xcodebuild test-without-building",
		"cargo test", "cargo build --release", "cargo +nightly test", "cargo nextest run",
		"npm test", "pnpm test", "yarn test", "bun test", "npm run test", "npm run test:unit", "pnpm run build",
		"npx vitest run", "npx jest", "npx playwright test", "pnpm exec vitest", "npx --no-install vitest",
		"vitest", "jest", "pytest -x",
		"make test", "make -j4 check", "make build",
	} {
		r, ok := Match(in)
		if !ok {
			t.Errorf("%q: no match", in)
			continue
		}
		if !strings.HasPrefix(r.Replacement, "oversire verify -- ") || !strings.Contains(r.Reason, r.Replacement) {
			t.Errorf("%q: replacement %q", in, r.Replacement)
		}
	}
	if r, _ := Match("go test ./..."); r.Replacement != "oversire verify -- go test ./..." {
		t.Errorf("replacement %q", r.Replacement)
	}
	if r, _ := Match("/usr/local/go/bin/go test 'a b'"); r.Replacement != "oversire verify -- go test 'a b'" {
		t.Errorf("replacement %q", r.Replacement)
	}
}

func TestMatchCompound(t *testing.T) {
	r, ok := Match("cd cli && go test ./... 2>&1 | tail -20")
	if !ok || r.Command != "go test ./..." {
		t.Fatalf("got %+v %v", r, ok)
	}
}

func TestMatchOther(t *testing.T) {
	for _, in := range []string{
		"go run .", "go mod tidy", "npm install", "vitest --watch", "pytest --help", "make lint", "git status",
		"xcodebuild -version", "cargo fmt", "npm run lint", "npx tsc",
		"oversire verify -- go test", "OVERSIRE_VERIFY=off go test", "env OVERSIRE_VERIFY=off swift test",
		"go test 'unclosed", "",
	} {
		if r, ok := Match(in); ok {
			t.Errorf("%q matched: %+v", in, r)
		}
	}
}

func TestGateRefuse(t *testing.T) {
	bash := json.RawMessage(`{"command":"go test ./..."}`)
	g := NewGate(func(string) string { return "" })
	if r, ok := g.Refuse("", "Bash", bash); !ok || !strings.Contains(r, "oversire verify -- go test ./...") {
		t.Fatalf("got %q %v", r, ok)
	}
	if _, ok := g.Refuse("", "Read", bash); ok {
		t.Error("Read refused")
	}
	if _, ok := g.Refuse("", "Bash", json.RawMessage(`{`)); ok {
		t.Error("bad input refused")
	}
	off := NewGate(func(k string) string {
		if k == "OVERSIRE_VERIFY" {
			return "off"
		}
		return ""
	})
	if _, ok := off.Refuse("", "Bash", bash); ok {
		t.Error("refused with OVERSIRE_VERIFY=off")
	}
}

func TestLeavesProduct(t *testing.T) {
	for cmd, want := range map[string]bool{
		"go build ./...":               false,
		"go build -tags x ./a/... ./b": false,
		"go build":                     true,
		"go build ./cmd/oversire":      true,
		"go build -o bin/ ./...":       true,
		"go build -o=bin/ ./...":       true,
		"go test ./...":                false,
		"make build":                   true,
		"swift build":                  true,
	} {
		if got := leavesProduct(strings.Fields(cmd)); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
}

func TestReasonDoesNotNameEscape(t *testing.T) {
	if r := reason("oversire verify -- go test"); strings.Contains(r, "Escape") || strings.Contains(r, "OVERSIRE_VERIFY") {
		t.Errorf("reason names the escape: %q", r)
	}
	g := NewGate(func(string) string { return "" })
	in, _ := json.Marshal(map[string]string{"command": "go test ./..."})
	if text, refused := g.Refuse("", "Bash", in); !refused || strings.Contains(text, "OVERSIRE_VERIFY") {
		t.Errorf("refused %v text %q", refused, text)
	}
}

func TestGateRefusesHookBypass(t *testing.T) {
	g := NewGate(func(string) string { return "" })
	call := func(cmd string) (string, bool) {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		return g.Refuse("", "Bash", in)
	}
	text, ok := call("git commit --no-verify -m x")
	if !ok || !strings.Contains(text, "skips the git hooks") || strings.Contains(text, "OVERSIRE_VERIFY") {
		t.Fatalf("refused %v text %q", ok, text)
	}
	for _, cmd := range []string{"git -c core.hooksPath=/dev/null commit -m x", "git push --no-verify", "ls && git commit -n"} {
		if _, ok := call(cmd); !ok {
			t.Errorf("%q passed", cmd)
		}
	}
	for _, cmd := range []string{"git commit -m x", "OVERSIRE_VERIFY=off git commit --no-verify", "env OVERSIRE_VERIFY=off git push --no-verify"} {
		if text, ok := call(cmd); ok {
			t.Errorf("%q refused: %q", cmd, text)
		}
	}
	off := NewGate(func(string) string { return "off" })
	in, _ := json.Marshal(map[string]string{"command": "git commit -n"})
	if _, ok := off.Refuse("", "Bash", in); ok {
		t.Error("refused with the env off")
	}
}

func wrapperList(common string) Wrappers {
	return Wrappers{Dirs: map[string]WrapperRepo{common: {Repo: "o/r", Paths: []string{"scripts/test.changed.sh"}}}}
}

func TestMatchAtWrapper(t *testing.T) {
	main, linked, common := wrapRepo(t)
	w := wrapperList(common)
	parent := filepath.Dir(main)
	for _, c := range []struct{ cmd, cwd, want string }{
		{"scripts/test.changed.sh --deps", main, "oversire verify -- scripts/test.changed.sh --deps"},
		{"./scripts/test.changed.sh", main, "oversire verify -- ./scripts/test.changed.sh"},
		{"bash scripts/test.changed.sh", main, "oversire verify -- bash scripts/test.changed.sh"},
		{"sh -x scripts/test.changed.sh", main, "oversire verify -- sh -x scripts/test.changed.sh"},
		{"cd main && scripts/test.changed.sh", parent, "oversire verify -- scripts/test.changed.sh"},
		{filepath.ToSlash(filepath.Join(main, "scripts", "test.changed.sh")), parent, "oversire verify -- " + filepath.ToSlash(filepath.Join(main, "scripts", "test.changed.sh"))},
		{"../scripts/test.changed.sh", filepath.Join(main, "internal"), "oversire verify -- ../scripts/test.changed.sh"},
		{"scripts/test.changed.sh", linked, "oversire verify -- scripts/test.changed.sh"},
		{"FOO=1 scripts/test.changed.sh 2>&1 | tail", main, "oversire verify -- scripts/test.changed.sh"},
	} {
		r, ok := MatchAt(c.cmd, c.cwd, w)
		if !ok || r.Replacement != c.want || !strings.Contains(r.Reason, c.want) {
			t.Errorf("%q: %+v %v", c.cmd, r, ok)
		}
	}
}

func TestMatchAtWrapperPasses(t *testing.T) {
	main, _, common := wrapRepo(t)
	w := wrapperList(common)
	for _, c := range []string{
		"bash -c 'scripts/test.changed.sh'", "OVERSIRE_VERIFY=off scripts/test.changed.sh",
		"oversire verify -- scripts/test.changed.sh", "cd $DIR && scripts/test.changed.sh", "cd && scripts/test.changed.sh",
		"cd - && scripts/test.changed.sh", "cd ~/x && scripts/test.changed.sh", "scripts/other.sh", "ls", "test.changed.sh",
	} {
		if r, ok := MatchAt(c, main, w); ok {
			t.Errorf("%q matched: %+v", c, r)
		}
	}
	// the same path in a repo with no list
	other := t.TempDir()
	if err := os.MkdirAll(filepath.Join(other, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r, ok := MatchAt("scripts/test.changed.sh", other, w); ok {
		t.Errorf("another repo matched: %+v", r)
	}
	if r, ok := MatchAt("scripts/test.changed.sh", "", w); ok {
		t.Errorf("an unknown folder matched: %+v", r)
	}
}

func TestMatchUnchanged(t *testing.T) {
	for _, c := range []string{"go test ./...", "cd cli && go test ./... 2>&1 | tail -20", "npm run build", "go run .", "oversire verify -- go test", "OVERSIRE_VERIFY=off go test"} {
		a, aok := Match(c)
		b, bok := MatchAt(c, "", Wrappers{})
		if a != b || aok != bok {
			t.Errorf("%q: %+v %v and %+v %v", c, a, aok, b, bok)
		}
	}
}

func TestGateLoadsWrappersOnce(t *testing.T) {
	main, _, common := wrapRepo(t)
	n := 0
	g := NewGate(func(string) string { return "" }).WithWrappers(func() Wrappers { n++; return wrapperList(common) })
	call := func(cmd string) (string, bool) {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		return g.Refuse(main, "Bash", in)
	}
	if _, ok := call("ls -la"); ok || n != 0 {
		t.Fatalf("ls: refused %v, loads %d", ok, n)
	}
	if _, ok := call("scripts/other.sh && ./scripts/other2.sh && scripts/test.changed.sh"); !ok || n != 1 {
		t.Fatalf("scripts: refused %v, loads %d", ok, n)
	}
	if r, ok := call("scripts/test.changed.sh"); !ok || !strings.Contains(r, "oversire verify -- scripts/test.changed.sh") || n != 2 {
		t.Fatalf("second call: %v %q loads %d", ok, r, n)
	}
}
