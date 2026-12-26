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

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// DeskOptions are the parts that Desk uses. All are necessary.
type DeskOptions struct {
	Accounts  *Accounts
	Providers *Registry
	Rows      Rows
	Machine   string
	Now       func() time.Time
	Log       *slog.Logger
	// Forget deletes the Plane webhook of a workspace before its token goes (hub.Hooks.Forget).
	Forget func(ctx context.Context, workspace string) error
	// Dropped takes a removed account out of the settings.
	Dropped func(ctx context.Context, who event.Actor, id AccountID) error
	// OnCheck gets the account of a check that passed. It can be nil.
	OnCheck func(id AccountID)
	// Live gives the state of the live feed of an account, for the list. It can be nil.
	Live func(id AccountID) string
}

// Desk adds, checks and removes the vendor accounts, and makes the adapters of the saved accounts. A token goes only
// to the secret store: no result, row or log line holds one.
type Desk struct {
	o DeskOptions

	mu     sync.Mutex
	checks map[AccountID]lastCheck
	made   map[AccountID]madeAdapter
}

type lastCheck struct{ state, user, problem string }

// madeAdapter is one made adapter, with the data that it has.
type madeAdapter struct {
	values map[string]string
	token  string
	p      Adapter
}

func NewDesk(o DeskOptions) *Desk {
	return &Desk{o: o, checks: map[AccountID]lastCheck{}, made: map[AccountID]madeAdapter{}}
}

// layers are the parts of the work that a vendor can give, in the order of the lists.
func layers() []Layer { return []Layer{LayerTracker, LayerCodeHost, LayerCI} }

// Catalog gives each vendor that OverSire has.
func (d *Desk) Catalog() VendorCatalog {
	out := VendorCatalog{Vendors: []VendorKind{}}
	for _, layer := range layers() {
		for _, desc := range d.o.Providers.Descriptors(layer) {
			kind := VendorKind{Provider: desc.ID, Layer: string(layer), Name: desc.Name,
				Fields: []VendorField{}, Auth: append([]string{}, desc.Auth...)}
			for _, f := range desc.Fields {
				kind.Fields = append(kind.Fields, VendorField{Key: f.Key, Label: f.Label, Kind: string(f.Kind),
					Choices: f.Choices, Optional: f.Optional, Help: f.Help})
			}
			out.Vendors = append(out.Vendors, kind)
		}
	}
	return out
}

// Provider gives the adapter of a saved account. It is the same instance until the values or the token change.
func (d *Desk) Provider(ctx context.Context, id AccountID) (Adapter, error) {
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
		return nil, fmt.Errorf("OverSire has no account %s.", Record{Account: id}.Name()) //nolint:staticcheck // a person reads the text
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
	p, err := d.o.Providers.Make(Account{ID: id, Values: maps.Clone(values), Token: token})
	if err != nil {
		return nil, err
	}
	d.made[id] = madeAdapter{values: values, token: token, p: p}
	return p, nil
}

