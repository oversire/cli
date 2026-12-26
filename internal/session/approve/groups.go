package approve

import (
	"path"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/session"
)

// groupsOf gives the always-ask groups of one command.
func groupsOf(c Command, env Env) []session.AskGroup {
	var gs []session.AskGroup
	add := func(g session.AskGroup) {
		if !slices.Contains(gs, g) {
			gs = append(gs, g)
		}
	}
	for _, x := range append(slices.Clone(c.Redirects), c.Argv...) {
		if SecretPath(x) {
			add(session.GroupSecrets)
		}
	}
	if len(c.Argv) == 0 {
		return gs
	}
	prog, args := path.Base(c.Argv[0]), c.Argv[1:]
	pos := positionals(args)
	at := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	switch prog {
	case "git":
		sub, rest := gitSub(args)
		switch {
		case sub == "push":
			add(session.GroupPush)
		case sub == "clean", sub == "reset" && slices.Contains(rest, "--hard"):
			add(session.GroupDeleteWork)
		}
	case "gh":
		switch {
		case at(0) == "release":
			add(session.GroupPush)
		case at(0) == "pr" && at(1) == "merge":
			add(session.GroupMerge)
		}
	case "cargo":
		if at(0) == "publish" {
			add(session.GroupPush)
		}
	case "npm", "pnpm", "yarn", "bun":
		switch {
		case at(0) == "publish", at(0) == "npm" && at(1) == "publish":
			add(session.GroupPush)
		case at(0) == "exec" || at(0) == "dlx" || at(0) == "x":
			for _, g := range groupsOf(Command{Argv: pos[1:], Dir: c.Dir}, env) {
				add(g)
			}
		}
		if name, _, ok := npmScript(args); ok && strings.HasPrefix(name, "deploy") {
			add(session.GroupDeploy)
		}
	case "npx", "bunx", "pnpx":
		for _, g := range groupsOf(Command{Argv: pos, Dir: c.Dir}, env) {
			add(g)
		}
	case "wrangler":
		if slices.Contains(pos[:min(2, len(pos))], "deploy") || slices.Contains(pos[:min(2, len(pos))], "publish") {
			add(session.GroupDeploy)
		}
	case "terraform", "tofu":
		if at(0) == "apply" || at(0) == "destroy" {
			add(session.GroupDeploy)
		}
	case "oversire":
		switch {
		case at(0) == "review" && at(1) == "merge":
			add(session.GroupMerge)
		case at(0) == "item" && at(1) == "delete":
			add(session.GroupDeleteWork)
		}
	case "rm", "rmdir", "unlink":
		for _, p := range positionals(args) {
			if !safeDelete(p, c, env) {
				add(session.GroupDeleteWork)
			}
		}
	case "sudo", "doas", "launchctl":
		add(session.GroupSystem)
	case "brew":
		if slices.Contains([]string{"install", "uninstall", "upgrade", "reinstall", "tap", "untap"}, at(0)) {
			add(session.GroupSystem)
		}
	case "security":
		if slices.Contains([]string{"find-generic-password", "find-internet-password", "dump-keychain"}, at(0)) {
			add(session.GroupSecrets)
		}
	case "bw-inject", "infisical":
		add(session.GroupSecrets)
	}
	return gs
}

// positionals gives the arguments that are not flags. Each word after -- counts.
func positionals(args []string) []string {
	var out []string
	for i, x := range args {
		if x == "--" {
			return append(out, args[i+1:]...)
		}
		if !strings.HasPrefix(x, "-") {
			out = append(out, x)
		}
	}
	return out
}

// gitSub gives the git subcommand and its arguments. It skips the flags before the subcommand.
func gitSub(args []string) (sub string, rest []string) {
	for i := 0; i < len(args); i++ {
		x := args[i]
		switch {
		case slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path"}, x):
			i++
		case strings.HasPrefix(x, "-"):
		default:
			return x, args[i+1:]
		}
	}
	return "", nil
}

// safeDelete tells if a delete of p stays in the session folder or in a scratch folder.
// It does not follow symlinks.
func safeDelete(p string, c Command, env Env) bool {
	if p == "" || strings.Contains(p, unknownPart) || strings.HasPrefix(p, "~") {
		return false
	}
	if !path.IsAbs(p) {
		if c.Dir == "" {
			return false
		}
		p = c.Dir + "/" + p
	}
	glob := false
	if i := strings.IndexAny(p, "*?[{"); i >= 0 {
		for _, part := range strings.Split(p[i:], "/") {
			if part == ".." {
				return false
			}
		}
		glob, p = true, p[:strings.LastIndex(p[:i], "/")+1]
	}
	p = path.Clean(p)
	under := func(root string) bool { return root != "" && strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/") }
	if root := env.Root; root != "" && root != "/" && root != env.Home && (under(root) || glob && p == root) {
		return true
	}
	if under(env.TmpDir) {
		return true
	}
	for _, t := range []string{"/private/tmp/", "/tmp/"} {
		if rest, ok := strings.CutPrefix(p, t+"claude-"); ok && strings.Contains(rest, "/") {
			return true
		}
	}
	return false
}

// SecretPath tells if p names an env file (.env or .env.*), also as the value of a flag.
func SecretPath(p string) bool {
	if i := strings.LastIndex(p, "="); i >= 0 && strings.HasPrefix(p, "-") {
		p = p[i+1:]
	}
	b := path.Base(p)
	return b == ".env" || strings.HasPrefix(b, ".env.") || strings.HasPrefix(b, ".env") && strings.ContainsAny(b, "*?[")
}
