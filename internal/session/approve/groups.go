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
	for _, g := range programGroups(path.Base(c.Argv[0]), c.Argv[1:], c, env) {
		add(g)
	}
	return gs
}

// programGroups gives the groups that a program and its arguments need.
func programGroups(prog string, args []string, c Command, env Env) []session.AskGroup {
	switch prog {
	case "git":
		sub, rest := gitSub(args)
		switch {
		case sub == "push":
			return []session.AskGroup{session.GroupPush}
		case sub == "clean", sub == "reset" && slices.Contains(rest, "--hard"):
			return []session.AskGroup{session.GroupDeleteWork}
		}
	case "npm", "pnpm", "yarn", "bun":
		return packageGroups(args, c, env)
	case "npx", "bunx", "pnpx":
		return groupsOf(Command{Argv: positionals(args), Dir: c.Dir}, env)
	case "rm", "rmdir", "unlink":
		if slices.ContainsFunc(positionals(args), func(p string) bool { return !safeDelete(p, c, env) }) {
			return []session.AskGroup{session.GroupDeleteWork}
		}
	default:
		if g := subcommandGroup(prog, positionals(args)); g != "" {
			return []session.AskGroup{g}
		}
	}
	return nil
}

// packageGroups gives the groups of an npm, pnpm, yarn or bun command.
func packageGroups(args []string, c Command, env Env) []session.AskGroup {
	pos := positionals(args)
	at := wordAt(pos)
	var gs []session.AskGroup
	switch {
	case at(0) == "publish", at(0) == "npm" && at(1) == "publish":
		gs = []session.AskGroup{session.GroupPush}
	case at(0) == "exec" || at(0) == "dlx" || at(0) == "x":
		gs = groupsOf(Command{Argv: pos[1:], Dir: c.Dir}, env)
	}
	if name, _, ok := npmScript(args); ok && strings.HasPrefix(name, "deploy") {
		gs = append(gs, session.GroupDeploy)
	}
	return gs
}

// subcommandGroup gives the group of a program by its first words, or "".
func subcommandGroup(prog string, pos []string) session.AskGroup {
	at := wordAt(pos)
	one := prog + " " + at(0)
	switch one {
	case "gh release", "cargo publish":
		return session.GroupPush
	case "terraform apply", "terraform destroy", "tofu apply", "tofu destroy":
		return session.GroupDeploy
	case "brew install", "brew uninstall", "brew upgrade", "brew reinstall", "brew tap", "brew untap":
		return session.GroupSystem
	case "security find-generic-password", "security find-internet-password", "security dump-keychain":
		return session.GroupSecrets
	}
	switch one + " " + at(1) {
	case "gh pr merge", "oversire review merge":
		return session.GroupMerge
	case "oversire item delete":
		return session.GroupDeleteWork
	}
	switch prog {
	case "sudo", "doas", "launchctl":
		return session.GroupSystem
	case "bw-inject", "infisical":
		return session.GroupSecrets
	case "wrangler":
		if first := pos[:min(2, len(pos))]; slices.Contains(first, "deploy") || slices.Contains(first, "publish") {
			return session.GroupDeploy
		}
	}
	return ""
}

// wordGroups tells if the words of prog select its group.
func wordGroups(prog string) bool {
	switch prog {
	case "gh", "oversire", "cargo", "terraform", "tofu", "brew", "security", "wrangler",
		"npm", "pnpm", "yarn", "bun", "npx", "bunx", "pnpx":
		return true
	}
	return false
}

// wordAt gives the word at i, or "".
func wordAt(words []string) func(i int) string {
	return func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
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
		case slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env", "--attr-source"}, x):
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
	// zsh reads =name as the path of a program.
	if p == "" || strings.Contains(p, unknownPart) || strings.HasPrefix(p, "~") || strings.HasPrefix(p, "=") {
		return false
	}
	if !path.IsAbs(p) {
		if c.Dir == "" {
			return false
		}
		p = c.Dir + "/" + p
	}
	p, glob, ok := globBase(p)
	if !ok {
		return false
	}
	p = path.Clean(p)
	if root := env.Root; root != "" && root != "/" && root != env.Home && (inside(p, root) || glob && p == root) {
		return true
	}
	return inside(p, env.TmpDir) || inClaudeScratch(p)
}

// globBase cuts a glob pattern to the folder before its first wildcard. ok is false when the rest can leave that
// folder.
func globBase(p string) (dir string, glob, ok bool) {
	i := strings.IndexAny(p, "*?[{")
	if i < 0 {
		return p, false, true
	}
	if slices.Contains(strings.Split(p[i:], "/"), "..") {
		return "", false, false
	}
	return p[:strings.LastIndex(p[:i], "/")+1], true, true
}

func inside(p, root string) bool {
	return root != "" && strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/")
}

// inClaudeScratch tells if p is in the scratch folder of a Claude Code session.
func inClaudeScratch(p string) bool {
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
