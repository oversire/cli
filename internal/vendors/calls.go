package vendors

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
)

// The limits of one vendor command.
const (
	runWait   = 45 * time.Second
	maxStdout = 1 << 20
	maxStderr = 64 << 10
	// installWait is under the 60 s of a call. A longer install goes on.
	installWait = 50 * time.Second
)

// Runner is proc.Local.
type Runner interface {
	Exec(ctx context.Context, c proc.Cmd) (proc.Exit, error)
}

// Rows writes the event rows (capture.Writer).
type Rows interface {
	Add(ctx context.Context, d event.Draft)
}

// CallsOptions are the parts that Calls uses. All are necessary.
type CallsOptions struct {
	Accounts  *Accounts
	Providers *Registry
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

// cliOf gives the descriptor of a vendor that has a CLI.
func (c *Calls) cliOf(vendor string) (Descriptor, bool) {
	d, ok := c.o.Providers.Descriptor(vendor)
	return d, ok && d.CLI != nil
}

// vendor finds a vendor with a CLI, with no case difference.
func (c *Calls) vendor(name string) (Descriptor, error) {
	var known []string
	for _, l := range layers() {
		for _, d := range c.o.Providers.Descriptors(l) {
			if d.CLI == nil {
				continue
			}
			if strings.EqualFold(d.ID, name) {
				return d, nil
			}
			known = append(known, d.ID)
		}
	}
	slices.Sort(known)
	why := "OverSire has no vendor " + name + "."
	if n := len(known); n > 1 {
		why += " Give " + strings.Join(known[:n-1], ", ") + " or " + known[n-1] + "."
	} else if n == 1 {
		why += " Give " + known[0] + "."
	}
	return Descriptor{}, app.Refuse(app.NotFound, "%s", why)
}

// binary is the copy that vendor.run runs.
func (c *Calls) binary(ctx context.Context, d Descriptor) binary {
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
	for _, l := range c.o.Accounts.Projects() {
		if l.Account.Provider == vendor {
			projects = append(projects, l.Identifier)
		}
	}
	slices.Sort(projects)
	return accounts, projects
}

// List gives the vendor CLIs of the vendors with an account. The rows also go out with the error of ctx.
func (c *Calls) List(ctx context.Context) ([]VendorCLIRow, error) {
	vendors := map[string]bool{}
	for _, r := range c.o.Accounts.List() {
		vendors[r.Account.Provider] = true
	}
	rows := []VendorCLIRow{}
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
	return rows, ctx.Err()
}

// Skill gives the text that tells how to use a vendor CLI, and its summary. A read: it writes no row. out is nil
// when OverSire has no such vendor, else it also goes out with the error of ctx.
func (c *Calls) Skill(ctx context.Context, vendor string) (out *VendorSkillOutput, summary string, err error) {
	d, err := c.vendor(vendor)
	if err != nil {
		return nil, "", err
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
	page := p.output()
	return &page, p.summary(), ctx.Err()
}

// target is the account of one vendor.run.
type target struct {
	record  Record
	d       Descriptor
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

// noCLI is the refusal of an account whose vendor has no CLI.
func (c *Calls) noCLI(vendor string) error {
	if d, ok := c.o.Providers.Descriptor(vendor); ok {
		if d.Builtin() {
			return app.Refuse(app.Invalid, "%s keeps these items itself and has no vendor CLI. Use the oversire item commands.", d.Name)
		}
		vendor = d.Name
	}
	return app.Refuse(app.Invalid, "%s has no vendor CLI in OverSire.", vendor)
}

// byProject finds the account of the project identifier, and the identifier as the plan has it.
func (c *Calls) byProject(records []Record, project string) (Record, string, error) {
	links := c.o.Accounts.Projects()
	i := slices.IndexFunc(links, func(l VendorProjectLink) bool { return strings.EqualFold(l.Identifier, project) })
	if i < 0 {
		return Record{}, "", app.Refuse(app.NotFound, "OverSire has no loaded project %s.", project)
	}
	n := slices.IndexFunc(records, func(r Record) bool { return r.Account == links[i].Account })
	if n < 0 {
		return Record{}, "", app.Refuse(app.NotFound, "OverSire has no account %s.", Record{Account: links[i].Account}.Name())
	}
	return records[n], links[i].Identifier, nil
}

// byAccount finds the one account of name that has a vendor CLI.
func (c *Calls) byAccount(records []Record, name string) (Record, error) {
	found := matching(records, name)
	var withCLI []Record
	for _, r := range found {
		if _, ok := c.cliOf(r.Account.Provider); ok {
			withCLI = append(withCLI, r)
		}
	}
	switch {
	case len(found) == 0:
		return Record{}, app.Refuse(app.NotFound, "OverSire has no account %s.", name)
	case len(withCLI) == 0:
		return Record{}, c.noCLI(found[0].Account.Provider)
	case len(withCLI) > 1:
		names := make([]string, len(withCLI))
		for i, r := range withCLI {
			names[i] = r.Name()
		}
		return Record{}, app.Refuse(app.Conflict, "%s is %s. Give --account <provider>:<id>.",
			withCLI[0].Account.ID, strings.Join(names, " or "))
	}
	return withCLI[0], nil
}

// resolve finds the account of the args.
func (c *Calls) resolve(a VendorRunArgs) (t target, err error) {
	records := c.o.Accounts.List()
	switch {
	case a.Project == "" && a.Account == "":
		return t, app.Refuse(app.Invalid, "Give --project or --account. Run oversire vendor ls.")
	case a.Project != "" && a.Account != "":
		return t, app.Refuse(app.Invalid, "Give --project or --account, not both.")
	case a.Project != "":
		t.record, t.project, err = c.byProject(records, a.Project)
	default:
		t.record, err = c.byAccount(records, a.Account)
	}
	if err != nil {
		return t, err
	}
	d, ok := c.cliOf(t.record.Account.Provider)
	if !ok {
		return t, c.noCLI(t.record.Account.Provider)
	}
	t.d = d
	return t, nil
}

func (c *Calls) gate(account string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gates[account] == nil {
		c.gates[account] = make(chan struct{}, 1)
	}
	return c.gates[account]
}

// vendorCommand is one command of vendor.run that is ready to start.
type vendorCommand struct {
	cmd                             proc.Cmd
	account, binary, token, project string
}

// command checks the args of one run and makes its command.
func (c *Calls) command(ctx context.Context, who event.Actor, a VendorRunArgs) (none vendorCommand, err error) {
	t, err := c.resolve(a)
	if err != nil {
		return none, err
	}
	cli, name := t.d.CLI, t.record.Name()
	if why := refusal(cli, a.Args, t.project != ""); why != "" {
		return none, app.Refuse(app.Invalid, "%s", why)
	}
	bin := c.binary(ctx, t.d)
	if bin.state() != "ok" {
		return none, app.Refuse(app.Unavailable, "%s", bin.row().Problem())
	}
	var token string
	if cli.TokenEnv != "" {
		if token, err = c.o.Accounts.Token(ctx, t.record.Account); err != nil {
			return none, app.Refuse(app.Unavailable, "The home machine has no token for %s. Run oversire vendor account add %s --replace.",
				name, t.record.Account.Provider)
		}
	}
	var dir string
	// A folder of another machine means nothing here.
	if who.Machine == c.o.Machine && a.Cwd != "" {
		if info, err := os.Stat(a.Cwd); !filepath.IsAbs(a.Cwd) || err != nil || !info.IsDir() {
			return none, app.Refuse(app.Invalid, "The working folder %s does not exist.", a.Cwd)
		}
		dir = a.Cwd
	}
	cmd := proc.Cmd{Exe: bin.path, Args: a.Args, Env: envList(runEnv(cli, t.record, t.project, token, c.o.Environ)),
		Dir: dir, MaxStdout: maxStdout, MaxStderr: maxStderr}
	return vendorCommand{cmd: cmd, account: name, binary: cli.Binary, token: token, project: t.project}, nil
}

// Run runs one vendor command with the token of its account. out is nil when no command ended. A command that did
// not end in time gives out and an error.
func (c *Calls) Run(ctx context.Context, who event.Actor, a VendorRunArgs) (*VendorRunOutput, error) {
	v, err := c.command(ctx, who, a)
	if err != nil {
		return nil, err
	}
	gate := c.gate(v.account)
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// The select takes any ready case: a caller that left does not start a command.
	if err := ctx.Err(); err != nil {
		<-gate
		return nil, err
	}
	type end struct {
		out *VendorRunOutput
		err error
	}
	done := make(chan end, 1)
	// A command that started goes on to its end: a write is not cut, and its row is written.
	go func() {
		defer func() { <-gate }()
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runWait)
		defer cancel()
		out, err := c.execute(runCtx, who, v)
		done <- end{out, err}
	}()
	select {
	case e := <-done:
		return e.out, e.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// execute runs the command and writes its row.
func (c *Calls) execute(ctx context.Context, who event.Actor, v vendorCommand) (*VendorRunOutput, error) {
	exit, err := c.o.Run.Exec(ctx, v.cmd)
	if err != nil {
		return nil, errors.New(redact("OverSire could not start "+v.binary+": "+err.Error(), v.token)) //nolint:staticcheck // a person reads the text
	}
	out := &VendorRunOutput{Vendor: v.binary, Account: v.account, Exit: exit.Code,
		Stdout: clean(exit.Stdout, exit.Truncated, v.token), Stderr: clean(exit.Stderr, exit.Truncated, v.token),
		Truncated: exit.Truncated, TimedOut: exit.TimedOut, Ms: exit.Took.Milliseconds()}
	c.recordRun(ctx, who, *out, summaryWords(v.cmd.Args), v.project)
	if out.TimedOut {
		return out, fmt.Errorf("%s did not end in %d s. OverSire stopped it. A change can be made already.", v.binary, int(runWait.Seconds())) //nolint:staticcheck // a person reads the text
	}
	return out, nil
}

// draft is a row with the actor and the channel of the call.
func (c *Calls) draft(who event.Actor) event.Draft {
	return event.Draft{At: c.o.Now(), Machine: c.o.Machine, ActorType: who.Type, Actor: who.Name, Via: who.Via}
}

func (c *Calls) add(ctx context.Context, d event.Draft, payload map[string]any) {
	d.Payload, _ = json.Marshal(payload) // strings, numbers and booleans always marshal
	c.o.Rows.Add(ctx, d)
}

// randomHex gives 16 hex digits that make a name different from each other one.
func randomHex() string {
	b := make([]byte, 8)
	rand.Read(b) //nolint:errcheck // crypto/rand.Read never fails
	return hex.EncodeToString(b)
}

// recordRun writes one vendor.call row. It has the command words, never the args.
func (c *Calls) recordRun(ctx context.Context, who event.Actor, out VendorRunOutput, words []string, project string) {
	d := c.draft(who)
	d.ID, d.Kind, d.Project = "vendor:"+c.o.Machine+":"+randomHex(), KindVendorCall, strings.ToLower(project)
	d.Summary = fmt.Sprintf("%s, exit %d", strings.Join(append([]string{out.Vendor}, words...), " "), out.Exit)
	payload := map[string]any{"vendor": out.Vendor, "account": out.Account, "command": strings.Join(words, " "),
		"exit": out.Exit, "ms": out.Ms}
	if out.Truncated {
		payload["truncated"] = true
	}
	if out.TimedOut {
		payload["timedOut"] = true
	}
	c.add(ctx, d, payload)
}

// recordChange writes one vendor.installed or vendor.removed row. sha is the digest of an installed archive.
func (c *Calls) recordChange(ctx context.Context, who event.Actor, ch VendorChange, sha string) {
	d := c.draft(who)
	d.ID = "vendor-" + ch.Action + ":" + c.o.Machine + ":" + randomHex()
	d.Kind, d.Summary = KindVendorInstalled, "Installed "+ch.Binary+" "+ch.Version
	payload := map[string]any{"vendor": ch.Vendor, "binary": ch.Binary, "version": ch.Version}
	switch ch.Action {
	case "removed":
		d.Kind, d.Summary = KindVendorRemoved, "Removed "+ch.Binary+" "+ch.Version
	default:
		if ch.Action == "updated" {
			d.Summary = "Updated " + ch.Binary + " from " + ch.Previous + " to " + ch.Version
			payload["previous"] = ch.Previous
		}
		payload["release"], payload["sha256"] = ch.Release, sha
	}
	c.add(ctx, d, payload)
}

// installable gives the vendor of a CLI that OverSire installs and removes itself.
func (c *Calls) installable(vendor string, remove bool) (Descriptor, error) {
	d, err := c.vendor(vendor)
	if err != nil {
		return d, err
	}
	cli := d.CLI
	switch release := cli.Release; {
	case release == nil:
		return d, app.Refuse(app.Invalid, "OverSire does not install %s.", cli.Binary)
	case release.Homebrew != "" && remove:
		f := release.Homebrew
		return d, app.Refuse(app.Invalid, "OverSire does not install %s. Remove it with Homebrew: `brew uninstall %s`.", f, f)
	case release.Homebrew != "":
		f := release.Homebrew
		return d, app.Refuse(app.Invalid, "OverSire does not install %s. Install it with Homebrew: `brew install %s`. %s keeps its own login.", f, f, f)
	}
	return d, nil
}

// Change installs the newest checked CLI of vendor, or removes the OverSire copy. summary tells what it did.
func (c *Calls) Change(ctx context.Context, who event.Actor, vendor string, remove bool) (ch VendorChange, summary string, err error) {
	d, err := c.installable(vendor, remove)
	if err != nil {
		return ch, "", err
	}
	cli := d.CLI
	kind, work := "installing", func(ctx context.Context) (VendorChange, error) { return c.install(ctx, who, d) }
	var wait <-chan time.Time // nil: a remove has no own limit
	if remove {
		kind, work = "removing", func(ctx context.Context) (VendorChange, error) { return c.remove(ctx, who, d) }
	} else {
		wait = time.After(installWait)
	}
	j, busy := c.o.Install.start(ctx, d.ID, cli.Binary, kind, work)
	if busy != "" {
		return ch, "", app.Refuse(app.Unavailable, "%s", busy)
	}
	select {
	case <-j.done:
	case <-wait:
		return ch, "", errors.New("The install of " + cli.Binary + " goes on. Run `oversire vendor ls` in one minute.") //nolint:staticcheck // a person reads the text
	case <-ctx.Done():
		return ch, "", ctx.Err()
	}
	if j.err != nil {
		return ch, "", j.err
	}
	return j.change, c.changeSummary(ctx, d, j.change, remove), nil
}

func (c *Calls) changeSummary(ctx context.Context, d Descriptor, ch VendorChange, remove bool) string {
	switch {
	case ch.Action == "updated":
		return "Updated " + ch.Binary + " from " + ch.Previous + " to " + ch.Version + "."
	case ch.Action == "installed":
		dir := filepath.Dir(ch.Path)
		if home := c.o.Environ("HOME"); home != "" {
			if rest, ok := strings.CutPrefix(dir, home+string(filepath.Separator)); ok {
				dir = "~/" + rest
			}
		}
		return "Installed " + ch.Binary + " " + ch.Version + " in " + dir + "."
	case ch.Action == "removed":
		summary := "Removed the OverSire copy of " + ch.Binary + " " + ch.Version + "."
		if now := c.binary(ctx, d); now.state() == "ok" {
			return summary + " OverSire now uses " + strings.TrimSpace(now.path+" "+now.version.String()) + "."
		}
		return summary + " `vendor run` refuses " + d.ID + " until you install it again."
	case remove:
		return "OverSire has no copy of " + ch.Binary + ". Nothing to remove."
	}
	return ch.Binary + " " + ch.Version + " is installed. It is the newest version."
}

// install is the work of one install job.
func (c *Calls) install(ctx context.Context, who event.Actor, d Descriptor) (VendorChange, error) {
	in, cli := c.o.Install, d.CLI
	o, err := in.offer(ctx, cli)
	if err != nil {
		return VendorChange{}, err
	}
	ch := VendorChange{Vendor: d.ID, Binary: cli.Binary, Action: "installed", Version: o.version.String(), Release: o.source}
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
		return VendorChange{}, err
	}
	c.recordChange(ctx, who, ch, o.sha256)
	return ch, nil
}

// remove is the work of one remove job.
func (c *Calls) remove(ctx context.Context, who event.Actor, d Descriptor) (VendorChange, error) {
	ch := VendorChange{Vendor: d.ID, Binary: d.CLI.Binary, Action: "unchanged"}
	if c.o.Install.own(d.ID, d.CLI.Binary) == "" {
		return ch, nil
	}
	gone, err := c.o.Install.remove(d.ID)
	if err != nil {
		return VendorChange{}, err
	}
	ch.Action, ch.Version = "removed", gone.String()
	c.recordChange(ctx, who, ch, "")
	return ch, nil
}
