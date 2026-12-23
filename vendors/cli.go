package vendors

import (
	"cmp"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/oversire/cli/provider"
)

// childPath is the PATH of each child. CallsOptions.Paths is only where the daemon looks for a binary.
const childPath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"

func isHelp(arg string) bool { return arg == "--help" || arg == "-h" }

// flagName is the flag without its dashes and without a value after "=".
func flagName(arg string) string {
	name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
	return name
}

// commandWords are the leading args that are not flags.
func commandWords(args []string) []string {
	n := slices.IndexFunc(args, func(a string) bool { return strings.HasPrefix(a, "-") })
	if n < 0 {
		n = len(args)
	}
	return args[:n]
}

// summaryWords are the words of the event row: at most 3 command words of lower-case letters and hyphens.
func summaryWords(args []string) []string {
	if len(args) > 0 && isHelp(args[0]) {
		return []string{"help"}
	}
	words := []string{}
	for _, w := range commandWords(args) {
		if len(words) == 3 || strings.ContainsFunc(w, func(r rune) bool { return r != '-' && (r < 'a' || r > 'z') }) {
			break
		}
		words = append(words, w)
	}
	return words
}

// refusal tells why OverSire does not run args, or "". project: the call has --project.
func refusal(cli *provider.VendorCLI, args []string, project bool) string {
	switch {
	case len(args) == 0:
		return "Give the vendor command after --."
	case strings.HasPrefix(args[0], "-") && !isHelp(args[0]):
		return "Put the command first, then its flags."
	}
	has := func(flags []string, name string) bool {
		return slices.ContainsFunc(flags, func(f string) bool { return flagName(f) == name })
	}
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		flag, _, _ := strings.Cut(a, "=")
		switch {
		case has(cli.LockedFlags, flagName(a)):
			return "OverSire sets " + flag + ". Do not give it."
		case project && has(cli.ProjectFlags, flagName(a)):
			return "OverSire sets " + flag + " from --project. Do not give it."
		}
	}
	words := commandWords(args)
	for _, d := range cli.DeniedCommands {
		if len(words) >= len(d) && slices.EqualFunc(words[:len(d)], d, strings.EqualFold) {
			return "OverSire does not run the command " + strings.Join(d, " ") + "."
		}
	}
	return ""
}

// managedEnv is the fixed part of each environment. The version probe and the skill command get nothing else.
func managedEnv(cli *provider.VendorCLI, environ func(string) string) map[string]string {
	env := map[string]string{
		"PATH":     childPath,
		"HOME":     environ("HOME"),
		"LANG":     "en_US.UTF-8",
		"TMPDIR":   cmp.Or(environ("TMPDIR"), os.TempDir()),
		"NO_COLOR": "1",
		"TERM":     "dumb",
	}
	if cli.ManagedEnv != "" {
		env[cli.ManagedEnv] = "OverSire"
	}
	return env
}

// runEnv is the environment of one run of an account.
func runEnv(cli *provider.VendorCLI, r Record, project, token string, environ func(string) string) map[string]string {
	env := managedEnv(cli, environ)
	for _, name := range cli.PassEnv {
		if v := environ(name); v != "" {
			env[name] = v
		}
	}
	set := func(name, v string) {
		if name != "" && v != "" {
			env[name] = v
		}
	}
	set(cli.HostEnv, cmp.Or(strings.TrimSpace(r.Values[cli.HostField]), cli.DefaultHost))
	set(cli.AccountEnv, cmp.Or(r.Values["workspace"], r.Account.ID))
	set(cli.ProjectEnv, project)
	set(cli.TokenEnv, token)
	return env
}

func envList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		out = append(out, k+"="+env[k])
	}
	return out
}
