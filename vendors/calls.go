package vendors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/proc"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// The limits of one vendor command.
const (
	runWait   = 45 * time.Second
	maxStdout = 1 << 20
	maxStderr = 64 << 10
	// installWait is under the 60 s of the relay. A longer install goes on.
	installWait = 50 * time.Second
)

const notHere = "The accounts are not here yet. Start the OverSire app one time."

// Runner is proc.Local.
type Runner interface {
	Exec(ctx context.Context, c proc.Cmd) (proc.Exit, error)
}

// Rows is *capture.Writer.
type Rows interface {
	AddFor(s wire.DaemonSession, d wire.EventDraft)
}

// CallsOptions are the parts that Calls uses. All are necessary.
type CallsOptions struct {
	Accounts  *Accounts
	Providers *provider.Registry
	Run       Runner
	Install   *Installer
	Rows      Rows
	Machine   string
	Environ   func(string) string
	Paths     []string // the folders of a PATH copy
	Now       func() time.Time
}

// Calls runs the vendor actions of the daemon, with the copy of the accounts.
type Calls struct {
	o      CallsOptions
	probes prober

	mu    sync.Mutex
	gates map[string]chan struct{} // one command at a time for each account
}

func NewCalls(o CallsOptions) *Calls {
	return &Calls{o: o, probes: prober{run: o.Run, environ: o.Environ}, gates: map[string]chan struct{}{}}
}

type actionRun = func(context.Context, action.Call) (action.Answer, error)

// Actions gives the vendor entries of the action table.
func (c *Calls) Actions() []action.Spec {
	// A member app runs none of them: only the CLI reaches a token.
	cliOnly := func(run actionRun) actionRun {
		return func(ctx context.Context, call action.Call) (action.Answer, error) {
			if call.Door != action.DoorCLI {
				return action.Answer{}, action.NotAllowed("A vendor command runs only from the CLI.")
			}
			return run(ctx, call)
		}
	}
	current := func(run actionRun) actionRun {
		return cliOnly(func(ctx context.Context, call action.Call) (action.Answer, error) {
			if !c.o.Accounts.Current() {
				return action.Answer{}, errors.New(notHere)
			}
			return run(ctx, call)
		})
	}
	change := func(remove bool) actionRun {
		return cliOnly(func(ctx context.Context, call action.Call) (action.Answer, error) { return c.change(ctx, call, remove) })
	}
	vendor := []action.Arg{{Name: "vendor", Type: action.String, Required: true, Help: "The PROVIDER of vendor ls: plane, bigtimer or github."}}
	return []action.Spec{
		{ID: "vendor.install", Title: "Install a vendor CLI", Kind: action.Change, Command: "vendor install", Args: vendor, HostOnly: true,
			Help: "Installs the newest checked vendor CLI in the OverSire folder of the home machine. Install gh with Homebrew.", Run: change(false)},
		{ID: "vendor.list", Title: "List the vendor CLIs", Kind: action.Read, Command: "vendor ls",
			Help: "Lists the vendor CLIs with the version, the state, the accounts and the projects.", Run: current(c.list)},
		{ID: "vendor.remove", Title: "Remove a vendor CLI", Kind: action.Change, Command: "vendor remove", Args: vendor, HostOnly: true,
			Help: "Deletes the OverSire copy of a vendor CLI. The PATH copy stays.", Run: change(true)},
		{ID: "vendor.run", Title: "Run a vendor CLI", Kind: action.Change, Command: "vendor run",
			Help: "Runs the vendor CLI of an account with its token. Give project or account. Read vendor skill first.",
			Args: []action.Arg{
				{Name: "project", Type: action.String, Help: "The project identifier. It picks the tracker account."},
				{Name: "account", Type: action.String, Help: "<provider>:<id> or <id>."},
				{Name: "args", Type: action.Strings, Required: true, Help: "The command of the vendor CLI, then its flags."},
				{Name: "cwd", Type: action.String, Help: "The working folder, on the home machine."},
			}, Run: current(c.run)},
		{ID: "vendor.skill", Title: "Show how to use a vendor CLI", Kind: action.Read, Command: "vendor skill", Args: vendor,
			Help: "Gives the text that tells how to use a vendor CLI through OverSire.", Run: current(c.skill)},
	}
}

func refused(call wire.AppCall, summary string) wire.AppCallResult {
	return wire.AppCallResult{ID: call.ID, Status: wire.AppCallNotAllowed, Summary: summary}
}

func failed(call wire.AppCall, summary string) wire.AppCallResult {
	return wire.AppCallResult{ID: call.ID, Status: wire.AppCallFailed, Summary: summary}
}

