package spankind

import (
	"encoding/json"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/session"
)

func TestCommandKind(t *testing.T) {
	cases := []struct {
		cmd  string
		kind session.SpanKind
		sub  string
		head string
	}{
		{"git push origin x", session.SpanRemote, "git", "git push"},
		{"git -C cli fetch", session.SpanRemote, "git", "git fetch"},
		{"git -C cli commit -m 'x y'", session.SpanMachine, "git", "git commit"},
		{"cd a && go test ./...", session.SpanMachine, "test", "go test"},
		{"OVERSIRE_VERIFY=off swift build", session.SpanMachine, "build", "swift build"},
		{"oversire verify -- swift test", session.SpanMachine, "test", "oversire verify -- swift test"},
		{"oversire verify -- go build ./...", session.SpanMachine, "build", "oversire verify -- go build"},
		{"curl -H 'Authorization: x' https://a", session.SpanRemote, "http", "curl"},
		{"npm ci", session.SpanRemote, "deps", "npm ci"},
		{"go mod download", session.SpanRemote, "deps", "go mod"},
		{"docker pull alpine", session.SpanRemote, "deps", "docker pull"},
		{"gh pr view 1", session.SpanRemote, "gh", "gh pr"},
		{"ssh mini uptime", session.SpanRemote, "ssh", "ssh"},
		{"oversire ci wait --timeout 30m", session.SpanRemote, "ci", "oversire ci wait"},
		{"oversire review ready OVERSIRE-1", session.SpanRemote, "review", "oversire review ready"},
		{"oversire item create --title 'Fix it'", session.SpanRemote, "tracker", "oversire item create"},
		{"ls -la", session.SpanMachine, "other", "ls"},
		{"ls -la && git push", session.SpanRemote, "git", "git push"},
		{"/usr/local/bin/rg foo src", session.SpanMachine, "other", "rg"},
		{"echo 'open", session.SpanMachine, "other", "echo"},
		{"export A=1", session.SpanMachine, "other", "export"},
		{"for f in a b; do wc -l $f; done", session.SpanMachine, "other", "wc"},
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
		kind                 session.SpanKind
		sub, spanName        string
	}{
		{"claude", "Read", "", session.SpanTool, "read", "Read"},
		{"claude", "AskUserQuestion", "", session.SpanYou, "question", "AskUserQuestion"},
		{"claude", "ExitPlanMode", "", session.SpanYou, "plan", "ExitPlanMode"},
		{"codex", "request_user_input", "", session.SpanYou, "question", "request_user_input"},
		{"claude", "Task", "", session.SpanSubagent, "", "Task"},
		{"claude", "Agent", "", session.SpanSubagent, "", "Agent"},
		{"claude", "WebFetch", "", session.SpanRemote, "web", "WebFetch"},
		{"claude", "Bash", `{"command":"git pull"}`, session.SpanRemote, "git", "git pull"},
		{"claude", "mcp__claude_ai_Gmail__search", "", session.SpanRemote, "mcp", "mcp__claude_ai_Gmail__search"},
		{"claude", "mcp__plugin_x_y__q", "", session.SpanTool, "mcp", "mcp__plugin_x_y__q"},
		{"claude", "mcp__docs__q", "", session.SpanRemote, "mcp", "mcp__docs__q"},
		{"claude", "mcp__fs__read", "", session.SpanTool, "mcp", "mcp__fs__read"},
		{"claude", "mcp__nope__x", "", session.SpanTool, "mcp", "mcp__nope__x"},
		{"claude", "run_shell", "", session.SpanMachine, "other", "run_shell"},
		{"codex", "command", "", session.SpanMachine, "other", "command"},
		{"codex", "web_search", "", session.SpanRemote, "web", "web_search"},
		{"codex", "fileChange", "", session.SpanTool, "edit", "fileChange"},
		{"codex", "mcp:docs/q", "", session.SpanRemote, "mcp", "mcp:docs/q"},
		{"claude", "Edit", "", session.SpanTool, "edit", "Edit"},
		{"claude", "TodoWrite", "", session.SpanTool, "other", "TodoWrite"},
	}
	for _, c := range cases {
		kind, sub, name := k.Tool(c.harness, "/x", c.name, json.RawMessage(c.input))
		if kind != c.kind || sub != c.sub || name != c.spanName {
			t.Errorf("%s %s: %s/%s %q, want %s/%s %q", c.harness, c.name, kind, sub, name, c.kind, c.sub, c.spanName)
		}
	}
	if kind, _, _ := (Tools{}).Tool("claude", "/x", "mcp__docs__q", nil); kind != session.SpanTool {
		t.Fatal("no Remote check: a server is local")
	}
}

func TestToolEventKinds(t *testing.T) {
	k := Tools{Remote: func(server, cwd string) bool { return server == "docs" }}
	cases := []struct {
		name, harness, tool string
		ev                  agentwire.ToolEvent
		subAgent            bool
		kind                session.SpanKind
		sub, spanName       string
	}{
		{"codex command", "codex", "command", agentwire.ToolEvent{Name: "command", Kind: agentwire.ToolExec, Input: "go test ./..."}, false, session.SpanMachine, "test", "go test"},
		{"omp bash json", "omp", "bash", agentwire.ToolEvent{Name: "bash", Kind: agentwire.ToolExec, Input: `{"command":"go test ./..."}`}, false, session.SpanMachine, "test", "go test"},
		{"write_stdin", "codex", "write_stdin", agentwire.ToolEvent{Name: "write_stdin", Kind: agentwire.ToolExec, Input: `{"session_id":1}`}, false, session.SpanMachine, "other", "write_stdin"},
		{"remote mcp", "codex", "mcp:q", agentwire.ToolEvent{Name: "mcp:q", Kind: agentwire.ToolMCP, Server: "docs"}, false, session.SpanRemote, "mcp", "mcp:q"},
		{"spawn agent", "codex", "spawn_agent", agentwire.ToolEvent{Name: "spawn_agent", Kind: agentwire.ToolOther}, true, session.SpanSubagent, "", "spawn_agent"},
		{"question", "codex", "request_user_input", agentwire.ToolEvent{Name: "request_user_input", Kind: agentwire.ToolOther}, false, session.SpanYou, "question", "request_user_input"},
		{"fileChange", "codex", "fileChange", agentwire.ToolEvent{Name: "fileChange", Kind: agentwire.ToolEdit}, false, session.SpanTool, "edit", "fileChange"},
		{"read", "omp", "read", agentwire.ToolEvent{Name: "read", Kind: agentwire.ToolRead}, false, session.SpanTool, "read", "read"},
		{"web search", "omp", "web_search", agentwire.ToolEvent{Name: "web_search", Kind: agentwire.ToolSearch}, false, session.SpanRemote, "web", "web_search"},
	}
	for _, c := range cases {
		kind, sub, name := k.Event(c.harness, "/x", c.ev, c.subAgent)
		if kind != c.kind || sub != c.sub || name != c.spanName {
			t.Errorf("%s: %s/%s %q, want %s/%s %q", c.name, kind, sub, name, c.kind, c.sub, c.spanName)
		}
	}
}

func TestIsSubagentTool(t *testing.T) {
	for name, want := range map[string]bool{"Task": true, "Agent": true, "Bash": false, "Read": false, "": false} {
		if got := IsSubagentTool(name); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}
