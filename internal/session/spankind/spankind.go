// Package spankind puts a tool call of an agent into a kind of time and a sub-kind.
// It holds the rules that the transcript reader and the hooks share.
package spankind

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/core/shellcmd"
	"github.com/oversire/cli/internal/session"
)

// Classifier gives the kind, the sub-kind and the span name of a tool call.
type Classifier interface {
	Tool(harness, cwd, name string, input json.RawMessage) (kind session.SpanKind, sub, spanName string)
}

// Tools has the tool rules. Remote tells if an MCP server is on another host; nil means that all servers are local.
type Tools struct {
	Remote func(server, cwd string) bool
}

// subagentTools start a subagent. agent-wire has no such list.
var subagentTools = []string{"Task", "Agent"} //nolint:gochecknoglobals // a list that no one writes

// IsSubagentTool tells if the tool starts a subagent. The pace gate reads the same list as the span kinds.
func IsSubagentTool(name string) bool { return slices.Contains(subagentTools, name) }

// Tool puts a tool call into a kind. The name is the tool name, or the command head for a shell call.
func (k Tools) Tool(harness, cwd, name string, input json.RawMessage) (session.SpanKind, string, string) {
	if r, ok := agentwire.Hooks(agentwire.Harness(harness)); ok {
		if r.Question(name) {
			return session.SpanYou, "question", name
		}
		if r.Plan != "" && name == r.Plan {
			return session.SpanYou, "plan", name
		}
	}
	switch {
	case slices.Contains(subagentTools, name):
		return session.SpanSubagent, "", name
	case name == "Bash" || name == "command":
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &in)
		if strings.TrimSpace(in.Command) == "" {
			return session.SpanMachine, "other", name
		}
		return CommandKind(in.Command)
	case name == "WebFetch" || name == "WebSearch" || name == "web_search":
		return session.SpanRemote, "web", name
	case name == "fileChange":
		return session.SpanTool, "edit", name
	}
	if server, ok := mcpServer(name); ok {
		return k.mcpKind(server, cwd, name)
	}
	switch kind := agentwire.ClassifyTool(name); kind {
	case agentwire.ToolExec:
		return session.SpanMachine, "other", name
	default:
		return session.SpanTool, string(kind), name
	}
}

// Event puts a stored-transcript tool event into a kind. subAgent marks a tool that starts or waits on a subagent.
func (k Tools) Event(harness, cwd string, t agentwire.ToolEvent, subAgent bool) (session.SpanKind, string, string) {
	if subAgent {
		return session.SpanSubagent, "", t.Name
	}
	if r, ok := agentwire.Hooks(agentwire.Harness(harness)); ok {
		if r.Question(t.Name) {
			return session.SpanYou, "question", t.Name
		}
		if r.Plan != "" && t.Name == r.Plan {
			return session.SpanYou, "plan", t.Name
		}
	}
	switch t.Kind {
	case agentwire.ToolExec:
		command := t.Input
		if strings.HasPrefix(strings.TrimSpace(command), "{") {
			var in struct {
				Command string `json:"command"`
			}
			_ = json.Unmarshal([]byte(command), &in)
			command = in.Command
		}
		if strings.TrimSpace(command) == "" {
			return session.SpanMachine, "other", t.Name
		}
		return CommandKind(command)
	case agentwire.ToolMCP:
		server := t.Server
		if server == "" {
			server, _ = mcpServer(t.Name)
		}
		return k.mcpKind(server, cwd, t.Name)
	case agentwire.ToolSearch:
		switch strings.ToLower(t.Name) {
		case "web_search", "websearch", "webfetch":
			return session.SpanRemote, "web", t.Name
		}
	case agentwire.ToolEdit:
		if t.Name == "fileChange" {
			return session.SpanTool, "edit", t.Name
		}
	}
	return session.SpanTool, string(t.Kind), t.Name
}

// mcpKind puts a call of an MCP server into a kind.
func (k Tools) mcpKind(server, cwd, name string) (session.SpanKind, string, string) {
	switch {
	case strings.HasPrefix(server, "claude_ai_"):
		return session.SpanRemote, "mcp", name
	case strings.HasPrefix(server, "plugin_"):
		return session.SpanTool, "mcp", name
	case k.Remote != nil && k.Remote(server, cwd):
		return session.SpanRemote, "mcp", name
	}
	return session.SpanTool, "mcp", name
}

// mcpServer gives the server of an MCP tool name: mcp__<server>__<tool> (Claude) or mcp:<server>/<tool> (Codex).
func mcpServer(name string) (string, bool) {
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		server, _, _ := strings.Cut(rest, "__")
		return server, server != ""
	}
	if rest, ok := strings.CutPrefix(name, "mcp:"); ok {
		server, _, _ := strings.Cut(rest, "/")
		return server, server != ""
	}
	return "", false
}

