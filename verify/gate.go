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

func reason(replacement string) string {
	return "OverSire refused this command. Use: " + replacement + "\n" +
		"Verify runs tests in one queue for all agents at low priority, shares a run with the same input, and answers at once when the same input passed. " +
		"The output and the exit code are the same.\n" +
		"Keep the rest of the line (cd, pipes).\n" +
		"To run the command directly, put " + Escape + " in front."
}

// heavy tells if the program with these arguments is a test or build command.
func heavy(prog string, args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "--watch") || a == "--help" || a == "-h" {
			return false
		}
	}
	positional := func() []string {
		var out []string
		for _, a := range args {
			if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
				out = append(out, a)
			}
		}
		return out
	}
	switch prog {
	case "go":
		return len(args) > 0 && slices.Contains([]string{"test", "build", "vet"}, args[0])
	case "swift":
		return len(args) > 0 && slices.Contains([]string{"test", "build"}, args[0])
	case "xcodebuild":
		return slices.ContainsFunc(args, func(a string) bool {
			return slices.Contains([]string{"test", "build", "build-for-testing", "test-without-building"}, a)
		})
	case "cargo":
		p := positional()
		return len(p) > 0 && (p[0] == "test" || p[0] == "build" || p[0] == "nextest" && len(p) > 1 && p[1] == "run")
	case "npm", "pnpm", "yarn", "bun":
		return scriptHeavy(positional())
	case "npx":
		return runnerHeavy(positional())
	case "vitest", "jest", "pytest":
		return true
	case "make":
		return slices.ContainsFunc(positional(), func(a string) bool { return a == "test" || a == "check" || a == "build" })
	}
	return false
}

// scriptHeavy reads the words of npm, pnpm, yarn or bun after the flags.
func scriptHeavy(p []string) bool {
	if len(p) == 0 {
		return false
	}
	switch p[0] {
	case "test":
		return true
	case "run":
		return len(p) > 1 && (p[1] == "test" || p[1] == "build" || strings.HasPrefix(p[1], "test:"))
	case "exec":
		return runnerHeavy(p[1:])
	}
	return false
}

// runnerHeavy reads the words of npx or `pnpm exec`: vitest, jest or `playwright test`.
func runnerHeavy(p []string) bool {
	if len(p) == 0 {
		return false
	}
	switch p[0] {
	case "vitest", "jest":
		return true
	case "playwright":
		return len(p) > 1 && p[1] == "test"
	}
	return false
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
	r, ok := Match(in.Command)
	return r.Reason, ok
}
