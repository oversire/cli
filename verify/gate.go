// Package verify runs the test and build commands of all agents on this machine through one broker (OVERSIRE-634).
// It has a queue with slots, a ledger of the runs, and the PreToolUse Gate that routes the commands.
package verify

import (
	"encoding/json"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/shellcmd"
)

// Escape is the env prefix that lets a command pass.
const Escape = shellcmd.VerifyEscape

// Redirect is one refused command.
type Redirect struct {
	Command     string // the matched simple command, for example "go test ./..."
	Replacement string // the oversire verify command
	Reason      string // the full text for the agent
}

// Match finds the first test or build command in a shell line.
// A line that does not parse never matches. A command whose program is oversire never matches.
func Match(command string) (Redirect, bool) { return MatchAt(command, "", Wrappers{}) }

// MatchAt is Match, and it also finds the test scripts of w. cwd is the folder where the line starts.
func MatchAt(command, cwd string, w Wrappers) (Redirect, bool) {
	return matchAt(command, cwd, func() Wrappers { return w })
}

// matchAt calls load at most one time, and only when a command can be a script.
func matchAt(command, cwd string, load func() Wrappers) (Redirect, bool) {
	cmds, ok := shellcmd.Split(command)
	if !ok {
		return Redirect{}, false
	}
	var w *Wrappers
	wrappers := func() Wrappers {
		if w == nil {
			l := load()
			w = &l
		}
		return *w
	}
	dir, known := cwd, cwd != ""
	for _, c := range cmds {
		prog, escaped := shellcmd.Program(shellcmd.WithoutRedirects(c), Escape)
		if escaped || len(prog) == 0 {
			continue
		}
		args := make([]string, len(prog))
		quoted := make([]string, len(prog))
		for i, pw := range prog {
			args[i], quoted[i] = pw.Text, shellcmd.Quote(pw.Text)
		}
		name := path.Base(args[0])
		if name == "cd" {
			dir, known = cdTo(dir, known, prog[1:])
			continue
		}
		if name == "oversire" {
			continue
		}
		if !shellcmd.Heavy(name, args[1:]) {
			if known && wrapped(args, dir, wrappers) {
				rep := "oversire verify -- " + strings.Join(quoted, " ")
				return Redirect{Command: strings.Join(quoted, " "), Replacement: rep, Reason: reason(rep)}, true
			}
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

// cdTo gives the folder after a cd command. A word that the shell expands makes the folder unknown.
func cdTo(dir string, known bool, args []shellcmd.Word) (string, bool) {
	if len(args) != 1 || strings.ContainsAny(args[0].Text, "$~`") || strings.HasPrefix(args[0].Text, "-") {
		return "", false
	}
	x := args[0].Text
	switch {
	case filepath.IsAbs(x):
		return filepath.Clean(x), true
	case known:
		return filepath.Join(dir, x), true
	}
	return "", false
}

// scriptOf gives the script file that args run: the command itself when it is a path, or the script of bash, sh or zsh.
// "" is none.
func scriptOf(args []string) string {
	switch path.Base(args[0]) {
	case "bash", "sh", "zsh":
	default:
		if !strings.Contains(args[0], "/") {
			return ""
		}
		return args[0]
	}
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
		case a == "-o" || a == "+o":
			i++
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c"):
			return ""
		case strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+"):
		case a != "":
			return a
		}
	}
	return ""
}

// wrapped tells if the command runs a test script of the repo, directly or through bash, sh or zsh.
func wrapped(args []string, dir string, wrappers func() Wrappers) bool {
	script := scriptOf(args)
	if script == "" || strings.ContainsAny(script, "$~`") {
		return false
	}
	abs := script
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(dir, abs)
	}
	abs = filepath.Clean(abs)
	real, ok := realDir(filepath.Dir(abs))
	if !ok {
		return false
	}
	root, common, ok := gitRoot(real)
	if !ok {
		return false
	}
	if c, err := filepath.EvalSymlinks(common); err == nil {
		common = c
	}
	rel, err := filepath.Rel(root, filepath.Join(real, filepath.Base(abs)))
	return err == nil && slices.Contains(wrappers().For(common), filepath.ToSlash(rel))
}

const hookReason = "OverSire refused this command: it skips the git hooks of the repo. Fix the cause that the hook shows. If the hook is wrong, ask the user."

func reason(replacement string) string {
	return "OverSire refused this command. Use: " + replacement + "\n" +
		"Verify runs tests in one queue for all agents at low priority, shares a run with the same input, and answers at once when the same input passed. " +
		"The output and the exit code are the same.\n" +
		"Run only the tests that cover your change, not a full suite.\n" +
		"Keep the rest of the line (cd, pipes) outside of Verify: a pipe or `; echo $?` in `sh -c` hides a failure."
}

// leavesProduct tells if the command is a build whose product stays in the folder.
// `go build` with a pattern that ends in "..." and no -o is only a compile check, as `go vet` is.
func leavesProduct(argv []string) bool {
	tool, build := shellcmd.Describe(argv)
	if tool != "go build" {
		return build
	}
	output := func(a string) bool {
		return a == "-o" || a == "--o" || strings.HasPrefix(a, "-o=") || strings.HasPrefix(a, "--o=")
	}
	pattern := func(a string) bool { return !strings.HasPrefix(a, "-") && strings.HasSuffix(a, "...") }
	return slices.ContainsFunc(argv, output) || !slices.ContainsFunc(argv, pattern)
}

// Gate refuses the shell calls that run tests or builds. It implements hooks.Gate.
type Gate struct {
	getenv func(string) string
	load   func() Wrappers
}

func NewGate(getenv func(string) string) *Gate { return &Gate{getenv: getenv} }

// WithWrappers makes the gate refuse the test scripts that load lists. The gate calls load at most one time for a call.
func (g *Gate) WithWrappers(load func() Wrappers) *Gate {
	g.load = load
	return g
}

// Refuse gives the reason for a Bash call that runs a test or build command. Another tool, or a bad input, is not refused.
func (g *Gate) Refuse(cwd, tool string, input json.RawMessage) (reason string, refused bool) {
	if tool != "Bash" || g.getenv != nil && g.getenv("OVERSIRE_VERIFY") == "off" {
		return "", false
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return "", false
	}
	load := g.load
	if load == nil {
		load = func() Wrappers { return Wrappers{} }
	}
	if r, ok := matchAt(in.Command, cwd, load); ok {
		return r.Reason, true
	}
	if skips, escaped := shellcmd.SkipsHooks(in.Command); skips && !escaped {
		return hookReason, true
	}
	return "", false
}