// Accounts gives the accounts that Provider can make: the saved ones, and each gh vendor with no saved account.
func (d *Desk) Accounts() []AccountID {
	var out []AccountID
	for _, r := range d.o.Accounts.List() {
		out = append(out, r.Account)
	}
	for _, layer := range []Layer{LayerCodeHost, LayerCI} {
		for _, desc := range d.o.Providers.Descriptors(layer) {
			if slices.Contains(desc.Auth, "cli:gh") && !slices.ContainsFunc(out, func(id AccountID) bool { return id.Provider == desc.ID }) {
				out = append(out, AccountID{Provider: desc.ID})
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
func (d *Desk) Layer(id AccountID) Layer {
	desc, _ := d.o.Providers.Descriptor(id.Provider)
	return desc.Layer
}

// State gives the last check of an account: notChecked, ok or failed.
func (d *Desk) State(id AccountID) (state, user, problem string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.checks[id]
	if !ok {
		return "notChecked", "", ""
	}
	return c.state, c.user, c.problem
}

func (d *Desk) keep(id AccountID, c lastCheck) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.checks[id] = c
}

// one finds the account of a name.
func (d *Desk) one(name string) (Record, error) {
	found := matching(d.o.Accounts.List(), name)
	switch len(found) {
	case 0:
		return Record{}, app.Refuse(app.NotFound, "OverSire has no account %s. Run oversire vendor account ls.", name)
	case 1:
		return found[0], nil
	}
	names := make([]string, len(found))
	for i, f := range found {
		names[i] = f.Name()
	}
	return Record{}, app.Refuse(app.Conflict, "%s is %s. Give <provider>:<id>.", found[0].Account.ID, strings.Join(names, " or "))
}

func (d *Desk) row(r Record) VendorAccountRow {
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
		if f.Kind == FieldSecret {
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
	return VendorAccountRow{Live: live, ID: r.Name(), Provider: r.Account.Provider, DisplayName: desc.Name, Layer: string(desc.Layer),
		Values: values, Auth: append([]string{}, desc.Auth...), Secret: secret, State: state, User: user, Error: problem, Projects: projects}
}

// List gives one row for each account.
func (d *Desk) List() []VendorAccountRow {
	rows := []VendorAccountRow{}
	for _, r := range d.o.Accounts.List() {
		rows = append(rows, d.row(r))
	}
	return rows
}

// reason is the text of an adapter error, with no period: the caller adds one.
func reason(err error) string { return strings.TrimSuffix(err.Error(), ".") }

// Check reads the user of the account of name with its token. It gives the row and the user.
func (d *Desk) Check(ctx context.Context, name string) (VendorAccountRow, string, error) {
	none := VendorAccountRow{}
	r, err := d.one(name)
	if err != nil {
		return none, "", err
	}
	var p Adapter
	if r.Account.Provider == "github-actions" {
		// Both use the one login of gh.
		p, err = d.o.Providers.Make(Account{ID: AccountID{Provider: "github", ID: r.Account.ID}, Values: r.Values})
	} else {
		p, err = d.Provider(ctx, r.Account)
	}
	var who Identity
	if err == nil {
		who, err = p.Probe(WithUser(ctx))
	}
	if ctx.Err() != nil {
		return none, "", ctx.Err()
	}
	if err != nil {
		d.keep(r.Account, lastCheck{state: "failed", problem: err.Error()})
		return none, "", errors.New("Account " + name + " failed: " + reason(err) + ".") //nolint:staticcheck // a person reads the text
	}
	d.keep(r.Account, lastCheck{state: "ok", user: who.Person.Name})
	if d.o.OnCheck != nil {
		d.o.OnCheck(r.Account)
	}
	return d.row(r), who.Person.Name, nil
}

func repoRefusal(name string) error {
	return app.Refuse(app.Invalid, "%s accounts follow the repo picker. Add or remove them in Settings › Accounts and sync.", name)
}

func builtinRefusal(name string) error {
	return app.Refuse(app.Invalid, "%s is a part of the daemon. Its account always exists, with no token.", name)
}

// trackers gives the vendors that Add takes.
func (d *Desk) trackers() string {
	var ids []string
	for _, desc := range d.o.Providers.Descriptors(LayerTracker) {
		if !desc.Builtin() {
			ids = append(ids, desc.ID)
		}
	}
	if n := len(ids); n > 1 {
		return strings.Join(ids[:n-1], ", ") + " or " + ids[n-1]
	}
	return strings.Join(ids, "")
}

// tracker gives the descriptor of the vendor of a new account.
func (d *Desk) tracker(provider string) (Descriptor, error) {
	vendor := strings.ToLower(strings.TrimSpace(provider))
	if vendor == "" {
		return Descriptor{}, app.Refuse(app.Invalid, "Give the provider, for example plane.")
	}
	desc, ok := d.o.Providers.Descriptor(vendor)
	switch {
	case ok && repoVendor(desc.ID):
		return desc, repoRefusal(desc.Name)
	case desc.Builtin():
		return desc, builtinRefusal(desc.Name)
	case !ok || desc.Layer != LayerTracker:
		return desc, app.Refuse(app.Invalid, "OverSire has no provider %s. Give %s.", vendor, d.trackers())
	}
	return desc, nil
}

// formValues gives the values of the form that are not secret. It refuses an unknown field, a missing field and a
// bad URL. change: the call keeps the stored token when the form has none.
func formValues(desc Descriptor, in map[string]string, token string, change bool) (map[string]string, error) {
	var plain []string
	for _, f := range desc.Fields {
		if f.Kind != FieldSecret {
			plain = append(plain, f.Key)
		}
	}
	values := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		if !slices.Contains(plain, k) {
			return nil, app.Refuse(app.Invalid, "The provider has no field %s. Give %s.", k, strings.Join(plain, ", "))
		}
		values[k] = strings.TrimSpace(in[k])
	}
	if missing := missingFields(desc, values, token, change); len(missing) > 0 {
		return nil, app.Refuse(app.Invalid, "Fill in %s.", strings.Join(missing, ", "))
	}
	for _, f := range desc.Fields {
		v := values[f.Key]
		if f.Kind != FieldURL || v == "" {
			continue
		}
		if !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			return nil, app.Refuse(app.Invalid, "%s must start with https:// or http://", f.Label)
		}
		values[f.Key] = strings.TrimSuffix(v, "/")
	}
	maps.DeleteFunc(values, func(_, v string) bool { return v == "" })
	return values, nil
}

// missingFields gives the labels of the necessary fields that the form leaves empty.
func missingFields(desc Descriptor, values map[string]string, token string, change bool) []string {
	var missing []string
	for _, f := range desc.Fields {
		v := values[f.Key]
		if f.Kind == FieldSecret {
			if change {
				continue
			}
			v = token
		}
		if !f.Optional && v == "" {
			missing = append(missing, f.Label)
		}
	}
	return missing
}

// trial makes the adapter of a form. Not Registry.Make: it refuses an adapter whose id is not the id of the account,
// and the adapter gives the id.
func trial(desc Descriptor, values map[string]string, token string) (Adapter, error) {
	p, err := desc.Make(Account{ID: AccountID{Provider: desc.ID, ID: "new"}, Values: maps.Clone(values), Token: token})
	if err != nil {
		return nil, unsaved(err)
	}
	return p, nil
}

func unsaved(err error) error {
	return errors.New(reason(err) + ". Nothing was saved.") //nolint:staticcheck // a person reads the text
}

// target gives the saved account with the id of the form, and the saved account that the call changes. Each can be
// nil.
func (d *Desk) target(args VendorAccountAddArgs, desc Descriptor, id AccountID) (same, was *Record, err error) {
	name := Record{Account: id}.Name()
	records := d.o.Accounts.List()
	if i := slices.IndexFunc(records, func(r Record) bool { return r.Account == id }); i >= 0 {
		same = &records[i]
	}
	switch {
	case args.Replacing != "":
		r, err := d.one(args.Replacing)
		if err != nil {
			return nil, nil, err
		}
		if r.Account.Provider != desc.ID {
			return nil, nil, app.Refuse(app.Invalid, "%s is not an account of %s.", r.Name(), desc.Name)
		}
		was = &r
	case args.Replace:
		if same == nil {
			return nil, nil, app.Refuse(app.NotFound, "OverSire has no account %s. Run oversire vendor account ls.", name)
		}
		was = same
	}
	if same != nil && (was == nil || was.Account != id) {
		return nil, nil, app.Refuse(app.Conflict,
			"OverSire has the account %s already. To change it, run oversire vendor account add with --replace.", name)
	}
	return same, was, nil
}

// storedToken gives the token of an account that a change keeps.
func (d *Desk) storedToken(ctx context.Context, desc Descriptor, id AccountID) (string, error) {
	// An account with no stored token gives "".
	token, _ := d.o.Accounts.Token(ctx, id)
	if token != "" {
		return token, nil
	}
	var label string
	for _, f := range desc.Fields {
		if f.Kind == FieldSecret {
			label = f.Label
		}
	}
	return "", app.Refuse(app.Invalid, "Fill in %s.", label)
}

// test reads the user of a form with its token, or with the stored token of was when the form has none. It gives the
// token that it used.
func (d *Desk) test(ctx context.Context, desc Descriptor, values map[string]string, token string, p Adapter, was *Record) (string, Identity, error) {
	if token == "" {
		// Only a change comes here with no token.
		var err error
		if token, err = d.storedToken(ctx, desc, was.Account); err != nil {
			return "", Identity{}, err
		}
		if p, err = trial(desc, values, token); err != nil {
			return "", Identity{}, err
		}
	}
	who, err := p.Probe(WithUser(ctx))
	if err != nil {
		return "", Identity{}, unsaved(err)
	}
	return token, who, nil
}

// Add checks the form, tests the token with a trial adapter and saves. A failed check saves nothing. A change with
// no token keeps the stored one. A change that gives the account another id removes the old account. It gives the
// row and the user.
func (d *Desk) Add(ctx context.Context, actor event.Actor, args VendorAccountAddArgs) (VendorAccountRow, string, error) {
	none := VendorAccountRow{}
	desc, err := d.tracker(args.Provider)
	if err != nil {
		return none, "", err
	}
	token := strings.TrimSpace(args.Token)
	values, err := formValues(desc, args.Values, token, args.Replace || args.Replacing != "")
	if err != nil {
		return none, "", err
	}
	// The id does not come from the token, and an adapter needs one.
	p, err := trial(desc, values, cmp.Or(token, "-"))
	if err != nil {
		return none, "", err
	}
	id := p.Account()
	same, was, err := d.target(args, desc, id)
	if err != nil {
		return none, "", err
	}
	token, who, err := d.test(ctx, desc, values, token, p, was)
	if err != nil {
		return none, "", err
	}
	// A save that started goes on to its end.
	ctx = context.WithoutCancel(ctx)
	if err := d.o.Accounts.Save(ctx, id, values, token); err != nil {
		return none, "", err
	}
	d.keep(id, lastCheck{state: "ok", user: who.Person.Name})

	saved := Record{Account: id, Values: values, Origin: FromDaemon, HasToken: true}
	at := d.o.Now()
	d.recordSaved(ctx, actor, at, saved, same, args.Token != "")
	if was != nil && was.Account != id {
		// The two rows of this call have one time.
		if err := d.drop(ctx, actor, at, ":old", *was); err != nil {
			return none, "", err
		}
	}
	return d.row(saved), who.Person.Name, nil
}

// recordSaved writes the row of a saved account. before is the account with this id before the call, or nil.
// secret: the call gave a token.
func (d *Desk) recordSaved(ctx context.Context, who event.Actor, at time.Time, saved Record, before *Record, secret bool) {
	name, verb := saved.Name(), "created"
	var old map[string]string
	if before != nil {
		verb, old = "saved", before.Values
	}
	var fields []string
	for k, v := range saved.Values {
		if old[k] != v {
			fields = append(fields, k)
		}
	}
	slices.Sort(fields)
	payload := map[string]any{"scope": "vendor", "account": name, "provider": saved.Account.Provider, "action": verb}
	if secret {
		payload["secret"] = true
	}
	if len(fields) > 0 {
		payload["fields"] = fields
	}
	d.record(ctx, who, at, "", KindAccountChanged, "Vendor account "+name+" "+verb, payload)
}

// Remove removes a tracker account and its token. It gives the row that the account had.
func (d *Desk) Remove(ctx context.Context, who event.Actor, name string) (VendorAccountRow, error) {
	none := VendorAccountRow{}
	r, err := d.one(name)
	if err != nil {
		return none, err
	}
	row := d.row(r)
	if repoVendor(r.Account.Provider) {
		return none, repoRefusal(row.DisplayName)
	}
	if desc, _ := d.o.Providers.Descriptor(r.Account.Provider); desc.Builtin() {
		return none, builtinRefusal(desc.Name)
	}
	if err := d.drop(context.WithoutCancel(ctx), who, d.o.Now(), "", r); err != nil {
		return none, err
	}
	return row, nil
}

// drop removes a tracker account: its webhook, then the record and the token, then its picks. The webhook and the
// picks do not stop the removal. suffix makes the row id different from another row of the same time.
func (d *Desk) drop(ctx context.Context, who event.Actor, at time.Time, suffix string, r Record) error {
	if r.Account.Provider == "plane" {
		if err := d.o.Forget(ctx, r.Account.ID); err != nil {
			d.o.Log.WarnContext(ctx, "vendors: delete the webhook", "account", r.Name(), "err", err)
		}
	}
	gone, err := d.o.Accounts.Remove(ctx, r.Account)
	if err != nil {
		return err
	}
	if !gone {
		return app.Refuse(app.NotFound, "OverSire has no account %s. Run oversire vendor account ls.", r.Name())
	}
	d.mu.Lock()
	delete(d.checks, r.Account)
	delete(d.made, r.Account)
	d.mu.Unlock()
	d.record(ctx, who, at, suffix, KindAccountRemoved, "Vendor account "+r.Name()+" removed",
		map[string]any{"scope": "vendor", "account": r.Name(), "provider": r.Account.Provider})
	if err := d.o.Dropped(ctx, who, r.Account); err != nil {
		d.o.Log.WarnContext(ctx, "vendors: remove the picks", "account", r.Name(), "err", err)
	}
	return nil
}

// record writes one row of a change.
func (d *Desk) record(ctx context.Context, who event.Actor, at time.Time, suffix, kind, summary string, payload map[string]any) {
	b, _ := json.Marshal(payload) // strings and booleans always marshal
	d.o.Rows.Add(ctx, event.Draft{ID: fmt.Sprintf("account:%s:%d%s", d.o.Machine, at.UnixMilli(), suffix),
		Kind: kind, At: at, Machine: d.o.Machine, ActorType: who.Type, Actor: who.Name, Via: who.Via, Summary: summary, Payload: b})
}
