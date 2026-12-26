package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/vendors"
)

const vendorUsage = `usage:
  oversire vendor ls [--available] [--json]
  oversire vendor run [--project P | --account A] [--json] -- <command of the vendor CLI> [its flags]
  oversire vendor skill <vendor> [--json]
  oversire vendor install <vendor> [--json]
  oversire vendor remove <vendor> [--json]
  oversire vendor account ls [--json]
  oversire vendor account add PROVIDER [--workspace W] [--host URL] [--server URL] [--field KEY=VALUE]... [--replace] [--json]   (the token comes on stdin)
  oversire vendor account check ACCOUNT [--json]
  oversire vendor account rm ACCOUNT [--json]
The daemon of the home machine runs the vendor CLI of the account (plane-cli, big-timer-cli or gh) with its token.
--project picks the tracker account of the project. --account is <provider>:<id> or <id>, for example github:oversire.
vendor ls shows the version, the source (oversire or path) and the state (ok, old, missing) of each vendor CLI.
vendor ls --available lists each vendor that OverSire has, with the fields of its account.
vendor run refuses a missing vendor CLI, or one that is older than the version that OverSire needs.
Put the vendor command first, or give help or --help first. OverSire refuses the host and token flags, the login and
config commands, and the stream commands. The output has at most 1 MB. The vendor CLI has 45 s.
On Plane OverSire sets the workspace, and with --project the project: do not give -w, or -p with --project.
<vendor> is the PROVIDER of vendor ls: plane, bigtimer or github. vendor skill prints how to use the vendor CLI
through OverSire. Run it before the first vendor run for a vendor.
vendor install puts the newest checked vendor CLI in ~/.config/oversire/vendors/<vendor>/<version>/ (plane from
the signed Trebi catalog, bigtimer from its GitHub release). vendor run then uses that copy first. Install gh with
Homebrew. vendor remove deletes only the OverSire copy. An install waits at most 50 s. A longer install goes on:
run oversire vendor ls later.
Exit codes: 0 ok, 1 failed, refused, or a vendor exit that is not 0, 2 usage, 3 no daemon or no answer.`

// vendor runs `oversire vendor ls|run|skill|install|remove`.
func (c *cli) vendor(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(vendorUsage)}
	}
	switch args[0] {
	case "ls":
		return c.vendorList(ctx, args[1:])
	case "run":
		return c.vendorRun(ctx, args[1:])
	case "skill":
		return c.vendorSkill(ctx, args[1:])
	case "install", "remove":
		return c.vendorChange(ctx, "vendor."+args[0], args[1:])
	case "account":
		return c.vendorAccount(ctx, args[1:])
	}
	return &exitError{2, errors.New(vendorUsage)}
}

func (c *cli) vendorList(ctx context.Context, args []string) error {
	f := c.newAppFlags("vendor ls")
	available := f.fs.Bool("available", false, "list the vendors that an account can use")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(vendorUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(vendorUsage, nil)
	}
	if *available {
		return c.runAction(ctx, f, "vendor.catalog", map[string]any{}, c.printVendorCatalog)
	}
	return c.runAction(ctx, f, "vendor.list", map[string]any{}, c.printVendors)
}

func (c *cli) printVendorCatalog(data json.RawMessage) error {
	var out vendors.VendorCatalog
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PROVIDER\tLAYER\tNAME\tFIELDS")
	for _, v := range out.Vendors {
		fields := make([]string, len(v.Fields))
		for i, field := range v.Fields {
			fields[i] = field.Key
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", v.Provider, v.Layer, v.Name, dash(strings.Join(fields, " ")))
	}
	return tw.Flush()
}

func (c *cli) vendorSkill(ctx context.Context, args []string) error {
	f := c.newAppFlags("vendor skill")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(vendorUsage, err)
	}
	if len(pos) != 1 {
		return f.usage(vendorUsage, nil)
	}
	return c.runAction(ctx, f, "vendor.skill", map[string]any{"vendor": pos[0]}, c.printVendorSkill)
}

func (c *cli) printVendorSkill(data json.RawMessage) error {
	var out vendors.VendorSkillOutput
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	fmt.Fprint(c.out, "\n"+strings.TrimRight(out.Markdown, "\n")+"\n")
	return nil
}

// vendorChange runs `oversire vendor install|remove <vendor>`.
func (c *cli) vendorChange(ctx context.Context, action string, args []string) error {
	f := c.newAppFlags(strings.Replace(action, ".", " ", 1))
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(vendorUsage, err)
	}
	if len(pos) != 1 || pos[0] == "" {
		return f.usage(vendorUsage, errors.New("give one vendor, for example plane"))
	}
	return c.runAction(ctx, f, action, map[string]any{"vendor": strings.ToLower(pos[0])}, nil)
}

// vendorRun writes the stdout and the stderr of the vendor CLI as they are. A vendor exit that is not 0 gives exit 1.
func (c *cli) vendorRun(ctx context.Context, args []string) error {
	f, call, err := c.vendorRunCall(args)
	if err != nil {
		return err
	}
	res, err := c.callAction(ctx, f, "vendor.run", call)
	if err != nil {
		return err
	}
	return c.printVendorRun(f, res)
}

