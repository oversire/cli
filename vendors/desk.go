package vendors

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// DeskOptions are the parts that Desk uses. All are necessary.
type DeskOptions struct {
	Accounts  *Accounts
	Providers *provider.Registry
	Env       provider.Env
	Rows      Rows
	Machine   string
	Now       func() time.Time
	Log       *slog.Logger
	// Forget deletes the Plane webhook of a workspace before its token goes (hub.Hooks.Forget).
	Forget func(ctx context.Context, workspace string) error
	// Dropped takes a removed account out of the settings.
	Dropped func(ctx context.Context, who server.Who, id wire.AccountID) error
	// OnCheck gets the account of a check that passed. It can be nil.
	OnCheck func(id wire.AccountID)
	// Live gives the state of the live feed of an account, for the list. It can be nil.
	Live func(id wire.AccountID) string
}

// Desk has the vendor account actions and makes the adapters of the saved accounts. A token goes only to the secret store: no result, row or log line holds one.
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

// Actions gives the vendor account entries of the action table.
func (d *Desk) Actions() []action.Spec {
	account := []action.Arg{{Name: "account", Type: action.String, Required: true, Help: "<provider>:<id> or <id>."}}
	return []action.Spec{
		{ID: "vendor.catalog", Title: "Vendors that OverSire has", Kind: action.Read, Command: "vendor ls", Run: d.catalog,
			Help: "Lists each vendor that OverSire has, with its layer and the fields of an account."},
		{ID: "vendorAccount.list", Title: "List the vendor accounts", Kind: action.Read, Command: "vendor account ls",
			Help: "Lists the vendor accounts of the home machine with the state of each one. No token.", Run: d.list},
		{ID: "vendorAccount.check", Title: "Check a vendor account", Kind: action.Read, Command: "vendor account check", Args: account,
			Help: "Reads the user of an account with its token.", Run: d.check},
		{ID: "vendorAccount.add", Title: "Add a vendor account", Kind: action.Settings, Command: "vendor account add",
			HumanOnly: true, HostOnly: true, Run: d.add,
			Help: "Tests a tracker token and saves the account on the home machine. A person only.",
			Args: []action.Arg{
				{Name: "provider", Type: action.String, Required: true, Help: "plane or bigtimer."},
				{Name: "values", Type: action.Object, Required: true, Help: "The fields that are not secret: workspace and host, or server."},
				{Name: "token", Type: action.String, Secret: true, Help: "The token. A change with no token keeps the stored one."},
				{Name: "replace", Type: action.Bool, Help: "Changes the account that exists."},
				{Name: "replacing", Type: action.String, Help: "<provider>:<id> of the account that a form edits."},
			}},
		{ID: "vendorAccount.remove", Title: "Remove a vendor account", Kind: action.Settings, Command: "vendor account rm", Args: account,
			HumanOnly: true, HostOnly: true, Run: d.remove,
			Help: "Deletes a tracker account and its token from the home machine. A person only."},
	}
}

// layers are the parts of the work that a vendor can give, in the order of the lists.
var layers = []provider.Layer{provider.LayerTracker, provider.LayerCodeHost, provider.LayerCI}

