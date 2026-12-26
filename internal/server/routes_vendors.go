package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/vendors"
)

// VendorAccountRoutes gives the saved vendor accounts, with no token, to a new home.
func VendorAccountRoutes(a *vendors.Accounts) []Route {
	return []Route{{Pattern: "GET /v1/vendor-accounts", Access: Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, a.Stored())
	}}}
}

type vendorDeskActions struct{ desk *vendors.Desk }

// VendorAccountActions gives the vendor account entries of the action table.
func VendorAccountActions(d *vendors.Desk) []Action {
	a := vendorDeskActions{d}
	account := []ActionArg{{Name: "account", Type: ArgString, Required: true, Help: "<provider>:<id> or <id>."}}
	return []Action{
		{ID: "vendor.catalog", Title: "Vendors that OverSire has", Kind: ActionRead, Command: "vendor ls", Run: a.catalog,
			Help: "Lists each vendor that OverSire has, with its layer and the fields of an account."},
		{ID: "vendorAccount.list", Title: "List the vendor accounts", Kind: ActionRead, Command: "vendor account ls",
			Help: "Lists the vendor accounts of the home machine with the state of each one. No token.", Run: a.list},
		{ID: "vendorAccount.check", Title: "Check a vendor account", Kind: ActionRead, Command: "vendor account check", Args: account,
			Help: "Reads the user of an account with its token.", Run: a.check},
		{ID: "vendorAccount.add", Title: "Add a vendor account", Kind: ActionSettings, Command: "vendor account add",
			HumanOnly: true, HostOnly: true, Run: a.add,
			Help: "Tests a tracker token and saves the account on the home machine. A person only.",
			Args: []ActionArg{
				{Name: "provider", Type: ArgString, Required: true, Help: "plane or bigtimer."},
				{Name: "values", Type: ArgObject, Required: true, Help: "The fields that are not secret: workspace and host, or server."},
				{Name: "token", Type: ArgString, Secret: true, Help: "The token. A change with no token keeps the stored one."},
				{Name: "replace", Type: ArgBool, Help: "Changes the account that exists."},
				{Name: "replacing", Type: ArgString, Help: "<provider>:<id> of the account that a form edits."},
			}},
		{ID: "vendorAccount.remove", Title: "Remove a vendor account", Kind: ActionSettings, Command: "vendor account rm", Args: account,
			HumanOnly: true, HostOnly: true, Run: a.remove,
			Help: "Deletes a tracker account and its token from the home machine. A person only."},
	}
}

// moduleError gives a refusal of a module as the error of a call that did not run.
func moduleError(err error) error {
	if r, ok := errors.AsType[*app.Refusal](err); ok {
		return NotAllowed("%s", r.Text)
	}
	return err
}

func accountArg(c Call) string {
	var args struct {
		Account string `json:"account"`
	}
	_ = c.Decode(&args) // bad args give an empty name, which names no account
	return args.Account
}

func connected(user string) string {
	if user == "" {
		return ""
	}
	return ". Connected as " + user
}

func (a vendorDeskActions) catalog(context.Context, Call) (Answer, error) {
	out := a.desk.Catalog()
	return Answer{Summary: fmt.Sprintf("OverSire has %d vendors.", len(out.Vendors)), Data: out}, nil
}