func result(call wire.AppCall, status wire.AppCallStatus, summary string, data any) wire.AppCallResult {
	b, _ := json.Marshal(data) // the data types of the vendor calls always marshal
	return wire.AppCallResult{ID: call.ID, Status: status, Summary: summary, Data: b}
}

// cliOf gives the descriptor of a vendor that has a CLI.
func (c *Calls) cliOf(vendor string) (provider.Descriptor, bool) {
	d, ok := c.o.Providers.Descriptor(vendor)
	return d, ok && d.CLI != nil
}

// vendor finds a vendor with a CLI, with no case difference. why is the refusal.
func (c *Calls) vendor(name string) (d provider.Descriptor, why string) {
	var known []string
	for _, l := range []provider.Layer{provider.LayerTracker, provider.LayerCodeHost, provider.LayerCI} {
		for _, d := range c.o.Providers.Descriptors(l) {
			if d.CLI == nil {
				continue
			}
			if strings.EqualFold(d.ID, name) {
				return d, ""
			}
			known = append(known, d.ID)
		}
	}
	slices.Sort(known)
	why = "OverSire has no vendor " + name + "."
	if n := len(known); n > 1 {
		why += " Give " + strings.Join(known[:n-1], ", ") + " or " + known[n-1] + "."
	} else if n == 1 {
		why += " Give " + known[0] + "."
	}
	return d, why
}

// binary is the copy that vendor.run runs.
func (c *Calls) binary(ctx context.Context, d provider.Descriptor) binary {
	cli := d.CLI
	own := binary{vendor: d.ID, cli: cli, path: c.o.Install.own(d.ID, cli.Binary)}
	if own.path != "" {
		own.source, own.version = "oversire", c.probes.version(ctx, own.path, cli)
	}
	found := binary{vendor: d.ID, cli: cli}
	// An ok OverSire copy wins: no probe of the PATH copy.
	if own.state() != "ok" {
		for _, dir := range c.o.Paths {
			if p := filepath.Join(dir, cli.Binary); executable(p) {
				found.path, found.source, found.version = p, "path", c.probes.version(ctx, p, cli)
				break
			}
		}
	}
	return prefer(own, found)
}

// uses gives the accounts and the projects of a vendor, sorted.
func (c *Calls) uses(vendor string) (accounts, projects []string) {
	accounts, projects = []string{}, []string{}
	for _, r := range c.o.Accounts.List() {
		if r.Account.Provider == vendor {
			accounts = append(accounts, r.Name())
		}
	}
	links, _ := c.o.Accounts.Projects()
	for _, l := range links {
		if l.Account.Provider == vendor {
			projects = append(projects, l.Identifier)
		}
	}
	slices.Sort(projects)
	return accounts, projects
}

func (c *Calls) list(ctx context.Context, _ action.Call) (action.Answer, error) {
	vendors := map[string]bool{}
	for _, r := range c.o.Accounts.List() {
		vendors[r.Account.Provider] = true
	}
	rows := []wire.VendorCLIRow{}
	for _, vendor := range slices.Sorted(maps.Keys(vendors)) {
		d, ok := c.cliOf(vendor)
		if !ok {
			continue
		}
		row := c.binary(ctx, d).row()
		row.Vendor, row.Job = d.Name, c.o.Install.running(vendor)
		row.Accounts, row.Projects = c.uses(vendor)
		rows = append(rows, row)
	}
	plural := "s"
	if len(rows) == 1 {
		plural = ""
	}
	return action.Answer{Summary: fmt.Sprintf("%d vendor CLI%s.", len(rows), plural), Data: rows}, ctx.Err()
}

// skill gives the page of vendor.skill. A read: it writes no row.
func (c *Calls) skill(ctx context.Context, call action.Call) (action.Answer, error) {
	var args wire.VendorSkillArgs
	_ = call.Decode(&args) // bad args give an empty name, and the refusal below
	d, why := c.vendor(args.Vendor)
	if why != "" {
		return action.Answer{}, action.NotAllowed("%s", why)
	}
	p := skillPage{d: d, bin: c.binary(ctx, d)}
	p.accounts, p.projects = c.uses(d.ID)
	if p.bin.path != "" && d.CLI.SkillCommand != nil {
		runCtx, cancel := context.WithTimeout(ctx, runWait)
		defer cancel()
		exit, err := c.o.Run.Exec(runCtx, proc.Cmd{Exe: p.bin.path, Args: d.CLI.SkillCommand,
			Env: envList(managedEnv(d.CLI, c.o.Environ)), MaxStdout: maxStdout, MaxStderr: maxStderr})
		if err == nil && !exit.TimedOut && !exit.Truncated && exit.Code == 0 {
			if text := clean(exit.Stdout, false, ""); strings.TrimSpace(text) != "" {
				p.text = text
			}
		}
	}
	return action.Answer{Summary: p.summary(), Data: p.output()}, ctx.Err()
}

