package transcript

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestLoadMCPKinds(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	for _, d := range []string{".git", "sub"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeAt(t, filepath.Join(repo, ".mcp.json"), `{"mcpServers":{"proj":{"type":"http","url":"https://p"},"local":{"command":"x"}}}`, time.Now())
	cj := writeAt(t, filepath.Join(dir, "claude.json"), `{"mcpServers":{"top":{"type":"sse","url":"https://t"},"fs":{"type":"stdio","command":"fs"},"both":{"url":"https://b"}},
		"projects":{`+strconv.Quote(repo)+`:{"mcpServers":{"both":{"command":"b"}}}}}`, time.Now())
	k := LoadMCPKinds(cj)
	cases := []struct {
		server, cwd string
		remote      bool
	}{
		{"top", "/elsewhere", true},
		{"fs", "/elsewhere", false},
		{"both", "/elsewhere", true},
		{"both", filepath.Join(repo, "sub"), false},
		{"proj", filepath.Join(repo, "sub"), true},
		{"local", filepath.Join(repo, "sub"), false},
		{"proj", "/elsewhere", false},
		{"nope", repo, false},
	}
	for _, c := range cases {
		if got := k.Remote(c.server, c.cwd); got != c.remote {
			t.Errorf("%s in %s: %v", c.server, c.cwd, got)
		}
	}
	none := LoadMCPKinds(filepath.Join(dir, "missing.json"))
	if none.Remote("top", "/elsewhere") {
		t.Fatal("a missing file gives a remote server")
	}
	writeAt(t, cj, `{bad`, time.Now())
	bad := LoadMCPKinds(cj)
	if bad.Remote("top", "/elsewhere") {
		t.Fatal("a bad file gives a remote server")
	}
}
