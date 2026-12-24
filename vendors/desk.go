package vendors

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// DeskOptions are the parts that Desk uses. All are necessary.
type DeskOptions struct {
	Accounts  *Accounts
	Providers *provider.Registry
	Env       provider.Env
	AppHere   func() bool // this machine has an app
	Rows      Rows
	Machine   string
	Now       func() time.Time
	Log       *slog.Logger
	// OnCheck gets the account of a check that passed. It can be nil.
	OnCheck func(id wire.AccountID)
	// Live gives the state of the live feed of an account, for the list. It can be nil.
	Live func(id wire.AccountID) string
}

// Desk answers the vendor account app calls in the daemon (appcall.LocalCaller) and makes the adapters of the
// saved accounts. A token goes only to the secret store: no result, row or log line holds one.
type Desk struct {
	o DeskOptions

	mu     sync.Mutex
	checks map[wire.AccountID]lastCheck
	made   map[wire.AccountID]adapter
}

type lastCheck struct{ state, user, problem string }

// adapter is one made adapter, with the data that it has.
type adapter struct {
	values map[string]string
	token  string
	p      provider.Provider
}

func NewDesk(o DeskOptions) *Desk {
	return &Desk{o: o, checks: map[wire.AccountID]lastCheck{}, made: map[wire.AccountID]adapter{}}
}

// Take answers a vendor account call, as Calls.Take.
func (d *Desk) Take(ctx context.Context, call wire.AppCall) (wire.AppCallResult, bool, error) {
	read := call.Action == "vendorAccount.list" || call.Action == "vendorAccount.check"
	if !read && call.Action != "vendorAccount.add" && call.Action != "vendorAccount.remove" {
		return wire.AppCallResult{}, false, nil
	}
	a := d.o.Accounts
	// Not home: the relay sends the call to home. Not current: the app has the newer list.
	if !a.o.Home() || read && !a.Current() {
		return wire.AppCallResult{}, false, nil
	}
	if !read {
		switch {
		case call.Agent != "":
			return refused(call, "An agent cannot run "+call.Action+". Ask the user to run it."), true, nil
		case call.Client != nil && call.Client.Machine != d.o.Machine:
			return refused(call, call.Action+" runs only from a CLI on "+d.o.Machine+"."), true, nil
		case d.o.AppHere() && (call.Action == "vendorAccount.add" || d.appOwns(accountArg(call))):
			// The app changes the account. The copy is not current until its next list.
			a.Expect()
			return wire.AppCallResult{}, false, nil
		}
	}
	var res wire.AppCallResult
	switch call.Action {
	case "vendorAccount.list":
		res = d.list(call)
	case "vendorAccount.check":
		res = d.check(ctx, call)
	case "vendorAccount.add":
		res = d.add(ctx, call)
	default:
		res = d.remove(ctx, call)
	}
	if err := ctx.Err(); err != nil && res.Status != wire.AppCallOK {
		d.o.Log.Warn("vendors: no result", "id", call.ID, "action", call.Action, "err", err)
		return wire.AppCallResult{}, true, err
	}
	d.o.Log.Info("vendors: call", "id", call.ID, "action", call.Action, "status", res.Status)
	return res, true, nil
}