// vendorRunCall reads the words of `oversire vendor run` and gives the arguments of the action.
func (c *cli) vendorRunCall(args []string) (*appFlags, map[string]any, error) {
	flags, rest, ok := splitDash(args)
	switch {
	case !ok:
		return nil, nil, &exitError{2, fmt.Errorf("give -- before the command of the vendor CLI\n%s", vendorUsage)}
	case len(rest) == 0:
		return nil, nil, &exitError{2, fmt.Errorf("give the command of the vendor CLI after --\n%s", vendorUsage)}
	}
	f := c.newAppFlags("vendor run")
	account := f.fs.String("account", "", "the account, <provider>:<id> or <id>")
	if err := f.fs.Parse(flags); err != nil {
		return nil, nil, f.usage(vendorUsage, err)
	}
	if f.fs.NArg() > 0 {
		return nil, nil, f.usage(vendorUsage, fmt.Errorf("unexpected argument %q before --", f.fs.Arg(0)))
	}
	if (*f.project == "") == (*account == "") {
		return nil, nil, f.usage(vendorUsage, errors.New("give --project or --account, not both"))
	}
	call := map[string]any{"args": rest}
	if *f.project != "" {
		p, err := groom.NormalProject(*f.project)
		if err != nil {
			return nil, nil, f.usage(vendorUsage, err)
		}
		call["project"] = p
	} else {
		call["account"] = *account
	}
	// The paired daemon cannot use a folder of this machine.
	if c.clientTarget() == "" {
		wd, err := c.workdir()
		if err != nil {
			return nil, nil, err
		}
		call["cwd"] = wd
	}
	return f, call, nil
}

// printVendorRun prints the answer of vendor.run.
func (c *cli) printVendorRun(f *appFlags, res app.AppCallResult) error {
	var out vendors.VendorRunOutput
	hasOut := len(res.Data) > 0 && json.Unmarshal(res.Data, &out) == nil && out.Vendor != ""
	if *f.json {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return err
		}
		if res.Status != app.AppCallOK || (hasOut && out.Exit != 0) {
			return &exitError{1, errSilent}
		}
		return nil
	}
	if hasOut {
		fmt.Fprint(c.out, out.Stdout)
		fmt.Fprint(c.stderr(), out.Stderr)
		if out.Truncated {
			fmt.Fprintln(c.stderr(), "oversire: the output is cut at 1 MB.")
		}
	}
	if res.Status != app.AppCallOK {
		return &exitError{1, errors.New(res.Summary)}
	}
	if !hasOut {
		return fmt.Errorf("The answer is not valid: no vendor output")
	}
	if out.Exit != 0 {
		return &exitError{1, fmt.Errorf("%s exited with %d", out.Vendor, out.Exit)}
	}
	return nil
}

// splitDash splits args at the first "--". ok is false when there is no "--".
func splitDash(args []string) (flags, rest []string, ok bool) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i+1:], true
		}
	}
	return args, nil, false
}

func (c *cli) printVendors(data json.RawMessage) error {
	var rows []vendors.VendorCLIRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PROVIDER\tBINARY\tVERSION\tSOURCE\tSTATE\tPATH\tACCOUNTS\tPROJECTS")
	for _, r := range rows {
		source, state := dash(r.Source), dash(r.State)
		if r.Source == "path" && r.OwnVersion != "" {
			source = "path (oversire " + r.OwnVersion + " old)"
		}
		if r.Job != "" {
			state += " (" + r.Job + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Provider, r.Binary, dash(r.Version), source,
			state, dash(r.Path), dash(strings.Join(r.Accounts, ",")), dash(strings.Join(r.Projects, ",")))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, r := range rows {
		if p := r.Problem(); p != "" {
			fmt.Fprintf(c.out, "%s: %s\n", r.Provider, p)
		}
	}
	return nil
}

// vendorHelp is the part of the main usage text for vendor.
const vendorHelp = `  oversire vendor ls [--json]                          list the vendor CLIs that OverSire can run, with the version and the state
  oversire vendor run [--project P | --account A] -- <command> [flags]
                                                       run the vendor CLI of the account with its token
  oversire vendor skill <vendor>                       print how to use the vendor CLI through OverSire
  oversire vendor install <vendor>                     install the checked vendor CLI in ~/.config/oversire/vendors (plane, bigtimer)
  oversire vendor remove <vendor>                      delete the OverSire copy of the vendor CLI
  oversire vendor account ls [--json]                  list the Plane, Big Timer and GitHub accounts with the last check and the projects
  oversire vendor account add PROVIDER [--workspace W] [--host URL] [--server URL] [--field KEY=VALUE]... [--replace]
                                                       test the token on stdin and save a Plane or Big Timer account (person only)
  oversire vendor account check ACCOUNT                test the token of an account
  oversire vendor account rm ACCOUNT                   remove a Plane or Big Timer account and its token (person only)
`
