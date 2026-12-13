package verify

import (
	"encoding/json"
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
	if r, ok := g.Refuse("Bash", bash); !ok || !strings.Contains(r, "oversire verify -- go test ./...") {
		t.Fatalf("got %q %v", r, ok)
	}
	if _, ok := g.Refuse("Read", bash); ok {
		t.Error("Read refused")
	}
	if _, ok := g.Refuse("Bash", json.RawMessage(`{`)); ok {
		t.Error("bad input refused")
	}
	off := NewGate(func(k string) string {
		if k == "OVERSIRE_VERIFY" {
			return "off"
		}
		return ""
	})
	if _, ok := off.Refuse("Bash", bash); ok {
		t.Error("refused with OVERSIRE_VERIFY=off")
	}
}

func TestDescribe(t *testing.T) {
	for _, c := range []struct {
		argv  []string
		tool  string
		build bool
	}{
		{[]string{"go", "test", "./..."}, "go test", false},
		{[]string{"/usr/local/go/bin/go", "build", "."}, "go build", true},
		{[]string{"xcodebuild", "-scheme", "A", "build-for-testing"}, "xcodebuild build-for-testing", true},
		{[]string{"npm", "run", "test:unit"}, "npm test:unit", false},
		{[]string{"cargo", "nextest", "run"}, "cargo nextest", false},
		{[]string{"vitest", "run"}, "vitest", false},
		{[]string{"./scripts/run-tests.sh"}, "run-tests.sh", false},
		{[]string{"make", "build"}, "make build", true},
		{nil, "", false},
	} {
		if tool, build := Describe(c.argv); tool != c.tool || build != c.build {
			t.Errorf("%v: got %q %v, want %q %v", c.argv, tool, build, c.tool, c.build)
		}
	}
}

func TestClassify(t *testing.T) {
	for in, want := range map[string]Use{
		"oversire verify -- go test ./...":                     UseVerify,
		"cd x && oversire verify --full -- swift test":         UseVerify,
		"oversire verify stats":                                UseNone,
		"go test ./...":                                        UseLocal,
		"OVERSIRE_VERIFY=off go test ./...":                    UseEscape,
		"env OVERSIRE_VERIFY=off swift test 2>&1 | tail -5":    UseEscape,
		"OVERSIRE_VERIFY=off git status":                       UseNone,
		"git status":                                           UseNone,
		"go test 'unclosed":                                    UseNone,
		"git status && go build ./... && oversire verify -- x": UseLocal,
	} {
		if got := Classify(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestReasonDoesNotNameEscape(t *testing.T) {
	if r := reason("oversire verify -- go test"); strings.Contains(r, "Escape") || strings.Contains(r, "OVERSIRE_VERIFY") {
		t.Errorf("reason names the escape: %q", r)
	}
	g := NewGate(func(string) string { return "" })
	in, _ := json.Marshal(map[string]string{"command": "go test ./..."})
	if text, refused := g.Refuse("Bash", in); !refused || strings.Contains(text, "OVERSIRE_VERIFY") {
		t.Errorf("refused %v text %q", refused, text)
	}
}

func TestClassifyHookBypass(t *testing.T) {
	for _, in := range []string{
		"git -c core.hooksPath=/dev/null commit -m x",
		"git -c core.hookspath=.git/nohooks push",
		"git -C repo -c core.hooksPath=/dev/null status",
		"git commit --no-verify -m x",
		"git commit -m x --no-verify",
		"git push --no-verify origin main",
		"git push origin main --no-verify",
		"git merge --no-verify topic",
		"git commit -n -m x",
		"git commit -nm x",
		"git commit -an",
		"cd x && git commit -n",
		"OVERSIRE_VERIFY=off git commit --no-verify",
	} {
		if got := Classify(in); got != UseHookBypass {
			t.Errorf("%q: %q", in, got)
		}
	}
	for _, in := range []string{
		"git commit -m x", "git -c user.name=x commit", "git config core.hooksPath", "git commit -am n",
		"git commit -mn", "git push -n", "git status --no-verify", "git rebase --no-verify", "git log -n 3",
		"git commit -m '--no-verify'",
	} {
		if got := Classify(in); got != UseNone {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestGateRefusesHookBypass(t *testing.T) {
	g := NewGate(func(string) string { return "" })
	call := func(cmd string) (string, bool) {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		return g.Refuse("Bash", in)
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
	if _, ok := off.Refuse("Bash", in); ok {
		t.Error("refused with the env off")
	}
}

func TestIsTestOrBuild(t *testing.T) {
	cases := []struct {
		argv []string
		want bool
	}{
		{[]string{"go", "test", "./..."}, true},
		{[]string{"oversire", "verify", "--", "go", "test", "./..."}, true},
		{[]string{"oversire", "verify", "--", "ls"}, false},
		{[]string{"oversire", "verify", "status"}, false},
		{[]string{"./build.sh"}, true},
		{[]string{"build.sh"}, true},
		{[]string{"ls"}, false},
		{nil, false},
	}
	for _, c := range cases {
		if got := IsTestOrBuild(c.argv); got != c.want {
			t.Errorf("%v: got %v, want %v", c.argv, got, c.want)
		}
	}
}