// Provider gives the adapter of a saved account. It is the same instance until the values or the token change.
func (d *Desk) Provider(ctx context.Context, id wire.AccountID) (provider.Provider, error) {
	records := d.o.Accounts.List()
	i := slices.IndexFunc(records, func(r Record) bool { return r.Account == id })
	desc, _ := d.o.Providers.Descriptor(id.Provider)
	// gh keeps the login of the GitHub vendors, so they need no saved account: a home with no app has none.
	gh := slices.Contains(desc.Auth, "cli:gh")
	values := map[string]string{"owner": id.ID}
	switch {
	case i >= 0:
		values = records[i].Values
	case !gh:
		return nil, fmt.Errorf("OverSire has no account %s.", Record{Account: id}.Name())
	}
	token, err := d.o.Accounts.Token(ctx, id)
	if err != nil && !gh {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if m, ok := d.made[id]; ok && m.token == token && maps.Equal(m.values, values) {
		return m.p, nil
	}
	p, err := d.o.Providers.Make(provider.Account{ID: id, Values: maps.Clone(values), Token: token}, d.o.Env)
	if err != nil {
		return nil, err
	}
	d.made[id] = adapter{values: values, token: token, p: p}
	return p, nil
}

// Accounts gives the accounts that Provider can make: the saved ones, and each gh vendor with no saved account.
func (d *Desk) Accounts() []wire.AccountID {
	var out []wire.AccountID
	for _, r := range d.o.Accounts.List() {
		out = append(out, r.Account)
	}
	for _, layer := range []provider.Layer{provider.LayerCodeHost, provider.LayerCI} {
		for _, desc := range d.o.Providers.Descriptors(layer) {
			if slices.Contains(desc.Auth, "cli:gh") && !slices.ContainsFunc(out, func(id wire.AccountID) bool { return id.Provider == desc.ID }) {
				out = append(out, wire.AccountID{Provider: desc.ID})
			}
		}
	}
	return out
}

// Name gives the name of a vendor, for example Big Timer, else its id.
func (d *Desk) Name(vendor string) string {
	desc, _ := d.o.Providers.Descriptor(vendor)
	return cmp.Or(desc.Name, vendor)
}

// Layer gives the layer of the vendor of an account.
func (d *Desk) Layer(id wire.AccountID) provider.Layer {
	desc, _ := d.o.Providers.Descriptor(id.Provider)
	return desc.Layer
}

// State gives the last check of an account: notChecked, ok or failed.
func (d *Desk) State(id wire.AccountID) (state, user, problem string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.checks[id]
	if !ok {
		return "notChecked", "", ""
	}
	return c.state, c.user, c.problem
}

func (d *Desk) keep(id wire.AccountID, c lastCheck) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.checks[id] = c
}

func accountArg(call wire.AppCall) string {
	var args struct {
		Account string `json:"account"`
	}
	_ = json.Unmarshal(call.Args, &args) // bad args give an empty name, which names no account
	return args.Account
}

// appOwns tells that the app removes this name. An account that the daemon does not know can be one of the app.
func (d *Desk) appOwns(name string) bool {
	found := matching(d.o.Accounts.List(), name)
	return len(found) == 0 || slices.ContainsFunc(found, func(r Record) bool { return r.Origin == FromApp })
}

// one finds the account of a name. why is the refusal.
func (d *Desk) one(name string) (r Record, why string) {
	found := matching(d.o.Accounts.List(), name)
	switch len(found) {
	case 0:
		return r, "OverSire has no account " + name + ". Run oversire vendor account ls."
	case 1:
		return found[0], ""
	}
	names := make([]string, len(found))
	for i, f := range found {
		names[i] = f.Name()
	}
	return r, found[0].Account.ID + " is " + strings.Join(names, " or ") + ". Give <provider>:<id>."
}

func (d *Desk) row(r Record) wire.VendorAccountRow {
	desc, ok := d.o.Providers.Descriptor(r.Account.Provider)
	if !ok {
		desc.Name = r.Account.Provider
	}
	values := maps.Clone(r.Values)
	if values == nil {
		values = map[string]string{}
	}
	hasSecret := false
	for _, f := range desc.Fields {
		if f.Kind == provider.FieldSecret {
			hasSecret = true
			delete(values, f.Key)
		}
	}
	gh := slices.Contains(desc.Auth, "cli:gh")
	secret := "set"
	switch {
	case gh && !r.HasToken:
		secret = "gh"
	case hasSecret && !r.HasToken:
		secret = "missing"
	}
	projects := []string{}
	links, _ := d.o.Accounts.Projects()
	for _, l := range links {
		if l.Account == r.Account {
			projects = append(projects, l.Identifier)
		}
	}
	slices.Sort(projects)
	state, user, problem := d.State(r.Account)
	live := ""
	if d.o.Live != nil {
		live = d.o.Live(r.Account)
	}
	return wire.VendorAccountRow{Live: live, ID: r.Name(), Provider: r.Account.Provider, DisplayName: desc.Name, Layer: string(desc.Layer),
		Values: values, Auth: append([]string{}, desc.Auth...), Secret: secret, State: state, User: user, Error: problem, Projects: projects}
}

