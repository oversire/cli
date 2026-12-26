// Package hooks knows the agent CLI harnesses: their hook configs, plugins and payloads. It installs the hooks that
// call `oversire hook <harness>`. It holds no OverSire UI text, so that it can move to agent-wire later.
package hooks

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/oversire/cli/internal/session"
)

// Event is one hook call of a harness.
type Event struct {
	Harness string
	Name    string // hook_event_name
	Payload json.RawMessage
	Env     session.HookEnv
	At      time.Time
	Session string // the session book id that Map gave
	// Redirected is true when the hook refused this PreToolUse call.
	Redirected bool
	// Redirect names the gate that refused. "ci" when only Redirected is set.
	Redirect string
	// Approval is the check of a PermissionRequest in the hook command. nil: no check.
	Approval *session.HookApproval
	// Own is true for a UserPromptSubmit that the daemon typed itself (Keep going).
	Own bool
}

// Harness knows the hook config and the payloads of one agent CLI. The names are the agent-wire harness names.
type Harness interface {
	Name() string
	ConfigPath(home string) string
	Install(cfg []byte, exe string) ([]byte, error) // idempotent
	Remove(cfg []byte) ([]byte, error)
	Status(cfg []byte, codexTrust []byte) session.HarnessHooks
	Exes(cfg []byte) []string // the binaries that our hooks call
	Map(ev Event) (session.Patch, bool)
}

// Trusting is a harness that runs a new hook only after the user trusts it. TrustPath is the file of that trust.
type Trusting interface {
	TrustPath(home string) string
}

// Asking is a harness whose hook call needs the answer of the daemon on stdout.
type Asking interface{ Asks(event string) bool }

// Optional is a harness whose agent may not be on the machine. The Installer adds it only when AgentDir is a folder.
type Optional interface {
	AgentDir(home string) string
}

// Feeding is a harness whose hook can give a text to the agent. confirms: the harness reports FeedbackSettled.
type Feeding interface {
	Feeds(event string) (feeds, confirms bool)
	Feed(event string, it FeedItem, harnessSession string) session.HookAnswer
}

// FeedItem is a text that a hook gives to the agent.
type FeedItem struct{ Batch, Text string }

// Companion is a harness with more files than its config file.
type Companion interface {
	Companions(home string) []CompanionFile
}

// CompanionFile is one more file that a harness needs. A nil output of Install or Remove deletes the file.
// State gives an error for a file that it cannot read as config.
type CompanionFile struct {
	Path    string
	Install func(cur []byte, exe string) ([]byte, error)
	Remove  func(cur []byte) ([]byte, error)
	State   func(cur []byte, exe string) (ready bool, err error)
}

// Harnesses gives all supported harnesses.
func Harnesses() []Harness { return []Harness{Claude{}, Codex{}, OpenCode{}, OMP{}} }

// Aliases gives the harnesses that have only a hook and an ingest, with no install.
func Aliases() []Harness { return []Harness{OpenCode{Agent: "opencode2"}} }

// Lookup finds a harness by name in Harnesses, then in Aliases.
func Lookup(name string) (Harness, bool) {
	for _, hs := range [][]Harness{Harnesses(), Aliases()} {
		for _, h := range hs {
			if h.Name() == name {
				return h, true
			}
		}
	}
	return nil, false
}

// Claude hooks ~/.claude/settings.json.
type Claude struct{}

var claudeTable = table{timeout: 5, events: []hookEvent{ //nolint:gochecknoglobals // a fixed table that no code changes
	{Name: "SessionStart"},
	{Name: "UserPromptSubmit"},
	{Name: "PreToolUse"},  // all tools: the pace gate refuses each tool near the reserve (OVERSIRE-1147)
	{Name: "PostToolUse"}, // all tools: the counts of the turn (OVERSIRE-380)
	{Name: "PermissionRequest"},
	{Name: "Notification"},
	{Name: "PreCompact"},
	{Name: "SubagentStop"},
	{Name: "Stop"},
	{Name: "StopFailure"},
	{Name: "SessionEnd"},
}}

var claudeMap = eventMap{harness: "claude", questions: []string{"AskUserQuestion"}, plan: "ExitPlanMode"} //nolint:gochecknoglobals // a fixed table that no code changes

func (Claude) Name() string { return "claude" }

func (Claude) ConfigPath(home string) string { return filepath.Join(home, ".claude", "settings.json") }

func (c Claude) Install(cfg []byte, exe string) ([]byte, error) {
	return claudeTable.install(cfg, Command(exe, c.Name()))
}

func (Claude) Remove(cfg []byte) ([]byte, error) { return claudeTable.remove(cfg) }

func (c Claude) Status(cfg, _ []byte) session.HarnessHooks {
	return session.HarnessHooks{Name: c.Name(), Hooks: tableState(claudeTable, cfg, nil)}
}

func (Claude) Exes(cfg []byte) []string { return claudeTable.exes(cfg) }