// target is the account of one vendor.run.
type target struct {
	record  Record
	d       provider.Descriptor
	project string // the identifier of --project
}

// matching gives the records that name can be: <provider>:<id> or <id>, with no case difference. An id can hold
// a colon (a Big Timer server with a port).
func matching(records []Record, name string) []Record {
	var out []Record
	for _, r := range records {
		if strings.EqualFold(name, r.Account.ID) || strings.EqualFold(name, r.Name()) {
			out = append(out, r)
		}
	}
	return out
}

// resolve finds the account of the args. why is the refusal.
func (c *Calls) resolve(a wire.VendorRunArgs) (t target, why string) {
	records := c.o.Accounts.List()
	noCLI := func(vendor string) string {
		if d, ok := c.o.Providers.Descriptor(vendor); ok {
			vendor = d.Name
		}
		return vendor + " has no vendor CLI in OverSire."
	}
	switch {
	case a.Project == "" && a.Account == "":
		return t, "Give --project or --account. Run oversire vendor ls."
	case a.Project != "" && a.Account != "":
		return t, "Give --project or --account, not both."
	case a.Project != "":
		links, _ := c.o.Accounts.Projects()
		i := slices.IndexFunc(links, func(l wire.VendorProjectLink) bool { return strings.EqualFold(l.Identifier, a.Project) })
		if i < 0 {
			return t, "OverSire has no loaded project " + a.Project + "."
		}
		n := slices.IndexFunc(records, func(r Record) bool { return r.Account == links[i].Account })
		if n < 0 {
			return t, "OverSire has no account " + Record{Account: links[i].Account}.Name() + "."
		}
		t.record, t.project = records[n], links[i].Identifier
	default:
		found := matching(records, a.Account)
		var withCLI []Record
		for _, r := range found {
			if _, ok := c.cliOf(r.Account.Provider); ok {
				withCLI = append(withCLI, r)
			}
		}
		switch {
		case len(found) == 0:
			return t, "OverSire has no account " + a.Account + "."
		case len(withCLI) == 0:
			return t, noCLI(found[0].Account.Provider)
		case len(withCLI) > 1:
			names := make([]string, len(withCLI))
			for i, r := range withCLI {
				names[i] = r.Name()
			}
			return t, withCLI[0].Account.ID + " is " + strings.Join(names, " or ") + ". Give --account <provider>:<id>."
		}
		t.record = withCLI[0]
	}
	d, ok := c.cliOf(t.record.Account.Provider)
	if !ok {
		return t, noCLI(t.record.Account.Provider)
	}
	t.d = d
	return t, ""
}

func (c *Calls) gate(account string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gates[account] == nil {
		c.gates[account] = make(chan struct{}, 1)
	}
	return c.gates[account]
}