func (d *Desk) list(call wire.AppCall) wire.AppCallResult {
	rows := []wire.VendorAccountRow{}
	for _, r := range d.o.Accounts.List() {
		rows = append(rows, d.row(r))
	}
	plural := "s"
	if len(rows) == 1 {
		plural = ""
	}
	return result(call, wire.AppCallOK, fmt.Sprintf("%d vendor account%s.", len(rows), plural), rows)
}

// reason is the text of an adapter error, with no period: the caller adds one.
func reason(err error) string { return strings.TrimSuffix(err.Error(), ".") }

func connected(user string) string {
	if user == "" {
		return ""
	}
	return ". Connected as " + user
}

func (d *Desk) check(ctx context.Context, call wire.AppCall) wire.AppCallResult {
	name := accountArg(call)
	r, why := d.one(name)
	if why != "" {
		return refused(call, why)
	}
	var p provider.Provider
	var err error
	if r.Account.Provider == "github-actions" {
		// Both use the one login of gh.
		p, err = d.o.Providers.Make(provider.Account{ID: wire.AccountID{Provider: "github", ID: r.Account.ID}, Values: r.Values}, d.o.Env)
	} else {
		p, err = d.Provider(ctx, r.Account)
	}
	var who provider.Identity
	if err == nil {
		who, err = p.Probe(provider.WithUser(ctx))
	}
	if ctx.Err() != nil {
		return failed(call, ctx.Err().Error())
	}
	if err != nil {
		d.keep(r.Account, lastCheck{state: "failed", problem: err.Error()})
		return failed(call, "Account "+name+" failed: "+reason(err)+".")
	}
	d.keep(r.Account, lastCheck{state: "ok", user: who.Person.Name})
	if d.o.OnCheck != nil {
		d.o.OnCheck(r.Account)
	}
	return result(call, wire.AppCallOK, "Account "+r.Name()+" is ok"+connected(who.Person.Name)+".", d.row(r))
}

// trackers gives the vendors that add takes.
func (d *Desk) trackers() string {
	var ids []string
	for _, desc := range d.o.Providers.Descriptors(provider.LayerTracker) {
		ids = append(ids, desc.ID)
	}
	if n := len(ids); n > 1 {
		return strings.Join(ids[:n-1], ", ") + " or " + ids[n-1]
	}
	return strings.Join(ids, "")
}

func repoVendor(id string) bool { return id == "github" || id == "github-actions" }

func repoRefusal(name string) string {
	return name + " accounts follow the repo picker. Add or remove them in Settings › Accounts and sync."
}

