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

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// The errors of the defined accounts. Each has the HTTP status of its route.
var (
	ErrInvalid  = errors.New("invalid")   // 400
	ErrNotFound = errors.New("not found") // 404
	ErrInUse    = errors.New("in use")    // 409
	ErrStale    = errors.New("stale")     // 409
)

type refusal struct {
	kind error
	text string
}

func (e refusal) Error() string { return e.text }
func (e refusal) Unwrap() error { return e.kind }

func invalid(format string, a ...any) error { return refusal{ErrInvalid, fmt.Sprintf(format, a...)} }

// providerURLs are the base URLs that a provider gets when the account has none.
var providerURLs = map[wire.AgentProvider]string{
	wire.ProviderOpenRouter: "https://openrouter.ai/api",
	wire.ProviderZAI:        "https://api.z.ai/api/anthropic",
}

// linksTTL is how long Defs keeps the links of the observed accounts.
const linksTTL = 2 * time.Second

// Records is the home store (*store.OpLog).
type Records interface {
	Record(collection, id string) (json.RawMessage, bool, error)
	Records(collection string) (map[string]json.RawMessage, error)
	Apply(ops []wire.StoreOp) (wire.StoreApplyResult, error)
	NextHLC(collection, id, device string) (string, error)
}

// SecretKeys lists the keys of the secrets on home (*agentsecret.Store).
type SecretKeys interface {
	List() []wire.AgentSecretKey
}

// AccountProber reads a defined account with its secrets (*SecretReader).
type AccountProber interface {
	Probe(ctx context.Context, def wire.AgentAccountDef) (*wire.AgentAccount, *wire.AgentAccountError)
}

// MachineReader reads the accounts of one machine now (*Routes).
type MachineReader interface {
	ReadMachine(ctx context.Context, machine string) (wire.AgentAccountReport, error)
}

// Defs reads and writes the defined accounts of the home store.
type Defs struct {
	store   Records
	secrets SecretKeys
	ledger  *Ledger
	events  Events
	device  func() string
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
func NewDefs(store Records, secrets SecretKeys, ledger *Ledger, events Events, device func() string, clock func() time.Time) *Defs {
	if clock == nil {
		clock = time.Now
	}
	return &Defs{store: store, secrets: secrets, ledger: ledger, events: events, device: device, clock: clock, self: func() string { return "" }}
}

// WithChecks sets what Check needs: the reader of secret accounts, the reader of the machines, and the name of this machine.
func (d *Defs) WithChecks(p AccountProber, m MachineReader, self func() string) *Defs {
	d.prober, d.machines, d.self = p, m, self
	return d
}

// Account gives one defined account. ok is false when there is none.
func (d *Defs) Account(id string) (wire.AgentAccountDef, bool, error) {
	rec, ok, err := d.store.Record(wire.CollectionAgentAccounts, id)
	if err != nil || !ok {
		return wire.AgentAccountDef{}, false, err
	}
	var def wire.AgentAccountDef
	if err := json.Unmarshal(rec, &def); err != nil {
		return wire.AgentAccountDef{}, false, fmt.Errorf("The record of the account %s is not valid.", id)
	}
	return def, true, nil
}

func (d *Defs) accounts() ([]wire.AgentAccountDef, error) {
	recs, err := d.store.Records(wire.CollectionAgentAccounts)
	if err != nil {
		return nil, err
	}
	out := []wire.AgentAccountDef{}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		var def wire.AgentAccountDef
		if json.Unmarshal(recs[id], &def) == nil {
			out = append(out, def)
		}
	}
	return out, nil
}

func (d *Defs) agents() ([]wire.AgentDef, error) {
	recs, err := d.store.Records(wire.CollectionAgents)
	if err != nil {
		return nil, err
	}
	out := []wire.AgentDef{}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		var a wire.AgentDef
		if id != wire.AllAgents && json.Unmarshal(recs[id], &a) == nil {
			out = append(out, a)
		}
	}
	return out, nil
}

