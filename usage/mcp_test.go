package usage

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestLoadMCPKinds(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
	os.MkdirAll(filepath.Join(repo, "sub"), 0o755)
	os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"proj":{"type":"http","url":"https://p"},"local":{"command":"x"}}}`), 0o600)
	cj := filepath.Join(dir, "claude.json")
	os.WriteFile(cj, []byte(`{"mcpServers":{"top":{"type":"sse","url":"https://t"},"fs":{"type":"stdio","command":"fs"},"both":{"url":"https://b"}},
		"projects":{`+strconv.Quote(repo)+`:{"mcpServers":{"both":{"command":"b"}}}}}`), 0o600)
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
	os.WriteFile(cj, []byte(`{bad`), 0o600)
	bad := LoadMCPKinds(cj)
	if bad.Remote("top", "/elsewhere") {
		t.Fatal("a bad file gives a remote server")
	}
}