// add checks the form, tests the token with a trial adapter and saves. A failed check saves nothing.
func (d *Desk) add(ctx context.Context, call wire.AppCall) wire.AppCallResult {
	var args wire.VendorAccountAddArgs
	if json.Unmarshal(call.Args, &args) != nil {
		// Not the decode error: it can hold a part of the body.
		return refused(call, "The args of vendorAccount.add are not valid.")
	}
	vendor := strings.ToLower(strings.TrimSpace(args.Provider))
	if vendor == "" {
		return refused(call, "Give the provider, for example plane.")
	}
	desc, ok := d.o.Providers.Descriptor(vendor)
	switch {
	case ok && repoVendor(desc.ID):
		return refused(call, repoRefusal(desc.Name))
	case !ok || desc.Layer != provider.LayerTracker:
		return refused(call, "OverSire has no provider "+vendor+". Give "+d.trackers()+".")
	}
	var plain []string
	for _, f := range desc.Fields {
		if f.Kind != provider.FieldSecret {
			plain = append(plain, f.Key)
		}
	}
	values := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(args.Values)) {
		if !slices.Contains(plain, k) {
			return refused(call, "The provider has no field "+k+". Give "+strings.Join(plain, ", ")+".")
		}
		values[k] = strings.TrimSpace(args.Values[k])
	}
	token := strings.TrimSpace(args.Token)
	var missing []string
	for _, f := range desc.Fields {
		v := values[f.Key]
		if f.Kind == provider.FieldSecret {
			v = token
		}
		if !f.Optional && v == "" {
			missing = append(missing, f.Label)
		}
	}
	if len(missing) > 0 {
		return refused(call, "Fill in "+strings.Join(missing, ", ")+".")
	}
	for _, f := range desc.Fields {
		v := values[f.Key]
		if f.Kind != provider.FieldURL || v == "" {
			continue
		}
		if !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			return refused(call, f.Label+" must start with https:// or http://")
		}
		values[f.Key] = strings.TrimSuffix(v, "/")
	}
	maps.DeleteFunc(values, func(_, v string) bool { return v == "" })

	unsaved := func(err error) wire.AppCallResult { return failed(call, reason(err)+". Nothing was saved.") }
	// Not Registry.Make: it refuses an adapter whose id is not the id of the account, and the adapter gives the id.
	trial, err := desc.Make(provider.Account{ID: wire.AccountID{Provider: desc.ID, ID: "new"}, Values: maps.Clone(values), Token: token}, d.o.Env)
	if err != nil {
		return unsaved(err)
	}
	id := trial.Account()
	name := Record{Account: id}.Name()
	records := d.o.Accounts.List()
	i := slices.IndexFunc(records, func(r Record) bool { return r.Account == id })
	switch {
	case args.Replace && i < 0:
		return refused(call, "OverSire has no account "+name+". Run oversire vendor account ls.")
	case !args.Replace && i >= 0:
		return refused(call, "OverSire has the account "+name+" already. To change it, run oversire vendor account add with --replace.")
	}
	who, err := trial.Probe(provider.WithUser(ctx))
	if err != nil {
		return unsaved(err)
	}
	// A save that started goes on to its end.
	if err := d.o.Accounts.Save(context.WithoutCancel(ctx), id, values, token); err != nil {
		return failed(call, err.Error())
	}
	d.keep(id, lastCheck{state: "ok", user: who.Person.Name})

	action, done := "created", "added"
	var old map[string]string
	if i >= 0 {
		action, old = "saved", records[i].Values
	}
	if args.Replace {
		done = "saved"
	}
	var fields []string
	for k, v := range values {
		if old[k] != v {
			fields = append(fields, k)
		}
	}
	slices.Sort(fields)
	payload := map[string]any{"scope": "vendor", "account": name, "provider": desc.ID, "action": action, "secret": true}
	if len(fields) > 0 {
		payload["fields"] = fields
	}
	d.record(call, wire.KindAccountChanged, "Vendor account "+name+" "+action, payload)
	saved := Record{Account: id, Values: values, Origin: FromDaemon, HasToken: true}
	return result(call, wire.AppCallOK, "Account "+name+" "+done+connected(who.Person.Name)+".", d.row(saved))
}

func (d *Desk) remove(ctx context.Context, call wire.AppCall) wire.AppCallResult {
	name := accountArg(call)
	r, why := d.one(name)
	if why != "" {
		return refused(call, why)
	}
	row := d.row(r)
	if repoVendor(r.Account.Provider) {
		return refused(call, repoRefusal(row.DisplayName))
	}
	gone, err := d.o.Accounts.Remove(context.WithoutCancel(ctx), r.Account)
	if err != nil {
		return failed(call, err.Error())
	}
	if !gone {
		return refused(call, "OverSire has no account "+name+". Run oversire vendor account ls.")
	}
	d.mu.Lock()
	delete(d.checks, r.Account)
	delete(d.made, r.Account)
	d.mu.Unlock()
	d.record(call, wire.KindAccountRemoved, "Vendor account "+row.ID+" removed",
		map[string]any{"scope": "vendor", "account": row.ID, "provider": r.Account.Provider})
	return result(call, wire.AppCallOK, "Account "+row.ID+" removed.", row)
}

// record writes one row of a change. The actor is the person of the CLI.
func (d *Desk) record(call wire.AppCall, kind, summary string, payload map[string]any) {
	b, _ := json.Marshal(payload) // strings and booleans always marshal
	d.o.Rows.AddFor(wire.DaemonSession{}, wire.EventDraft{ID: "account:" + d.o.Machine + ":" + call.ID, Kind: kind,
		At: d.o.Now(), Machine: d.o.Machine, ActorType: wire.ActorHuman, Via: "cli", Summary: summary, Payload: b})
}
