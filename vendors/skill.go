package vendors

import (
	"fmt"
	"strings"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// skillPage is the text of `oversire vendor skill <vendor>`: a header from the descriptor, then the skill text of
// the CLI or a pointer to its help.
type skillPage struct {
	d                  provider.Descriptor
	accounts, projects []string
	bin                binary
	text               string // the output of the skill command; "": none
}

func (p skillPage) reference() string {
	switch {
	case p.bin.state() == "missing":
		return "notInstalled"
	case p.text == "":
		return "help"
	}
	return "skill"
}

func (p skillPage) helpForms() string {
	target := "--project <PROJECT>"
	if len(p.projects) == 0 {
		target = "--account <ACCOUNT>"
	}
	return "`oversire vendor run " + target + " -- help <command>`, or `-- <command> --help`"
}

func (p skillPage) header() string {
	cli := p.d.CLI
	bin := cli.Binary
	intro := "The OverSire app on this Mac runs " + bin + " for you."
	if cli.TokenEnv != "" {
		intro += " Do not run " + bin + " directly: it has no token outside OverSire."
	}
	account := "`oversire vendor run --account <ACCOUNT> -- <command> [flags]`"
	run := "Run: " + account + "."
	if len(p.projects) > 0 {
		run = "Run: `oversire vendor run --project <PROJECT> -- <command> [flags]`, or " + account + "."
	}
	lines := []string{run, "Put the command first, then its flags. Help: " + p.helpForms() + "."}
	var sets []string
	for _, s := range [][2]string{{cli.TokenEnv, " (the token of the account)"}, {cli.HostEnv, " (the host)"},
		{cli.AccountEnv, " (the workspace)"}, {cli.ProjectEnv, " (the project of --project)"}, {cli.ManagedEnv, "=OverSire"}} {
		if s[0] != "" {
			sets = append(sets, s[0]+s[1])
		}
	}
	if len(sets) > 0 {
		lines = append(lines, "The app sets: "+strings.Join(sets, ", ")+".")
	}
	if cli.TokenEnv == "" {
		lines = append(lines, bin+" keeps its own login. OverSire has no token for it.")
	}
	var flags []string
	if len(cli.LockedFlags) > 0 {
		flags = append(flags, "The app refuses these flags: "+strings.Join(cli.LockedFlags, ", ")+".")
	}
	if len(cli.ProjectFlags) > 0 {
		lead := "With --project, also: "
		if len(cli.LockedFlags) == 0 {
			lead = "The app refuses these flags with --project: "
		}
		flags = append(flags, lead+strings.Join(cli.ProjectFlags, ", ")+".")
	}
	if len(flags) > 0 {
		lines = append(lines, strings.Join(flags, " "))
	}
	if len(cli.DeniedCommands) > 0 {
		denied := make([]string, len(cli.DeniedCommands))
		for i, d := range cli.DeniedCommands {
			denied[i] = strings.Join(d, " ")
		}
		lines = append(lines, "The app refuses these commands: "+strings.Join(denied, ", ")+".")
	}
	accounts := "Accounts: none. Add one in Settings › Providers."
	if len(p.accounts) > 0 {
		accounts = "Accounts: " + strings.Join(p.accounts, ", ") + "."
	}
	projects := "none"
	if len(p.projects) > 0 {
		projects = strings.Join(p.projects, ", ")
	}
	lines = append(lines, accounts+" Projects: "+projects+".", p.installLine(),
		fmt.Sprintf("The app sends no stdin and gives no TTY. The output has at most %d MB. The command has %d s.",
			maxStdout>>20, int(runWait.Seconds())))
	return fmt.Sprintf("# %s (%s): %s through OverSire\n\n%s\n\n- %s\n", p.d.Name, p.d.ID, bin, intro, strings.Join(lines, "\n- "))
}

func (p skillPage) installLine() string {
	b := p.bin
	name := b.cli.Binary
	if b.version != nil {
		name += " " + b.version.String()
	}
	place := "PATH copy at " + b.path + "."
	if b.source == "oversire" {
		place = "OverSire copy at " + b.path + "."
	}
	switch b.state() {
	case "old":
		return name + ": old, OverSire needs " + b.cli.MinVersion + ". " + place
	case "missing":
		return b.cli.Binary + ": not installed."
	}
	return name + ": " + place
}

func (p skillPage) output() wire.VendorSkillOutput {
	cli := p.d.CLI
	var body string
	switch p.reference() {
	case "skill":
		body = strings.TrimRight(p.text, "\r\n")
	case "help":
		body = cli.Binary + " gave no skill text. It can be an old version. Read the help: " + p.helpForms() + "."
		if cli.SkillCommand == nil {
			body = cli.Binary + " has no skill text for OverSire. Read the help: " + p.helpForms() + "."
		}
	default:
		body = p.bin.row().Problem()
	}
	return wire.VendorSkillOutput{Vendor: p.d.ID, Binary: cli.Binary, Path: p.bin.path, Reference: p.reference(),
		Markdown: p.header() + "\n## " + cli.Binary + " reference\n\n" + body + "\n"}
}

func (p skillPage) summary() string {
	bin := p.d.CLI.Binary
	switch p.reference() {
	case "skill":
		return "The skill of " + bin + "."
	case "notInstalled":
		return bin + " is not installed."
	}
	if p.d.CLI.SkillCommand == nil {
		return bin + " has no skill text. Read its help."
	}
	return bin + " gave no skill text. Read its help."
}