// List gives each defined account by id, with its agents, secret keys and observed accounts.
func (d *Defs) List() ([]wire.AgentAccountView, error) {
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

// Get gives one defined account.
func (d *Defs) Get(id string) (wire.AgentAccountView, error) {
	def, ok, err := d.Account(id)
	if err != nil {
		return wire.AgentAccountView{}, err
	}
	if !ok {
		return wire.AgentAccountView{}, refusal{ErrNotFound, fmt.Sprintf("No account %s.", id)}
	}
	defs, err := d.accounts()
	if err != nil {
		return wire.AgentAccountView{}, err
	}
	agents, err := d.agents()
	if err != nil {
		return wire.AgentAccountView{}, err
	}
	for _, v := range d.views(defs, agents) {
		if v.Def.ID == def.ID {
			return v, nil
		}
	}
	return wire.AgentAccountView{}, refusal{ErrNotFound, fmt.Sprintf("No account %s.", id)}
}

func (d *Defs) views(defs []wire.AgentAccountDef, agents []wire.AgentDef) []wire.AgentAccountView {
	links := LinkDefined(defs, agents, d.ledger.Observed())
	keys := d.secrets.List()
	out := make([]wire.AgentAccountView, 0, len(defs))
	for _, def := range defs {
		v := wire.AgentAccountView{Def: def, Agents: []string{}, Secrets: []wire.AgentSecretKey{}, Observed: []string{}, Env: def.Preview()}
		if v.Def.Env == nil {
			v.Def.Env = []wire.AgentEnvVar{}
		}
		for _, a := range agents {
			if a.Account == def.ID {
				v.Agents = append(v.Agents, a.Name)
			}
		}
		for _, k := range keys {
			if k.Scope == wire.AgentSecretAccount && k.Agent == def.ID {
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
func (d *Defs) Put(def wire.AgentAccountDef, by server.Who) (wire.AgentAccountView, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if def.Env == nil {
		def.Env = []wire.AgentEnvVar{}
	}
	if def.BaseURL == "" {
		def.BaseURL = providerURLs[def.Provider]
	}
	if err := d.check(def); err != nil {
		return wire.AgentAccountView{}, err
	}
	old, had, err := d.Account(def.ID)
	if err != nil {
		return wire.AgentAccountView{}, err
	}
	if had && !def.UpdatedAt.IsZero() && def.UpdatedAt.Before(old.UpdatedAt) {
		return wire.AgentAccountView{}, refusal{ErrStale, fmt.Sprintf("The account %s changed after you read it. Read it again.", def.ID)}
	}
	fields := wire.ChangedFields(old, def)
	if !had || len(fields) > 0 {
		now := d.clock().UTC()
		def.UpdatedAt, def.UpdatedBy = now, cmp.Or(by.Name, by.Machine)
		if err := d.write(def.ID, &def); err != nil {
			return wire.AgentAccountView{}, err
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
		d.add(by, wire.EventDraft{ID: "account:" + def.ID + ":" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
			Kind: wire.KindAccountChanged, Summary: summary, Payload: mustJSON(pl)})
	}
	return d.Get(def.ID)
}

// Remove deletes an account that no agent uses. The home store then drops its secrets (agentsecret.Home.Forget).
func (d *Defs) Remove(id string, by server.Who) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok, err := d.Account(id); err != nil || !ok {
		if err == nil {
			err = refusal{ErrNotFound, fmt.Sprintf("No account %s.", id)}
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
		return refusal{ErrInUse, fmt.Sprintf("The account %s is used by the agents %s. Change or remove them first.", id, strings.Join(users, ", "))}
	}
	if err := d.write(id, nil); err != nil {
		return err
	}
	now := d.clock().UTC()
	d.add(by, wire.EventDraft{ID: "account:" + id + ":rm:" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
		Kind: wire.KindAccountRemoved, Summary: "Account " + id + " removed", Payload: mustJSON(map[string]string{"account": id})})
	return nil
}

func (d *Defs) check(def wire.AgentAccountDef) error {
	if p := def.Problems(); len(p) > 0 {
		return invalid("%s", p[0])
	}
	if h := agentwire.Harness(def.Harness); h == agentwire.Fake || !slices.Contains(agentwire.Harnesses(), h) {
		return invalid("The harness %s is not known.", def.Harness)
	}
	if len(def.Machines) > 50 || slices.Contains(def.Machines, "") {
		return invalid("Machines has at most 50 machine names, none empty.")
	}
	return nil
}

// write puts the record def, or deletes the record when def is nil.
func (d *Defs) write(id string, def *wire.AgentAccountDef) error {
	device := d.device()
	hlc, err := d.store.NextHLC(wire.CollectionAgentAccounts, id, device)
	if err != nil {
		return err
	}
	op := wire.StoreOp{Schema: wire.StoreSchema, Collection: wire.CollectionAgentAccounts, ID: id, Op: wire.StoreDelete, HLC: hlc, Device: device}
	if def != nil {
		op.Op = wire.StorePut
		if op.Record, err = json.Marshal(def); err != nil {
			return err
		}
	}
	if err := store.CheckOp(op); err != nil {
		return invalid("%s", strings.TrimPrefix(err.Error(), "op.record"))
	}
	res, err := d.store.Apply([]wire.StoreOp{op})
	switch {
	case err != nil:
		return err
	case len(res.Accepted) == 0:
		return refusal{ErrStale, fmt.Sprintf("The account %s changed at the same time. Try again.", id)}
	}
	d.forgetLinks()
	return nil
}

func (d *Defs) add(by server.Who, e wire.EventDraft) {
	if d.events == nil {
		return
	}
	e.ActorType, e.Actor, e.Via = by.Type, by.Name, by.Via
	d.events.AddFor(wire.DaemonSession{}, e)
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