func (Claude) Map(ev Event) (session.Patch, bool) { return claudeMap.patch(ev) }

func (Claude) Reply() []byte { return []byte("{}\n") }

func (Claude) Allow() []byte {
	return []byte(`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}` + "\n")
}

func (Claude) Deny(reason string) []byte { return denyReply(reason) }

// Asks tells that the call needs the answer of the daemon: a Stop can go on with a text, a prompt gets one as context.
func (Claude) Asks(event string) bool { return event == "Stop" || event == "UserPromptSubmit" }

func (Claude) Feeds(event string) (bool, bool) { return Claude{}.Asks(event), false }

// Feed gives the Stop block or the prompt context, in the formats of the Claude Code hook docs.
func (Claude) Feed(event string, it FeedItem, _ string) session.HookAnswer {
	if event == "Stop" {
		return session.HookAnswer{Decision: "block", Reason: it.Text}
	}
	return session.HookAnswer{HookSpecificOutput: &session.HookOutput{HookEventName: event, AdditionalContext: it.Text}}
}

// Codex hooks ~/.codex/hooks.json. Codex runs a new hook only after the user trusts it in Codex.
// We never write that trust. Status reports untrusted until then.
type Codex struct{}

var codexTable = table{timeout: 5, events: []hookEvent{ //nolint:gochecknoglobals // a fixed table that no code changes
	{Name: "SessionStart"},
	{Name: "UserPromptSubmit"},
	{Name: "PreToolUse", Matcher: "request_user_input|Bash"},
	{Name: "PermissionRequest"},
	{Name: "Stop"},
}}

var codexMap = eventMap{harness: "codex", questions: []string{"request_user_input"}} //nolint:gochecknoglobals // a fixed table that no code changes

func (Codex) Name() string { return "codex" }

func (Codex) ConfigPath(home string) string { return filepath.Join(home, ".codex", "hooks.json") }

func (Codex) TrustPath(home string) string { return filepath.Join(home, ".codex", "config.toml") }

func (c Codex) Install(cfg []byte, exe string) ([]byte, error) {
	return codexTable.install(cfg, Command(exe, c.Name()))
}

func (Codex) Remove(cfg []byte) ([]byte, error) { return codexTable.remove(cfg) }

// Status reads [hooks.state."<path>:<event>:<group>:<handler>"] trusted_hash in config.toml.
func (c Codex) Status(cfg, trust []byte) session.HarnessHooks {
	return session.HarnessHooks{Name: c.Name(), Hooks: tableState(codexTable, cfg, func(p map[string]place) bool {
		trusted := codexTrusted(trust)
		for name, pl := range p {
			if !trusted[fmt.Sprintf("hooks.json:%s:%d:%d", snake(name), pl.group, pl.handler)] {
				return false
			}
		}
		return true
	})}
}

func (Codex) Exes(cfg []byte) []string { return codexTable.exes(cfg) }

func (Codex) Map(ev Event) (session.Patch, bool) { return codexMap.patch(ev) }

// Deny uses the Claude format. The Codex deny format is not checked against a live Codex run.
func (Codex) Deny(reason string) []byte { return denyReply(reason) }

func denyReply(reason string) []byte {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}})
	return append(b, '\n')
}

func tableState(t table, cfg []byte, trusted func(map[string]place) bool) session.HookState {
	p, err := t.places(cfg)
	if err != nil {
		return session.HooksOutdated
	}
	installed, outdated := t.state(p)
	switch {
	case !installed:
		return session.HooksMissing
	case outdated:
		return session.HooksOutdated
	case trusted != nil && !trusted(p):
		return session.HooksUntrusted
	}
	return session.HooksInstalled
}

// codexTrusted gives the keys of config.toml hooks.state tables with a trusted_hash and not enabled = false.
// The key keeps only the part from "hooks.json:" on, since the path in front depends on CODEX_HOME.
func codexTrusted(toml []byte) map[string]bool {
	out := map[string]bool{}
	key, hash, enabled := "", false, true
	done := func() {
		if key != "" && hash && enabled {
			out[key] = true
		}
		key, hash, enabled = "", false, true
	}
	sc := bufio.NewScanner(bytes.NewReader(toml))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			done()
			if rest, ok := strings.CutPrefix(line, `[hooks.state."`); ok {
				if k, _, ok := strings.Cut(rest, `"]`); ok {
					if i := strings.LastIndex(k, "hooks.json:"); i >= 0 {
						key = k[i:]
					}
				}
			}
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			continue
		}
		switch strings.TrimSpace(name) {
		case "trusted_hash":
			v, err := strconv.Unquote(strings.TrimSpace(value))
			hash = err == nil && v != ""
		case "enabled":
			enabled = strings.TrimSpace(value) != "false"
		}
	}
	done()
	return out
}

// snake gives the Codex key of an event: PreToolUse is pre_tool_use.
func snake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}