var (
	subWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	// valueFlags are the global flags that take the next word as a value.
	valueFlags = map[string][]string{ //nolint:gochecknoglobals // a table that no one writes
		"git":    {"-C", "-c", "--git-dir", "--work-tree", "--namespace"},
		"go":     {"-C"},
		"npm":    {"--prefix", "-C"},
		"pnpm":   {"-C", "--dir", "--filter", "-F"},
		"yarn":   {"--cwd"},
		"swift":  {"--package-path"},
		"cargo":  {"-C", "--manifest-path"},
		"docker": {"-H", "--host", "-c", "--context", "--config", "-l", "--log-level"},
		"gh":     {"-R", "--repo"},
	}
	// skipped are the words of the shell that start no program.
	skipped = map[string]bool{"cd": true, "export": true, "for": true, "case": true, "select": true, "done": true, "fi": true, //nolint:gochecknoglobals // a table that no one writes
		"esac": true, "}": true, "function": true}
	oneSub = map[string]bool{"git": true, "gh": true, "go": true, "npm": true, "pnpm": true, "yarn": true, "swift": true, //nolint:gochecknoglobals // a table that no one writes
		"cargo": true, "docker": true}
)

// subs gives the sub-command words of a program: the words that are not flags, up to the first word that is
// not a plain lower-case word. A flag value of valueFlags is not a word.
func subs(prog string, args []string, n int) []string {
	var out []string
	vf := valueFlags[prog]
	for i := 0; i < len(args) && len(out) < n; i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if slices.Contains(vf, a) {
				i++
			}
			continue
		}
		if !subWord.MatchString(a) {
			break
		}
		out = append(out, a)
	}
	return out
}

// CommandKind puts a shell command line into a kind. It takes the first simple command that is remote or a test
// or build, else the first command. The head is the program name and its sub-command words, never a flag,
// a path, a value or an assignment.
func CommandKind(cmd string) (kind session.SpanKind, sub, head string) {
	cmds, ok := shellcmd.Split(cmd)
	if !ok {
		return session.SpanMachine, "other", firstWord(cmd)
	}
	var first []string
	for _, c := range cmds {
		prog, _ := shellcmd.Program(shellcmd.WithoutRedirects(c), "")
		if len(prog) == 0 {
			continue
		}
		argv := make([]string, len(prog))
		for i, w := range prog {
			argv[i] = w.Text
		}
		if skipped[path.Base(argv[0])] {
			continue
		}
		if k, s, ok := strongKind(argv); ok {
			return k, s, commandHead(argv)
		}
		if first == nil {
			first = argv
		}
	}
	if first == nil {
		return session.SpanMachine, "other", firstWord(cmd)
	}
	if path.Base(first[0]) == "git" {
		return session.SpanMachine, "git", commandHead(first)
	}
	return session.SpanMachine, "other", commandHead(first)
}

// strongKind gives the kind of a command that is remote or a test or build.
func strongKind(argv []string) (session.SpanKind, string, bool) {
	prog := path.Base(argv[0])
	// The two empty words let remoteSub read s[0] and s[1].
	if sub, ok := remoteSub(prog, append(subs(prog, argv[1:], 2), "", "")); ok {
		return session.SpanRemote, sub, true
	}
	if shellcmd.IsTestOrBuild(argv) {
		inner := argv
		if prog == "oversire" {
			if i := slices.Index(argv, "--"); i > 0 {
				inner = argv[i+1:]
			}
		}
		if _, build := shellcmd.Describe(inner); build {
			return session.SpanMachine, "build", true
		}
		return session.SpanMachine, "test", true
	}
	return "", "", false
}

// remoteSub gives the sub-kind of a command that waits on another host.
func remoteSub(prog string, s []string) (string, bool) {
	switch prog {
	case "git":
		return "git", slices.Contains([]string{"push", "fetch", "pull", "clone"}, s[0])
	case "gh":
		return "gh", true
	case "curl", "wget":
		return "http", true
	case "ssh", "scp":
		return "ssh", true
	case "npm":
		return "deps", slices.Contains([]string{"install", "i", "ci"}, s[0])
	case "go":
		return "deps", s[0] == "mod" && s[1] == "download"
	case "docker":
		return "deps", s[0] == "pull"
	case "oversire":
		switch s[0] {
		case "ci":
			return "ci", s[1] == "wait"
		case "review":
			return "review", s[1] == "ready" || s[1] == "merge"
		case "item", "epic", "intake":
			return "tracker", true
		}
	}
	return "", false
}

// commandHead gives the program name and its sub-command words.
func commandHead(argv []string) string {
	prog := path.Base(argv[0])
	switch {
	case prog == "oversire":
		s := subs(prog, argv[1:], 2)
		if len(s) > 0 && s[0] == "verify" {
			if i := slices.Index(argv, "--"); i > 0 && i+1 < len(argv) {
				return "oversire verify -- " + commandHead(argv[i+1:])
			}
			return "oversire verify"
		}
		return strings.Join(append([]string{prog}, s...), " ")
	case oneSub[prog]:
		return strings.Join(append([]string{prog}, subs(prog, argv[1:], 1)...), " ")
	}
	return prog
}

// firstWord gives the program name of a line that does not parse.
func firstWord(cmd string) string {
	for _, w := range strings.Fields(cmd) {
		if strings.Contains(w, "=") {
			continue
		}
		return path.Base(strings.Trim(w, `'"`))
	}
	return ""
}