// run runs one vendor command.
func (c *Calls) run(ctx context.Context, call action.Call) (action.Answer, error) {
	refuse := func(why string) (action.Answer, error) { return action.Answer{}, action.NotAllowed("%s", why) }
	var a wire.VendorRunArgs
	if call.Decode(&a) != nil || a.Args == nil {
		return refuse("Give --project or --account, and the command after --.")
	}
	if _, linked := c.o.Accounts.Projects(); a.Project != "" && a.Account == "" && !linked {
		return action.Answer{}, errors.New(notHere)
	}
	t, why := c.resolve(a)
	if why != "" {
		return refuse(why)
	}
	cli, name := t.d.CLI, t.record.Name()
	if why := refusal(cli, a.Args, t.project != ""); why != "" {
		return refuse(why)
	}
	bin := c.binary(ctx, t.d)
	if bin.state() != "ok" {
		return refuse(bin.row().Problem())
	}
	var token string
	if cli.TokenEnv != "" {
		var err error
		if token, err = c.o.Accounts.Token(ctx, t.record.Account); err != nil {
			return refuse("The home machine has no token for " + name + ". Run oversire vendor account add " + t.record.Account.Provider + " --replace.")
		}
	}
	remote := call.Who.Machine != c.o.Machine
	var dir string
	// A folder of another machine means nothing here.
	if !remote && a.Cwd != "" {
		if info, err := os.Stat(a.Cwd); !filepath.IsAbs(a.Cwd) || err != nil || !info.IsDir() {
			return refuse("The working folder " + a.Cwd + " does not exist.")
		}
		dir = a.Cwd
	}
	cmd := proc.Cmd{Exe: bin.path, Args: a.Args, Env: envList(runEnv(cli, t.record, t.project, token, c.o.Environ)),
		Dir: dir, MaxStdout: maxStdout, MaxStderr: maxStderr}

	gate := c.gate(name)
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return action.Answer{}, ctx.Err()
	}
	// The select takes any ready case: a caller that left does not start a command.
	if err := ctx.Err(); err != nil {
		<-gate
		return action.Answer{}, err
	}
	type end struct {
		answer action.Answer
		err    error
	}
	done := make(chan end, 1)
	// A command that started goes on to its end: a write is not cut, and its row is written.
	go func() {
		defer func() { <-gate }()
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runWait)
		defer cancel()
		exit, err := c.o.Run.Exec(runCtx, cmd)
		if err != nil {
			done <- end{err: errors.New(redact("OverSire could not start "+cli.Binary+": "+err.Error(), token))}
			return
		}
		out := wire.VendorRunOutput{Vendor: cli.Binary, Account: name, Exit: exit.Code,
			Stdout: clean(exit.Stdout, exit.Truncated, token), Stderr: clean(exit.Stderr, exit.Truncated, token),
			Truncated: exit.Truncated, TimedOut: exit.TimedOut, Ms: exit.Took.Milliseconds()}
		c.recordRun(call.Who, out, summaryWords(a.Args), t.project)
		e := end{answer: action.Answer{Summary: fmt.Sprintf("%s exit %d.", cli.Binary, out.Exit), Data: out}}
		if out.TimedOut {
			e.err = fmt.Errorf("%s did not end in %d s. OverSire stopped it. A change can be made already.", cli.Binary, int(runWait.Seconds()))
		}
		done <- e
	}()
	select {
	case e := <-done:
		return e.answer, e.err
	case <-ctx.Done():
		return action.Answer{}, ctx.Err()
	}
}

// draft is a row with the actor and the channel of the call.
func (c *Calls) draft(who server.Who) wire.EventDraft {
	return wire.EventDraft{At: c.o.Now(), Machine: c.o.Machine, ActorType: who.Type, Actor: who.Name, Via: who.Via}
}

func (c *Calls) add(d wire.EventDraft, payload map[string]any) {
	d.Payload, _ = json.Marshal(payload) // strings, numbers and booleans always marshal
	c.o.Rows.AddFor(wire.DaemonSession{}, d)
}

// recordRun writes one vendor.call row. It has the command words, never the args.
func (c *Calls) recordRun(who server.Who, out wire.VendorRunOutput, words []string, project string) {
	d := c.draft(who)
	d.ID, d.Kind, d.Project = "vendor:"+c.o.Machine+":"+wire.RandomHex(8), wire.KindVendorCall, strings.ToLower(project)
	d.Summary = fmt.Sprintf("%s, exit %d", strings.Join(append([]string{out.Vendor}, words...), " "), out.Exit)
	payload := map[string]any{"vendor": out.Vendor, "account": out.Account, "command": strings.Join(words, " "),
		"exit": out.Exit, "ms": out.Ms}
	if out.Truncated {
		payload["truncated"] = true
	}
	if out.TimedOut {
		payload["timedOut"] = true
	}
	c.add(d, payload)
}

// recordChange writes one vendor.installed or vendor.removed row. sha is the digest of an installed archive.
func (c *Calls) recordChange(who server.Who, ch wire.VendorChange, sha string) {
	d := c.draft(who)
	d.ID = "vendor-" + ch.Action + ":" + c.o.Machine + ":" + wire.RandomHex(8)
	d.Kind, d.Summary = wire.KindVendorInstalled, "Installed "+ch.Binary+" "+ch.Version
	payload := map[string]any{"vendor": ch.Vendor, "binary": ch.Binary, "version": ch.Version}
	switch ch.Action {
	case "removed":
		d.Kind, d.Summary = wire.KindVendorRemoved, "Removed "+ch.Binary+" "+ch.Version
	default:
		if ch.Action == "updated" {
			d.Summary = "Updated " + ch.Binary + " from " + ch.Previous + " to " + ch.Version
			payload["previous"] = ch.Previous
		}
		payload["release"], payload["sha256"] = ch.Release, sha
	}
	c.add(d, payload)
}

