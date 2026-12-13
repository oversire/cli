// Package verify runs the test and build commands of all agents on this machine through one broker (OVERSIRE-634).
// It has a queue with slots, a ledger of the runs, and the PreToolUse Gate that routes the commands.
package verify

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/oversire/cli/shellcmd"
)

// Escape is the env prefix that lets a command pass.
const Escape = "OVERSIRE_VERIFY=off"

// Redirect is one refused command.
type Redirect struct {
	Command     string // the matched simple command, for example "go test ./..."
	Replacement string // the oversire verify command
	Reason      string // the full text for the agent
}

// Match finds the first test or build command in a shell line.
// A line that does not parse never matches. A command whose program is oversire never matches.
func Match(command string) (Redirect, bool) {
	cmds, ok := shellcmd.Split(command)
	if !ok {
		return Redirect{}, false
	}
	for _, c := range cmds {
		prog, escaped := shellcmd.Program(shellcmd.WithoutRedirects(c), Escape)
		if escaped || len(prog) == 0 {
			continue
		}
		args := make([]string, len(prog))
		quoted := make([]string, len(prog))
		for i, w := range prog {
			args[i], quoted[i] = w.Text, shellcmd.Quote(w.Text)
		}
		name := path.Base(args[0])
		if name == "oversire" || !heavy(name, args[1:]) {
			continue
		}
		quoted[0] = name
		cmd := strings.Join(quoted, " ")
		r := Redirect{Command: cmd, Replacement: "oversire verify -- " + cmd}
		r.Reason = reason(r.Replacement)
		return r, true
	}
	return Redirect{}, false
}

// Use tells how a shell line runs a test or build command.
type Use string

const (
	UseNone   Use = ""
	UseVerify Use = "verify" // through oversire verify
	UseLocal  Use = "local"  // directly, without Verify
	UseEscape Use = "escape" // directly, with the Escape prefix

	UseHookBypass Use = "hook-bypass" // a git command that skips the git hooks
)

// Classify gives the use of the first known command in a shell line. A line that does not parse gives UseNone.
func Classify(command string) Use {
	cmds, ok := shellcmd.Split(command)
	if !ok {
		return UseNone
	}
	for _, c := range cmds {
		args, escaped := simple(c)
		if len(args) == 0 {
			continue
		}
		name := path.Base(args[0])
		switch {
		case name == "git":
			if gitSkipsHooks(args[1:]) {
				return UseHookBypass
			}
		case name == "oversire":
			if len(args) > 1 && args[1] == "verify" && slices.Contains(args[2:], "--") {
				return UseVerify
			}
		case !heavy(name, args[1:]):
		case escaped:
			return UseEscape
		default:
			return UseLocal
		}
	}
	return UseNone
}

const hookReason = "OverSire refused this command: it skips the git hooks of the repo. Fix the cause that the hook shows. If the hook is wrong, ask the user."

func reason(replacement string) string {
	return "OverSire refused this command. Use: " + replacement + "\n" +
		"Verify runs tests in one queue for all agents at low priority, shares a run with the same input, and answers at once when the same input passed. " +
		"The output and the exit code are the same.\n" +
		"Keep the rest of the line (cd, pipes)."
}

// Describe gives the tool name of a command, for example "go test", and tells if it builds.
// A command that the Gate does not know gets its program name.
func Describe(argv []string) (tool string, build bool) {
	if len(argv) == 0 {
		return "", false
	}
	prog := path.Base(argv[0])
	if action, ok := classify(prog, argv[1:]); ok {
		if action == "" {
			return prog, false
		}
		return prog + " " + action, action == "build" || action == "build-for-testing"
	}
	return prog, false
}

// IsTestOrBuild tells if argv is a test or build command: a known tool, `oversire verify -- <such a command>`, or build.sh.
func IsTestOrBuild(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	name := path.Base(argv[0])
	switch name {
	case "build.sh":
		return true
	case "oversire":
		if len(argv) > 2 && argv[1] == "verify" {
			if i := slices.Index(argv, "--"); i > 1 {
				return IsTestOrBuild(argv[i+1:])
			}
		}
		return false
	}
	return heavy(name, argv[1:])
}

// heavy tells if the program with these arguments is a test or build command.
func heavy(prog string, args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "--watch") || a == "--help" || a == "-h" {
			return false
		}
	}
	_, ok := classify(prog, args)
	return ok
}

// classify gives the action of a test or build command ("test", "build", "vet", ...). ok is false for any other command.
// The vitest, jest and pytest programs have an empty action.
func classify(prog string, args []string) (action string, ok bool) {
	positional := func() []string {
		var out []string
		for _, a := range args {
			if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
				out = append(out, a)
			}
		}
		return out
	}
	in := func(a string, set ...string) (string, bool) { return a, slices.Contains(set, a) }
	switch prog {
	case "go":
		if len(args) > 0 {
			return in(args[0], "test", "build", "vet")
		}
	case "swift":
		if len(args) > 0 {
			return in(args[0], "test", "build")
		}
	case "xcodebuild":
		for _, a := range args {
			if _, ok := in(a, "test", "build", "build-for-testing", "test-without-building"); ok {
				return a, true
			}
		}
	case "cargo":
		p := positional()
		if len(p) > 0 && (p[0] == "test" || p[0] == "build") {
			return p[0], true
		}
		if len(p) > 1 && p[0] == "nextest" && p[1] == "run" {
			return "nextest", true
		}
	case "npm", "pnpm", "yarn", "bun":
		return scriptAction(positional())
	case "npx":
		return runnerAction(positional())
	case "vitest", "jest", "pytest":
		return "", true
	case "make":
		for _, a := range positional() {
			if _, ok := in(a, "test", "check", "build"); ok {
				return a, true
			}
		}
	}
	return "", false
}

// scriptAction reads the words of npm, pnpm, yarn or bun after the flags.
func scriptAction(p []string) (string, bool) {
	if len(p) == 0 {
		return "", false
	}
	switch p[0] {
	case "test":
		return "test", true
	case "run":
		if len(p) > 1 && (p[1] == "test" || p[1] == "build" || strings.HasPrefix(p[1], "test:")) {
			return p[1], true
		}
	case "exec":
		return runnerAction(p[1:])
	}
	return "", false
}

// runnerAction reads the words of npx or `pnpm exec`: vitest, jest or `playwright test`.
func runnerAction(p []string) (string, bool) {
	if len(p) == 0 {
		return "", false
	}
	switch p[0] {
	case "vitest", "jest":
		return "test", true
	case "playwright":
		if len(p) > 1 && p[1] == "test" {
			return "test", true
		}
	}
	return "", false
}

// Gate refuses the shell calls that run tests or builds. It implements hooks.Gate.
type Gate struct{ getenv func(string) string }

func NewGate(getenv func(string) string) *Gate { return &Gate{getenv: getenv} }

// Refuse gives the reason for a Bash call that runs a test or build command. Another tool, or a bad input, is not refused.
func (g *Gate) Refuse(tool string, input json.RawMessage) (reason string, refused bool) {
	if tool != "Bash" || g.getenv != nil && g.getenv("OVERSIRE_VERIFY") == "off" {
		return "", false
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return "", false
	}
	if r, ok := Match(in.Command); ok {
		return r.Reason, true
	}
	if skips, escaped := SkipsHooks(in.Command); skips && !escaped {
		return hookReason, true
	}
	return "", false
}
