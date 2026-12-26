package verify

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/shellcmd"
)

// shellOpts are the shell options that change which failure reaches the exit code.
type shellOpts struct{ errexit, pipefail bool }

// read applies the option words of a shell or of `set`. rest starts at the first other word.
// script is true when -c was there.
func (o *shellOpts) read(args []string) (rest []string, script bool) {
	set := func(name string, on bool) {
		switch name {
		case "errexit":
			o.errexit = on
		case "pipefail":
			o.pipefail = on
		}
	}
	for len(args) > 0 && len(args[0]) > 1 && (args[0][0] == '-' || args[0][0] == '+') {
		a := args[0]
		args = args[1:]
		if strings.HasPrefix(a, "--") {
			continue
		}
		on := a[0] == '-'
		for _, f := range a[1:] {
			switch f {
			case 'e':
				o.errexit = on
			case 'c':
				script = true
			case 'o':
				if len(args) > 0 {
					set(args[0], on)
					args = args[1:]
				}
			}
		}
	}
	return args, script
}

// HidesExit tells if argv is a shell script (`sh -c ...`) in which a failure of a test or build command
// does not reach the exit code. tool is the tool name of that command.
func HidesExit(argv []string) (tool string, hidden bool) {
	words := make([]shellcmd.Word, len(argv))
	for i, a := range argv {
		words[i] = shellcmd.Word{Text: a}
	}
	args, _ := shellcmd.Simple(words)
	if len(args) == 0 || !slices.Contains([]string{"sh", "bash", "zsh"}, path.Base(args[0])) {
		return "", false
	}
	var opts shellOpts
	rest, script := opts.read(args[1:])
	if !script || len(rest) == 0 {
		return "", false
	}
	list, ok := shellcmd.List(rest[0])
	if !ok {
		return "", false
	}
	cmds := make([][]string, len(list))
	for i, c := range list {
		cmds[i], _ = shellcmd.Simple(c.Words)
	}
	for i, c := range cmds {
		if len(c) == 0 {
			continue
		}
		if c[0] == "set" {
			opts.read(c[1:])
			continue
		}
		if shellcmd.Heavy(path.Base(c[0]), c[1:]) && !slices.ContainsFunc(cmds[i+1:], setsExit) && losesFailure(list, i, opts) {
			tool, _ = shellcmd.Describe(append([]string{path.Base(c[0])}, c[1:]...))
			return tool, true
		}
	}
	return "", false
}

// setsExit tells if a command gives the exit code of the script itself.
func setsExit(c []string) bool {
	return len(c) > 0 && (c[0] == "false" || c[0] == "exit" && !slices.Equal(c, []string{"exit", "0"}))
}

// losesFailure follows a failure of the command i to the end of the script.
func losesFailure(list []shellcmd.Command, i int, opts shellOpts) bool {
	skipped := false // the failure skips the rest of an && chain
	for ; i < len(list); i++ {
		end := list[i].End
		if end == "(" {
			for depth := list[i].Depth; i+1 < len(list) && list[i+1].Depth > depth; {
				i++
			}
			if end = list[i].End; end == ")" {
				continue // the next words belong to the same command
			}
		}
		switch end {
		case "&&":
			skipped = true
		case "|":
			if !skipped && !opts.pipefail {
				return true
			}
		case "||", "&":
			return true
		case "":
			return false
		default:
			if i+1 == len(list) {
				return false
			}
			if w := list[i+1].Words[0].Text; !slices.Contains([]string{"}", "fi", "done", "esac"}, w) {
				return skipped || !opts.errexit
			}
		}
	}
	return false
}

var goPackageFail = regexp.MustCompile(`(?m)^FAIL\t(\S+)`)

// hiddenFailures reads the failed tests and Go packages from the log of a run that hides its exit code.
func hiddenFailures(tool string, log []byte) []string {
	names := FailedTests(tool, log)
	if len(names) == 0 && strings.HasPrefix(tool, "go ") {
		for _, m := range goPackageFail.FindAllSubmatch(log, MaxFailedTests) {
			names = append(names, string(m[1]))
		}
	}
	return names
}
