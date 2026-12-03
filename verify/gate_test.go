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
	if r, ok := g.Refuse("Bash", bash); !ok || !strings.Contains(r, "oversire verify -- go test ./...") || !strings.Contains(r, Escape) {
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
