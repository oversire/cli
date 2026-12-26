package shellcmd

import (
	"path"
	"slices"
	"strings"
)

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
	cmds, ok := Split(command)
	if !ok {
		return UseNone
	}
	for _, c := range cmds {
		args, escaped := Simple(c)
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
		case !Heavy(name, args[1:]):
		case escaped:
			return UseEscape
		default:
			return UseLocal
		}
	}
	return UseNone
}

// Describe gives the tool name of a command, for example "go test", and tells if it builds.
// A command that the Gate does not know gets its program name.
func Describe(argv []string) (tool string, build bool) {
	if len(argv) == 0 {
		return "", false
	}
	prog := path.Base(argv[0])
	if action, ok := Action(prog, argv[1:]); ok {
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
	return Heavy(name, argv[1:])
}

// Heavy tells if the program with these arguments is a test or build command.
func Heavy(prog string, args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "--watch") || a == "--help" || a == "-h" {
			return false
		}
	}
	_, ok := Action(prog, args)
	return ok
}

// Action gives the action of a test or build command ("test", "build", "vet", ...). ok is false for any other command.
// The vitest, jest and pytest programs have an empty action.
func Action(prog string, args []string) (action string, ok bool) {
	switch prog {
	case "go":
		return firstOf(args[:min(len(args), 1)], "test", "build", "vet")
	case "swift":
		return firstOf(args[:min(len(args), 1)], "test", "build")
	case "xcodebuild":
		return firstOf(args, "test", "build", "build-for-testing", "test-without-building")
	case "cargo":
		return cargoAction(positional(args))
	case "npm", "pnpm", "yarn", "bun":
		return scriptAction(positional(args))
	case "npx":
		return runnerAction(positional(args))
	case "vitest", "jest", "pytest":
		return "", true
	case "make":
		return firstOf(positional(args), "test", "check", "build")
	}
	return "", false
}

// positional gives the arguments that are not flags.
func positional(args []string) []string {
	var out []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
			out = append(out, a)
		}
	}
	return out
}

// firstOf gives the first word that is in set.
func firstOf(words []string, set ...string) (string, bool) {
	for _, a := range words {
		if slices.Contains(set, a) {
			return a, true
		}
	}
	return "", false
}

// cargoAction reads the words of cargo after the flags.
func cargoAction(p []string) (string, bool) {
	if len(p) > 1 && p[0] == "nextest" && p[1] == "run" {
		return "nextest", true
	}
	return firstOf(p[:min(len(p), 1)], "test", "build")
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