func (a vendorDeskActions) list(context.Context, Call) (Answer, error) {
	rows := a.desk.List()
	return Answer{Summary: fmt.Sprintf("%d vendor account%s.", len(rows), plural(len(rows))), Data: rows}, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (a vendorDeskActions) check(ctx context.Context, c Call) (Answer, error) {
	row, user, err := a.desk.Check(ctx, accountArg(c))
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Account " + row.ID + " is ok" + connected(user) + ".", Data: row}, nil
}

func (a vendorDeskActions) add(ctx context.Context, c Call) (Answer, error) {
	var args vendors.VendorAccountAddArgs
	if err := c.Decode(&args); err != nil {
		return Answer{}, err
	}
	row, user, err := a.desk.Add(ctx, c.Who, args)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	done := "added"
	if args.Replace || args.Replacing != "" {
		done = "saved"
	}
	return Answer{Summary: "Account " + row.ID + " " + done + connected(user) + ".", Data: row}, nil
}

func (a vendorDeskActions) remove(ctx context.Context, c Call) (Answer, error) {
	row, err := a.desk.Remove(ctx, c.Who, accountArg(c))
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Account " + row.ID + " removed.", Data: row}, nil
}

type vendorCLIActions struct{ calls *vendors.Calls }

// VendorCLIActions gives the vendor CLI entries of the action table.
func VendorCLIActions(c *vendors.Calls) []Action {
	a := vendorCLIActions{c}
	change := func(remove bool) func(context.Context, Call) (Answer, error) {
		return func(ctx context.Context, call Call) (Answer, error) { return a.change(ctx, call, remove) }
	}
	vendor := []ActionArg{{Name: "vendor", Type: ArgString, Required: true, Help: "The PROVIDER of vendor ls: plane, bigtimer or github."}}
	return []Action{
		{ID: "vendor.install", Title: "Install a vendor CLI", Kind: ActionChange, Command: "vendor install", Args: vendor, HostOnly: true,
			Help: "Installs the newest checked vendor CLI in the OverSire folder of the home machine. Install gh with Homebrew.", Run: change(false)},
		{ID: "vendor.list", Title: "List the vendor CLIs", Kind: ActionRead, Command: "vendor ls",
			Help: "Lists the vendor CLIs with the version, the state, the accounts and the projects.", Run: a.list},
		{ID: "vendor.remove", Title: "Remove a vendor CLI", Kind: ActionChange, Command: "vendor remove", Args: vendor, HostOnly: true,
			Help: "Deletes the OverSire copy of a vendor CLI. The PATH copy stays.", Run: change(true)},
		{ID: "vendor.run", Title: "Run a vendor CLI", Kind: ActionChange, Command: "vendor run",
			Help: "Runs the vendor CLI of an account with its token. Give project or account. Read vendor skill first.",
			Args: []ActionArg{
				{Name: "project", Type: ArgString, Help: "The project identifier. It picks the tracker account."},
				{Name: "account", Type: ArgString, Help: "<provider>:<id> or <id>."},
				{Name: "args", Type: ArgStrings, Required: true, Help: "The command of the vendor CLI, then its flags."},
				{Name: "cwd", Type: ArgString, Help: "The working folder, on the home machine."},
			}, Run: a.run},
		{ID: "vendor.skill", Title: "Show how to use a vendor CLI", Kind: ActionRead, Command: "vendor skill", Args: vendor,
			Help: "Gives the text that tells how to use a vendor CLI through OverSire.", Run: a.skill},
	}
}

func (a vendorCLIActions) list(ctx context.Context, _ Call) (Answer, error) {
	rows, err := a.calls.List(ctx)
	return Answer{Summary: fmt.Sprintf("%d vendor CLI%s.", len(rows), plural(len(rows))), Data: rows}, err
}

func (a vendorCLIActions) skill(ctx context.Context, c Call) (Answer, error) {
	var args vendors.VendorSkillArgs
	_ = c.Decode(&args) // bad args give an empty name, and the refusal of the call
	out, summary, err := a.calls.Skill(ctx, args.Vendor)
	if out == nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: summary, Data: *out}, err
}

func (a vendorCLIActions) run(ctx context.Context, c Call) (Answer, error) {
	var args vendors.VendorRunArgs
	if c.Decode(&args) != nil || args.Args == nil {
		return Answer{}, NotAllowed("Give --project or --account, and the command after --.")
	}
	out, err := a.calls.Run(ctx, c.Who, args)
	if out == nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: fmt.Sprintf("%s exit %d.", out.Vendor, out.Exit), Data: *out}, err
}

func (a vendorCLIActions) change(ctx context.Context, c Call, remove bool) (Answer, error) {
	var args vendors.VendorActionArgs
	if c.Decode(&args) != nil || args.Vendor == "" {
		return Answer{}, NotAllowed("Give one vendor id, for example plane.")
	}
	ch, summary, err := a.calls.Change(ctx, c.Who, args.Vendor, remove)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: summary, Data: ch}, nil
}