// change runs vendor.install and vendor.remove.
func (c *Calls) change(ctx context.Context, call action.Call, remove bool) (action.Answer, error) {
	refuse := func(why string) (action.Answer, error) { return action.Answer{}, action.NotAllowed("%s", why) }
	var args wire.VendorActionArgs
	if call.Decode(&args) != nil || args.Vendor == "" {
		return refuse("Give one vendor id, for example plane.")
	}
	d, why := c.vendor(args.Vendor)
	if why != "" {
		return refuse(why)
	}
	cli := d.CLI
	switch release := cli.Release; {
	case release == nil:
		return refuse("OverSire does not install " + cli.Binary + ".")
	case release.Homebrew != "" && remove:
		f := release.Homebrew
		return refuse("OverSire does not install " + f + ". Remove it with Homebrew: `brew uninstall " + f + "`.")
	case release.Homebrew != "":
		f := release.Homebrew
		return refuse("OverSire does not install " + f + ". Install it with Homebrew: `brew install " + f + "`. " + f + " keeps its own login.")
	}

	kind, work := "installing", func(ctx context.Context) (wire.VendorChange, error) { return c.install(ctx, call.Who, d) }
	var wait <-chan time.Time // nil: a remove has no own limit
	if remove {
		kind, work = "removing", func(context.Context) (wire.VendorChange, error) { return c.remove(call.Who, d) }
	} else {
		wait = time.After(installWait)
	}
	j, busy := c.o.Install.start(ctx, d.ID, cli.Binary, kind, work)
	if busy != "" {
		return refuse(busy)
	}
	select {
	case <-j.done:
	case <-wait:
		return action.Answer{}, errors.New("The install of " + cli.Binary + " goes on. Run `oversire vendor ls` in one minute.")
	case <-ctx.Done():
		return action.Answer{}, ctx.Err()
	}
	if j.err != nil {
		return action.Answer{}, j.err
	}
	ch := j.change
	var summary string
	switch {
	case ch.Action == "updated":
		summary = "Updated " + ch.Binary + " from " + ch.Previous + " to " + ch.Version + "."
	case ch.Action == "installed":
		dir := filepath.Dir(ch.Path)
		if home := c.o.Environ("HOME"); home != "" {
			if rest, ok := strings.CutPrefix(dir, home+string(filepath.Separator)); ok {
				dir = "~/" + rest
			}
		}
		summary = "Installed " + ch.Binary + " " + ch.Version + " in " + dir + "."
	case ch.Action == "removed":
		summary = "Removed the OverSire copy of " + ch.Binary + " " + ch.Version + "."
		if now := c.binary(ctx, d); now.state() == "ok" {
			summary += " OverSire now uses " + strings.TrimSpace(now.path+" "+now.version.String()) + "."
		} else {
			summary += " `vendor run` refuses " + d.ID + " until you install it again."
		}
	case remove:
		summary = "OverSire has no copy of " + ch.Binary + ". Nothing to remove."
	default:
		summary = ch.Binary + " " + ch.Version + " is installed. It is the newest version."
	}
	return action.Answer{Summary: summary, Data: ch}, nil
}

// install is the work of one install job.
func (c *Calls) install(ctx context.Context, who server.Who, d provider.Descriptor) (wire.VendorChange, error) {
	in, cli := c.o.Install, d.CLI
	o, err := in.offer(ctx, cli)
	if err != nil {
		return wire.VendorChange{}, err
	}
	ch := wire.VendorChange{Vendor: d.ID, Binary: cli.Binary, Action: "installed", Version: o.version.String(), Release: o.source}
	if own := in.own(d.ID, cli.Binary); own != "" {
		switch previous := c.probes.version(ctx, own, cli); {
		case previous == nil:
		case previous.compare(o.version) == 0:
			ch.Action, ch.Path = "unchanged", own
			return ch, nil
		default:
			ch.Action, ch.Previous = "updated", previous.String()
		}
	}
	if ch.Path, err = in.install(ctx, d.ID, cli, o); err != nil {
		return wire.VendorChange{}, err
	}
	c.recordChange(who, ch, o.sha256)
	return ch, nil
}

// remove is the work of one remove job.
func (c *Calls) remove(who server.Who, d provider.Descriptor) (wire.VendorChange, error) {
	ch := wire.VendorChange{Vendor: d.ID, Binary: d.CLI.Binary, Action: "unchanged"}
	if c.o.Install.own(d.ID, d.CLI.Binary) == "" {
		return ch, nil
	}
	gone, err := c.o.Install.remove(d.ID)
	if err != nil {
		return wire.VendorChange{}, err
	}
	ch.Action, ch.Version = "removed", gone.String()
	c.recordChange(who, ch, "")
	return ch, nil
}
