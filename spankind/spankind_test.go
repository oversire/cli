package spankind

import (
	"encoding/json"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestCommandKind(t *testing.T) {
	cases := []struct {
		cmd  string
		kind wire.SpanKind
		sub  string
		head string
	}{
		{"git push origin x", wire.SpanRemote, "git", "git push"},
		{"git -C cli fetch", wire.SpanRemote, "git", "git fetch"},
		{"git -C cli commit -m 'x y'", wire.SpanMachine, "git", "git commit"},
		{"cd a && go test ./...", wire.SpanMachine, "test", "go test"},
		{"OVERSIRE_VERIFY=off swift build", wire.SpanMachine, "build", "swift build"},
		{"oversire verify -- swift test", wire.SpanMachine, "test", "oversire verify -- swift test"},
		{"oversire verify -- go build ./...", wire.SpanMachine, "build", "oversire verify -- go build"},
		{"curl -H 'Authorization: x' https://a", wire.SpanRemote, "http", "curl"},
		{"npm ci", wire.SpanRemote, "deps", "npm ci"},
		{"go mod download", wire.SpanRemote, "deps", "go mod"},
		{"docker pull alpine", wire.SpanRemote, "deps", "docker pull"},
		{"gh pr view 1", wire.SpanRemote, "gh", "gh pr"},
		{"ssh mini uptime", wire.SpanRemote, "ssh", "ssh"},
		{"oversire ci wait --timeout 30m", wire.SpanRemote, "ci", "oversire ci wait"},
		{"oversire review ready OVERSIRE-1", wire.SpanRemote, "review", "oversire review ready"},
		{"oversire item create --title 'Fix it'", wire.SpanRemote, "tracker", "oversire item create"},
		{"ls -la", wire.SpanMachine, "other", "ls"},
		{"ls -la && git push", wire.SpanRemote, "git", "git push"},
		{"/usr/local/bin/rg foo src", wire.SpanMachine, "other", "rg"},
		{"echo 'open", wire.SpanMachine, "other", "echo"},
		{"export A=1", wire.SpanMachine, "other", "export"},
		{"for f in a b; do wc -l $f; done", wire.SpanMachine, "other", "wc"},
	}
	for _, c := range cases {
		k, s, h := CommandKind(c.cmd)
		if k != c.kind || s != c.sub || h != c.head {
			t.Errorf("%q: %s/%s %q, want %s/%s %q", c.cmd, k, s, h, c.kind, c.sub, c.head)
		}
	}
}

func TestToolKinds(t *testing.T) {
	k := Tools{Remote: func(server, cwd string) bool { return server == "docs" }}
	cases := []struct {
		harness, name, input string
		kind                 wire.SpanKind
		sub, spanName        string
	}{
		{"claude", "Read", "", wire.SpanTool, "read", "Read"},
		{"claude", "AskUserQuestion", "", wire.SpanYou, "question", "AskUserQuestion"},
		{"claude", "ExitPlanMode", "", wire.SpanYou, "plan", "ExitPlanMode"},
		{"codex", "request_user_input", "", wire.SpanYou, "question", "request_user_input"},
		{"claude", "Task", "", wire.SpanSubagent, "", "Task"},
		{"claude", "Agent", "", wire.SpanSubagent, "", "Agent"},
		{"claude", "WebFetch", "", wire.SpanRemote, "web", "WebFetch"},
		{"claude", "Bash", `{"command":"git pull"}`, wire.SpanRemote, "git", "git pull"},
		{"claude", "mcp__claude_ai_Gmail__search", "", wire.SpanRemote, "mcp", "mcp__claude_ai_Gmail__search"},
		{"claude", "mcp__plugin_x_y__q", "", wire.SpanTool, "mcp", "mcp__plugin_x_y__q"},
		{"claude", "mcp__docs__q", "", wire.SpanRemote, "mcp", "mcp__docs__q"},
		{"claude", "mcp__fs__read", "", wire.SpanTool, "mcp", "mcp__fs__read"},
		{"claude", "mcp__nope__x", "", wire.SpanTool, "mcp", "mcp__nope__x"},
		{"claude", "run_shell", "", wire.SpanMachine, "other", "run_shell"},
		{"codex", "command", "", wire.SpanMachine, "other", "command"},
		{"codex", "web_search", "", wire.SpanRemote, "web", "web_search"},
		{"codex", "fileChange", "", wire.SpanTool, "edit", "fileChange"},
		{"codex", "mcp:docs/q", "", wire.SpanRemote, "mcp", "mcp:docs/q"},
		{"claude", "Edit", "", wire.SpanTool, "edit", "Edit"},
		{"claude", "TodoWrite", "", wire.SpanTool, "other", "TodoWrite"},
	}
	for _, c := range cases {
		kind, sub, name := k.Tool(c.harness, "/x", c.name, json.RawMessage(c.input))
		if kind != c.kind || sub != c.sub || name != c.spanName {
			t.Errorf("%s %s: %s/%s %q, want %s/%s %q", c.harness, c.name, kind, sub, name, c.kind, c.sub, c.spanName)
		}
	}
	if kind, _, _ := (Tools{}).Tool("claude", "/x", "mcp__docs__q", nil); kind != wire.SpanTool {
		t.Fatal("no Remote check: a server is local")
	}
}
