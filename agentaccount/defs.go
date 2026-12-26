package agentaccount

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"

	"github.com/oversire/cli/internal/fleet"

	agentwire "github.com/trebi-ai/agent-wire"
)

// providerURLs are the base URLs that a provider gets when the account has none.
var providerURLs = map[agent.AgentProvider]string{ //nolint:gochecknoglobals // a fixed table
	agent.ProviderOpenRouter: "https://openrouter.ai/api",
	agent.ProviderZAI:        "https://api.z.ai/api/anthropic",
}

// linksTTL is how long Defs keeps the links of the observed accounts.
const linksTTL = 2 * time.Second

// SecretKeys lists the keys of the secrets on home (*agentsecret.Store).
type SecretKeys interface {
	List() []agent.AgentSecretKey
}

// AccountProber reads a defined account with its secrets (*SecretReader).
type AccountProber interface {
	Probe(ctx context.Context, def agent.AgentAccountDef) (*agent.AgentAccount, *agent.AgentAccountError)
}

// MachineReader reads the accounts of one machine now (*Routes).
type MachineReader interface {
	ReadMachine(ctx context.Context, machine string) (agent.AgentAccountReport, error)
}

// Defs reads and writes the defined accounts of the home store.
type Defs struct {
	defs    fleet.Collection[agent.AgentAccountDef]
	shared  fleet.Collection[agent.AgentDef] // the shared agents, to read
	secrets SecretKeys
	ledger  *Ledger
	events  Rows
	clock   func() time.Time

	prober   AccountProber
	machines MachineReader
	self     func() string

	mu      sync.Mutex // one read and write at a time
	cacheMu sync.Mutex
	links   map[string]string
	linksAt time.Time
}

// NewDefs makes the reader. device gives the device id of this daemon, the writer of the store ops.
func NewDefs(l *fleet.Records, secrets SecretKeys, ledger *Ledger, events Rows, device func() string, clock func() time.Time) *Defs {
	if clock == nil {
		clock = time.Now
	}
	return &Defs{defs: fleet.NewCollection[agent.AgentAccountDef](l, agent.CollectionAgentAccounts, device),
		shared: fleet.NewCollection[agent.AgentDef](l, agent.CollectionAgents, device), secrets: secrets, ledger: ledger, events: events,
		clock: clock, self: func() string { return "" }}
}

// WithChecks sets what Check needs: the reader of secret accounts, the reader of the machines, and the name of this machine.
func (d *Defs) WithChecks(p AccountProber, m MachineReader, self func() string) *Defs {
	d.prober, d.machines, d.self = p, m, self
	return d
}

// Account gives one defined account. ok is false when there is none.
func (d *Defs) Account(id string) (agent.AgentAccountDef, bool, error) {
	def, ok, err := d.defs.Get(id)
	switch {
	case err != nil && ok:
		return agent.AgentAccountDef{}, false, fmt.Errorf("The record of the account %s is not valid.", id) //nolint:staticcheck // a person reads the text
	case err != nil || !ok:
		return agent.AgentAccountDef{}, false, err
	}
	return def, true, nil
}

func (d *Defs) accounts() ([]agent.AgentAccountDef, error) {
	recs, err := d.defs.All()
	if err != nil {
		return nil, err
	}
	out := []agent.AgentAccountDef{}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		out = append(out, recs[id])
	}
	return out, nil
}

func (d *Defs) agents() ([]agent.AgentDef, error) {
	recs, err := d.shared.All()
	if err != nil {
		return nil, err
	}
	out := []agent.AgentDef{}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		if id != agent.AllAgents {
			out = append(out, recs[id])
		}
	}
	return out, nil
}

// List gives each defined account by id, with its agents, secret keys and observed accounts.
func (d *Defs) List() ([]agent.AgentAccountView, error) {
	defs, err := d.accounts()
	if err != nil {
		return nil, err
	}
	agents, err := d.agents()
	if err != nil {
		return nil, err
	}
	return d.views(defs, agents), nil
}

