package verify

import (
	"path"
	"slices"
	"strings"

	"github.com/oversire/cli/shellcmd"
)

// simple gives the words of a simple command after the env prefix, and tells if the Escape prefix was there.
func simple(c []shellcmd.Word) (args []string, escaped bool) {
	c = shellcmd.WithoutRedirects(c)
	prog, escaped := shellcmd.Program(c, Escape)
	if escaped {
		prog, _ = shellcmd.Program(slices.DeleteFunc(slices.Clone(c), func(w shellcmd.Word) bool { return w.Text == Escape }), Escape)
	}
	for _, w := range prog {
		args = append(args, w.Text)
	}
	return args, escaped
}

// SkipsHooks tells if a shell line has a git command that skips the git hooks.
// escaped is true when each such command has the Escape prefix.
func SkipsHooks(command string) (skips, escaped bool) {
	cmds, ok := shellcmd.Split(command)
	if !ok {
		return false, false
	}
	for _, c := range cmds {
		args, esc := simple(c)
		if len(args) == 0 || path.Base(args[0]) != "git" || !gitSkipsHooks(args[1:]) {
			continue
		}
		if !esc {
			return true, false
		}
		skips, escaped = true, true
	}
	return skips, escaped
}

// gitOptValue lists the global git options that take the next word as value.
var gitOptValue = []string{"-c", "-C", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--super-prefix", "--config-env"}

// gitSkipsHooks reads the arguments of a git command (after "git").
// It finds -c core.hooksPath=..., and --no-verify for commit, push and merge, and -n for commit.
func gitSkipsHooks(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-c" || a == "--config-env":
			if i+1 < len(args) && isHooksPath(args[i+1]) {
				return true
			}
			i++
		case strings.HasPrefix(a, "-c") && !strings.HasPrefix(a, "--") && isHooksPath(a[2:]):
			return true
		case strings.HasPrefix(a, "--config-env=") && isHooksPath(strings.TrimPrefix(a, "--config-env=")):
			return true
		case slices.Contains(gitOptValue, a):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return subSkipsHooks(a, args[i+1:])
		}
	}
	return false
}

func isHooksPath(kv string) bool {
	k, _, _ := strings.Cut(kv, "=")
	return strings.EqualFold(k, "core.hookspath")
}

// commitOptValue lists the options of commit, push and merge that take the next word as value.
var commitOptValue = []string{"-m", "-F", "-C", "-c", "-t", "--message", "--file", "--template", "--author", "--date", "--reuse-message", "--reedit-message", "-X", "--strategy-option", "--strategy", "--repo", "--receive-pack", "--exec"}

func subSkipsHooks(sub string, args []string) bool {
	switch sub {
	case "commit", "push", "merge":
	default:
		return false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return false
		case slices.Contains(commitOptValue, a):
			i++
		case a == "--no-verify":
			return true
		case sub == "commit" && commitShortN(a):
			return true
		}
	}
	return false
}

// commitShortN tells if a cluster of short flags of git commit has -n before a flag that takes a value.
func commitShortN(a string) bool {
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return false
	}
	for _, r := range a[1:] {
		switch r {
		case 'n':
			return true
		case 'm', 'F', 'C', 'c', 't', 'S', 'u':
			return false
		}
	}
	return false
}