func (d *Desk) catalog(context.Context, action.Call) (action.Answer, error) {
	out := wire.VendorCatalog{Vendors: []wire.VendorKind{}}
	for _, layer := range layers {
		for _, desc := range d.o.Providers.Descriptors(layer) {
			kind := wire.VendorKind{Provider: desc.ID, Layer: string(layer), Name: desc.Name,
				Fields: []wire.VendorField{}, Auth: append([]string{}, desc.Auth...)}
			for _, f := range desc.Fields {
				kind.Fields = append(kind.Fields, wire.VendorField{Key: f.Key, Label: f.Label, Kind: string(f.Kind),
					Choices: f.Choices, Optional: f.Optional, Help: f.Help})
			}
			out.Vendors = append(out.Vendors, kind)
		}
	}
	return action.Answer{Summary: fmt.Sprintf("OverSire has %d vendors.", len(out.Vendors)), Data: out}, nil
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
	if err != nil && !gh && !desc.Builtin() {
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

// Emitted tells that the vendor writes the rows of the kind itself.
func (d *Desk) Emitted(vendor, kind string) bool {
	desc, _ := d.o.Providers.Descriptor(vendor)
	return desc.Emitted(kind)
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

func accountArg(c action.Call) string {
	var args struct {
		Account string `json:"account"`
	}
	_ = c.Decode(&args) // bad args give an empty name, which names no account
	return args.Account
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
	case desc.Builtin():
		secret = "none"
	case gh && !r.HasToken:
		secret = "gh"
	case hasSecret && !r.HasToken:
		secret = "missing"
	}
	projects := []string{}
	for _, l := range d.o.Accounts.Projects() {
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

func (d *Desk) list(context.Context, action.Call) (action.Answer, error) {
	rows := []wire.VendorAccountRow{}
	for _, r := range d.o.Accounts.List() {
		rows = append(rows, d.row(r))
	}
	plural := "s"
	if len(rows) == 1 {
		plural = ""
	}
	return action.Answer{Summary: fmt.Sprintf("%d vendor account%s.", len(rows), plural), Data: rows}, nil
}

// reason is the text of an adapter error, with no period: the caller adds one.
func reason(err error) string { return strings.TrimSuffix(err.Error(), ".") }

func connected(user string) string {
	if user == "" {
		return ""
	}
	return ". Connected as " + user
}

func (d *Desk) check(ctx context.Context, c action.Call) (action.Answer, error) {
	name := accountArg(c)
	r, why := d.one(name)
	if why != "" {
		return action.Answer{}, action.NotAllowed("%s", why)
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
		return action.Answer{}, ctx.Err()
	}
	if err != nil {
		d.keep(r.Account, lastCheck{state: "failed", problem: err.Error()})
		return action.Answer{}, errors.New("Account " + name + " failed: " + reason(err) + ".")
	}
	d.keep(r.Account, lastCheck{state: "ok", user: who.Person.Name})
	if d.o.OnCheck != nil {
		d.o.OnCheck(r.Account)
	}
	return action.Answer{Summary: "Account " + r.Name() + " is ok" + connected(who.Person.Name) + ".", Data: d.row(r)}, nil
}

func builtinRefusal(name string) string {
	return name + " is a part of the daemon. Its account always exists, with no token."
}

// trackers gives the vendors that add takes.
func (d *Desk) trackers() string {
	var ids []string
	for _, desc := range d.o.Providers.Descriptors(provider.LayerTracker) {
		if !desc.Builtin() {
			ids = append(ids, desc.ID)
		}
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

// add checks the form, tests the token with a trial adapter and saves. A failed check saves nothing. A change with
// no token keeps the stored one. A change that gives the account another id removes the old account.
func (d *Desk) add(ctx context.Context, c action.Call) (action.Answer, error) {
	none := action.Answer{}
	var args wire.VendorAccountAddArgs
	if err := c.Decode(&args); err != nil {
		return none, err
	}
	vendor := strings.ToLower(strings.TrimSpace(args.Provider))
	if vendor == "" {
		return none, action.NotAllowed("Give the provider, for example plane.")
	}
	desc, ok := d.o.Providers.Descriptor(vendor)
	switch {
	case ok && repoVendor(desc.ID):
		return none, action.NotAllowed("%s", repoRefusal(desc.Name))
	case desc.Builtin():
		return none, action.NotAllowed("%s", builtinRefusal(desc.Name))
	case !ok || desc.Layer != provider.LayerTracker:
		return none, action.NotAllowed("OverSire has no provider %s. Give %s.", vendor, d.trackers())
	}
	var plain []string
	var secret string // the label of the secret field
	for _, f := range desc.Fields {
		if f.Kind == provider.FieldSecret {
			secret = f.Label
		} else {
			plain = append(plain, f.Key)
		}
	}
	values := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(args.Values)) {
		if !slices.Contains(plain, k) {
			return none, action.NotAllowed("The provider has no field %s. Give %s.", k, strings.Join(plain, ", "))
		}
		values[k] = strings.TrimSpace(args.Values[k])
	}
	token := strings.TrimSpace(args.Token)
	change := args.Replace || args.Replacing != ""
	var missing []string
	for _, f := range desc.Fields {
		v := values[f.Key]
		if f.Kind == provider.FieldSecret {
			if change {
				continue
			}
			v = token
		}
		if !f.Optional && v == "" {
			missing = append(missing, f.Label)
		}
	}
	if len(missing) > 0 {
		return none, action.NotAllowed("Fill in %s.", strings.Join(missing, ", "))
	}
	for _, f := range desc.Fields {
		v := values[f.Key]
		if f.Kind != provider.FieldURL || v == "" {
			continue
		}
		if !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			return none, action.NotAllowed("%s must start with https:// or http://", f.Label)
		}
		values[f.Key] = strings.TrimSuffix(v, "/")
	}
	maps.DeleteFunc(values, func(_, v string) bool { return v == "" })

	unsaved := func(err error) error { return errors.New(reason(err) + ". Nothing was saved.") }
	// Not Registry.Make: it refuses an adapter whose id is not the id of the account, and the adapter gives the id.
	adapter := func(token string) (provider.Provider, error) {
		return desc.Make(provider.Account{ID: wire.AccountID{Provider: desc.ID, ID: "new"}, Values: maps.Clone(values), Token: token}, d.o.Env)
	}
	// The id does not come from the token, and an adapter needs one.
	trial, err := adapter(cmp.Or(token, "-"))
	if err != nil {
		return none, unsaved(err)
	}
	id := trial.Account()
	name := Record{Account: id}.Name()
	records := d.o.Accounts.List()
	i := slices.IndexFunc(records, func(r Record) bool { return r.Account == id })
	var was *Record // the account that the call changes
	switch {
	case args.Replacing != "":
		r, why := d.one(args.Replacing)
		switch {
		case why != "":
			return none, action.NotAllowed("%s", why)
		case r.Account.Provider != desc.ID:
			return none, action.NotAllowed("%s is not an account of %s.", r.Name(), desc.Name)
		}
		was = &r
	case args.Replace:
		if i < 0 {
			return none, action.NotAllowed("OverSire has no account %s. Run oversire vendor account ls.", name)
		}
		was = &records[i]
	}
	if i >= 0 && (was == nil || was.Account != id) {
		return none, action.NotAllowed("OverSire has the account %s already. To change it, run oversire vendor account add with --replace.", name)
	}
	if token == "" {
		// Only a change comes here with no token. An account with no stored token gives "".
		token, _ = d.o.Accounts.Token(ctx, was.Account)
		if token == "" {
			return none, action.NotAllowed("Fill in %s.", secret)
		}
		if trial, err = adapter(token); err != nil {
			return none, unsaved(err)
		}
	}
	who, err := trial.Probe(provider.WithUser(ctx))
	if err != nil {
		return none, unsaved(err)
	}
	// A save that started goes on to its end.
	ctx = context.WithoutCancel(ctx)
	if err := d.o.Accounts.Save(ctx, id, values, token); err != nil {
		return none, err
	}
	d.keep(id, lastCheck{state: "ok", user: who.Person.Name})

	verb, done := "created", "added"
	var old map[string]string
	if i >= 0 {
		verb, old = "saved", records[i].Values
	}
	if change {
		done = "saved"
	}
	var fields []string
	for k, v := range values {
		if old[k] != v {
			fields = append(fields, k)
		}
	}
	slices.Sort(fields)
	payload := map[string]any{"scope": "vendor", "account": name, "provider": desc.ID, "action": verb}
	if args.Token != "" {
		payload["secret"] = true
	}
	if len(fields) > 0 {
		payload["fields"] = fields
	}
	at := d.o.Now()
	d.record(ctx, c.Who, at, "", wire.KindAccountChanged, "Vendor account "+name+" "+verb, payload)
	if was != nil && was.Account != id {
		// The two rows of this call have one time.
		if err := d.drop(ctx, c.Who, at, ":old", *was); err != nil {
			return none, err
		}
	}
	saved := Record{Account: id, Values: values, Origin: FromDaemon, HasToken: true}
	return action.Answer{Summary: "Account " + name + " " + done + connected(who.Person.Name) + ".", Data: d.row(saved)}, nil
}

func (d *Desk) remove(ctx context.Context, c action.Call) (action.Answer, error) {
	none := action.Answer{}
	r, why := d.one(accountArg(c))
	if why != "" {
		return none, action.NotAllowed("%s", why)
	}
	row := d.row(r)
	if repoVendor(r.Account.Provider) {
		return none, action.NotAllowed("%s", repoRefusal(row.DisplayName))
	}
	if desc, _ := d.o.Providers.Descriptor(r.Account.Provider); desc.Builtin() {
		return none, action.NotAllowed("%s", builtinRefusal(desc.Name))
	}
	if err := d.drop(context.WithoutCancel(ctx), c.Who, d.o.Now(), "", r); err != nil {
		return none, err
	}
	return action.Answer{Summary: "Account " + row.ID + " removed.", Data: row}, nil
}

// drop removes a tracker account: its webhook, then the record and the token, then its picks. The webhook and the
// picks do not stop the removal. suffix makes the row id different from another row of the same time.
func (d *Desk) drop(ctx context.Context, who server.Who, at time.Time, suffix string, r Record) error {
	if r.Account.Provider == "plane" {
		if err := d.o.Forget(ctx, r.Account.ID); err != nil {
			d.o.Log.Warn("vendors: delete the webhook", "account", r.Name(), "err", err)
		}
	}
	gone, err := d.o.Accounts.Remove(ctx, r.Account)
	if err != nil {
		return err
	}
	if !gone {
		return action.NotAllowed("OverSire has no account %s. Run oversire vendor account ls.", r.Name())
	}
	d.mu.Lock()
	delete(d.checks, r.Account)
	delete(d.made, r.Account)
	d.mu.Unlock()
	d.record(ctx, who, at, suffix, wire.KindAccountRemoved, "Vendor account "+r.Name()+" removed",
		map[string]any{"scope": "vendor", "account": r.Name(), "provider": r.Account.Provider})
	if err := d.o.Dropped(ctx, who, r.Account); err != nil {
		d.o.Log.Warn("vendors: remove the picks", "account", r.Name(), "err", err)
	}
	return nil
}

// record writes one row of a change.
func (d *Desk) record(ctx context.Context, who server.Who, at time.Time, suffix, kind, summary string, payload map[string]any) {
	b, _ := json.Marshal(payload) // strings and booleans always marshal
	d.o.Rows.AddFor(ctx, wire.DaemonSession{}, wire.EventDraft{ID: fmt.Sprintf("account:%s:%d%s", d.o.Machine, at.UnixMilli(), suffix),
		Kind: kind, At: at, Machine: d.o.Machine, ActorType: who.Type, Actor: who.Name, Via: who.Via, Summary: summary, Payload: b})
}