// NewDef gives a new account of the id, with the provider of its harness and a subscription login.
func NewDef(id string) agent.AgentAccountDef {
	harness, _, _ := strings.Cut(id, ":")
	provider := map[string]agent.AgentProvider{"claude": agent.ProviderAnthropic, "codex": agent.ProviderOpenAI}[harness]
	return agent.AgentAccountDef{ID: id, Harness: harness, Provider: cmp.Or(provider, agent.ProviderCustom), Login: agent.AccountLoginSubscription}
}

// Resolve gives the id of the account of name: an id, or the name that one account has.
func (d *Defs) Resolve(name string) (string, error) {
	if _, ok, err := d.Account(name); err != nil || ok {
		return name, err
	}
	defs, err := d.accounts()
	if err != nil {
		return "", err
	}
	var ids []string
	for _, def := range defs {
		if _, short, _ := strings.Cut(def.ID, ":"); short == name {
			ids = append(ids, def.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", app.Refuse(app.NotFound, "No account %s.", name)
	case 1:
		return ids[0], nil
	}
	return "", app.Refuse(app.Conflict, "%s is not unique. Use one of %s.", name, strings.Join(ids, ", "))
}

// Get gives one defined account.
func (d *Defs) Get(id string) (agent.AgentAccountView, error) {
	def, ok, err := d.Account(id)
	if err != nil {
		return agent.AgentAccountView{}, err
	}
	if !ok {
		return agent.AgentAccountView{}, app.Refuse(app.NotFound, "No account %s.", id)
	}
	defs, err := d.accounts()
	if err != nil {
		return agent.AgentAccountView{}, err
	}
	agents, err := d.agents()
	if err != nil {
		return agent.AgentAccountView{}, err
	}
	for _, v := range d.views(defs, agents) {
		if v.Def.ID == def.ID {
			return v, nil
		}
	}
	return agent.AgentAccountView{}, app.Refuse(app.NotFound, "No account %s.", id)
}

func (d *Defs) views(defs []agent.AgentAccountDef, agents []agent.AgentDef) []agent.AgentAccountView {
	links := LinkDefined(defs, agents, d.ledger.Observed())
	keys := d.secrets.List()
	out := make([]agent.AgentAccountView, 0, len(defs))
	for _, def := range defs {
		v := agent.AgentAccountView{Def: def, Agents: []string{}, Secrets: []agent.AgentSecretKey{}, Observed: []string{}, Env: def.Preview()}
		if v.Def.Env == nil {
			v.Def.Env = []agent.AgentEnvVar{}
		}
		for _, a := range agents {
			if a.Account == def.ID {
				v.Agents = append(v.Agents, a.Name)
			}
		}
		for _, k := range keys {
			if k.Scope == agent.AgentSecretAccount && k.Agent == def.ID {
				v.Secrets = append(v.Secrets, k)
			}
		}
		for _, id := range slices.Sorted(maps.Keys(links)) {
			if links[id] == def.ID {
				v.Observed = append(v.Observed, id)
			}
		}
		out = append(out, v)
	}
	return out
}

// Links gives the defined account of each observed account. It keeps the answer for two seconds.
func (d *Defs) Links() map[string]string {
	d.cacheMu.Lock()
	defer d.cacheMu.Unlock()
	if d.links != nil && d.clock().Sub(d.linksAt) < linksTTL {
		return d.links
	}
	defs, err1 := d.accounts()
	agents, err2 := d.agents()
	if err1 != nil || err2 != nil {
		return d.links
	}
	d.links, d.linksAt = LinkDefined(defs, agents, d.ledger.Observed()), d.clock()
	return d.links
}

func (d *Defs) forgetLinks() {
	d.cacheMu.Lock()
	d.links = nil
	d.cacheMu.Unlock()
}

// Put checks and saves an account. A body that changes nothing writes nothing. Put sets the stamp.
func (d *Defs) Put(ctx context.Context, def agent.AgentAccountDef, by event.Actor) (agent.AgentAccountView, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if def.Env == nil {
		def.Env = []agent.AgentEnvVar{}
	}
	if def.BaseURL == "" {
		def.BaseURL = providerURLs[def.Provider]
	}
	if err := d.check(def); err != nil {
		return agent.AgentAccountView{}, err
	}
	old, had, err := d.Account(def.ID)
	if err != nil {
		return agent.AgentAccountView{}, err
	}
	if had && !def.UpdatedAt.IsZero() && def.UpdatedAt.Before(old.UpdatedAt) {
		return agent.AgentAccountView{}, app.Refuse(app.Conflict, "The account %s changed after you read it. Read it again.", def.ID)
	}
	fields := app.ChangedFields(old, def)
	if !had || len(fields) > 0 {
		now := d.clock().UTC()
		def.UpdatedAt, def.UpdatedBy = now, cmp.Or(by.Name, by.Machine)
		if err := d.write(def.ID, &def); err != nil {
			return agent.AgentAccountView{}, err
		}
		action, summary := "saved", "Account "+def.ID+" saved"
		pl := map[string]any{"account": def.ID, "harness": def.Harness, "provider": def.Provider}
		switch {
		case def.ImportedFrom != "" && old.ImportedFrom != def.ImportedFrom:
			action, summary = "imported", "Account "+def.ID+" imported from "+def.ImportedFrom
		case had:
			summary += " (" + strings.Join(fields, ", ") + ")"
			pl["fields"] = fields
		default:
			action, summary = "created", "Account "+def.ID+" created"
		}
		pl["action"] = action
		d.add(ctx, by, event.Draft{ID: "account:" + def.ID + ":" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
			Kind: vendors.KindAccountChanged, Summary: summary, Payload: mustJSON(pl)})
	}
	return d.Get(def.ID)
}

// Remove deletes an account that no agent uses. The home store then drops its secrets (agentsecret.Home.Forget).
func (d *Defs) Remove(ctx context.Context, id string, by event.Actor) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok, err := d.Account(id); err != nil || !ok {
		if err == nil {
			err = app.Refuse(app.NotFound, "No account %s.", id)
		}
		return err
	}
	agents, err := d.agents()
	if err != nil {
		return err
	}
	var users []string
	for _, a := range agents {
		if a.Account == id {
			users = append(users, a.Name)
		}
	}
	if len(users) > 0 {
		return app.Refuse(app.Conflict, "The account %s is used by the agents %s. Change or remove them first.", id, strings.Join(users, ", "))
	}
	if err := d.write(id, nil); err != nil {
		return err
	}
	now := d.clock().UTC()
	d.add(ctx, by, event.Draft{ID: "account:" + id + ":rm:" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
		Kind: vendors.KindAccountRemoved, Summary: "Account " + id + " removed", Payload: mustJSON(map[string]string{"account": id})})
	return nil
}

func (d *Defs) check(def agent.AgentAccountDef) error {
	if p := def.Problems(); len(p) > 0 {
		return app.Refuse(app.Invalid, "%s", p[0])
	}
	if h := agentwire.Harness(def.Harness); h == agentwire.Fake || !slices.Contains(agentwire.Harnesses(), h) {
		return app.Refuse(app.Invalid, "The harness %s is not known.", def.Harness)
	}
	if len(def.Machines) > 50 || slices.Contains(def.Machines, "") {
		return app.Refuse(app.Invalid, "Machines has at most 50 machine names, none empty.")
	}
	return nil
}

// write puts the record def, or deletes the record when def is nil.
func (d *Defs) write(id string, def *agent.AgentAccountDef) error {
	var err error
	if def == nil {
		err = d.defs.Delete(id)
	} else {
		err = d.defs.Put(id, *def)
	}
	var bad *fleet.InvalidError
	switch {
	case errors.As(err, &bad):
		return app.Refuse(app.Invalid, "%s", bad.Text)
	case errors.Is(err, fleet.ErrStale):
		return app.Refuse(app.Conflict, "The account %s changed at the same time. Try again.", id)
	case err != nil:
		return err
	}
	d.forgetLinks()
	return nil
}

func (d *Defs) add(ctx context.Context, by event.Actor, e event.Draft) {
	if d.events == nil {
		return
	}
	e.ActorType, e.Actor, e.Via = by.Type, by.Name, by.Via
	d.events.Add(ctx, e)
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
