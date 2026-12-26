package agents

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
	"unicode"
	"unicode/utf8"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"

	agentwire "github.com/trebi-ai/agent-wire"
)

// The errors of Put and Remove. Each has the HTTP status of its route.
var (
	ErrInvalid  = errors.New("invalid")   // 400
	ErrNotFound = errors.New("not found") // 404
	ErrStale    = errors.New("stale")     // 409
)

type refusal struct {
	kind error
	text string
}

func (e refusal) Error() string { return e.text }
func (e refusal) Unwrap() error { return e.kind }

func invalid(format string, a ...any) error {
	return refusal{ErrInvalid, fmt.Sprintf(format, a...)}
}

// Accounts reads the defined accounts (*agentaccount.Defs).
type Accounts interface {
	Account(id string) (agent.AgentAccountDef, bool, error)
}

// Rows takes the event rows (*capture.Writer).
type Rows interface {
	Add(ctx context.Context, d event.Draft)
}

// Sessions lists the sessions of this machine.
type Sessions interface {
	All() []agent.Session
}

// Catalog reads and writes the shared agents of the home store.
type Catalog struct {
	defs     fleet.Collection[agent.AgentDef]
	accounts Accounts
	rows     Rows
	device   func() string
	clock    func() time.Time

	sessions Sessions
	mu       sync.Mutex // one read and write at a time

	run      Starter
	home     Home
	remote   fleet.Remote
	kick     func()
	testWait time.Duration
}

// NewCatalog makes the catalog. device gives the device id of this daemon, the writer of the store ops.
func NewCatalog(r *fleet.Records, accounts Accounts, rows Rows, device func() string, clock func() time.Time) *Catalog {
	if clock == nil {
		clock = time.Now
	}
	return &Catalog{defs: fleet.NewCollection[agent.AgentDef](r, agent.CollectionAgents, device), accounts: accounts, rows: rows, device: device,
		clock: clock, testWait: testWait}
}

// WithSessions sets the sessions that fill AgentView.UsedBy.
func (c *Catalog) WithSessions(s Sessions) *Catalog {
	c.sessions = s
	return c
}

// List gives each agent by name. The record * (the env of all agents) is not an agent.
func (c *Catalog) List() ([]agent.AgentView, error) {
	recs, err := c.defs.All()
	if err != nil {
		return nil, err
	}
	out := []agent.AgentView{}
	used := c.used()
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		if id != agent.AllAgents {
			out = append(out, c.view(recs[id], used))
		}
	}
	return out, nil
}

// Get gives one agent.
func (c *Catalog) Get(name string) (agent.AgentView, error) {
	d, ok, err := c.read(name)
	if err != nil {
		return agent.AgentView{}, err
	}
	if !ok {
		return agent.AgentView{}, refusal{ErrNotFound, fmt.Sprintf("No agent %s.", name)}
	}
	return c.view(d, c.used()), nil
}

func (c *Catalog) read(name string) (agent.AgentDef, bool, error) {
	d, ok, err := c.defs.Get(name)
	switch {
	case err != nil && ok:
		return agent.AgentDef{}, false, fmt.Errorf("The record of the agent %s is not valid.", name)
	case err != nil || !ok:
		return agent.AgentDef{}, false, err
	}
	return d, true, nil
}

// LaunchValues are the values of an agent for one start.
type LaunchValues struct {
	Env           map[string]string
	Secrets       map[string]agent.AgentSecretRef
	Account, Mode string
}

// Prepare gives the env of all agents and of the shared agent name for one start, with its account and its mode. A secret
// goes as a reference. The agent wins on the same env key. key and title fill the placeholders.
func (c *Catalog) Prepare(name, key, title string) (LaunchValues, error) {
	all, _, err := c.read(agent.AllAgents)
	if err != nil {
		return LaunchValues{}, err
	}
	d, _, err := c.read(name)
	if err != nil {
		return LaunchValues{}, err
	}
	env, secrets := Env(map[string]string{"name": key, "KEY": key, "key": strings.ToLower(key), "title": title}, all, d)
	return LaunchValues{Env: env, Secrets: secrets, Account: d.Account, Mode: string(d.Mode)}, nil
}

// used gives the start keys of the live sessions of each agent name.
func (c *Catalog) used() map[string][]string {
	out := map[string][]string{}
	if c.sessions == nil {
		return out
	}
	for _, s := range c.sessions.All() {
		if s.Profile != "" {
			out[s.Profile] = append(out[s.Profile], cmp.Or(s.Key, s.ID))
		}
	}
	return out
}

func (c *Catalog) view(d agent.AgentDef, used map[string][]string) agent.AgentView {
	v := agent.AgentView{Def: d, Command: d.StartCommand(), UsedBy: []string{}}
	if d.Env == nil {
		v.Def.Env = []agent.AgentEnvVar{}
	}
	if keys := used[d.Name]; len(keys) > 0 {
		slices.Sort(keys)
		v.UsedBy = slices.Compact(keys)
	}
	if d.Account != "" {
		if a, ok, _ := c.accounts.Account(d.Account); ok {
			v.AccountLabel = a.DisplayLabel()
		}
	}
	return v
}

// Put checks and saves an agent. A body that changes nothing writes nothing. The caller sets no stamp: Put sets it.
func (c *Catalog) Put(ctx context.Context, d agent.AgentDef, by event.Actor) (agent.AgentView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.check(&d); err != nil {
		return agent.AgentView{}, err
	}
	old, had, err := c.read(d.Name)
	if err != nil {
		return agent.AgentView{}, err
	}
	if had && !d.UpdatedAt.IsZero() && d.UpdatedAt.Before(old.UpdatedAt) {
		return agent.AgentView{}, refusal{ErrStale, fmt.Sprintf("The agent %s changed after you read it. Read it again.", d.Name)}
	}
	fields := app.ChangedFields(old, d)
	if had && len(fields) == 0 {
		return c.view(old, c.used()), nil
	}
	now := c.clock().UTC()
	d.UpdatedAt, d.UpdatedBy = now, cmp.Or(by.Name, by.Machine)
	if err := c.write(d.Name, &d); err != nil {
		return agent.AgentView{}, err
	}
	action := "saved"
	if !had {
		action = "created"
	}
	summary := label(d.Name) + " " + action + " (shared)"
	pl := map[string]any{"agent": d.Name, "scope": "shared", "action": action}
	if len(fields) > 0 {
		pl["fields"] = fields
	}
	if d.Account != "" {
		pl["account"] = d.Account
	}
	c.add(ctx, by, event.Draft{ID: "daemon:agent:" + d.Name + ":" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
		Kind: agent.KindAgentChanged, Summary: summary, Payload: mustJSON(pl)})
	return c.view(d, c.used()), nil
}

// Remove deletes an agent. The home store then drops its secrets (agentsecret.Home.Forget).
func (c *Catalog) Remove(ctx context.Context, name string, by event.Actor) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok, err := c.read(name); err != nil || !ok {
		if err == nil {
			err = refusal{ErrNotFound, fmt.Sprintf("No agent %s.", name)}
		}
		return err
	}
	now := c.clock().UTC()
	if err := c.write(name, nil); err != nil {
		return err
	}
	c.add(ctx, by, event.Draft{ID: "daemon:agent:" + name + ":rm:" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
		Kind: agent.KindAgentRemoved, Summary: label(name) + " removed (shared)",
		Payload: mustJSON(map[string]any{"agent": name, "scope": "shared"})})
	return nil
}

// write puts the record d, or deletes the record when d is nil.
func (c *Catalog) write(name string, d *agent.AgentDef) error {
	var err error
	if d == nil {
		err = c.defs.Delete(name)
	} else {
		if d.Env == nil {
			d.Env = []agent.AgentEnvVar{}
		}
		err = c.defs.Put(name, *d)
	}
	var bad *fleet.InvalidError
	switch {
	case errors.As(err, &bad):
		return invalid("%s", bad.Text)
	case errors.Is(err, fleet.ErrStale):
		return refusal{ErrStale, fmt.Sprintf("The agent %s changed at the same time. Try again.", name)}
	}
	return err
}

func (c *Catalog) add(ctx context.Context, by event.Actor, d event.Draft) {
	if c.rows == nil {
		return
	}
	d.ActorType, d.Actor, d.Via = by.Type, by.Name, by.Via
	c.rows.Add(ctx, d)
}

// check normalizes d and refuses it with one clear text.
func (c *Catalog) check(d *agent.AgentDef) error {
	switch {
	case d.Name == "" || utf8.RuneCountInString(d.Name) > 200 || strings.ContainsFunc(d.Name, func(r rune) bool { return r == '/' || unicode.IsControl(r) }):
		return invalid("The agent name has 1 to 200 characters, with no slash.")
	case d.Name == agent.AllAgents:
		return checkAllEnv(d)
	}
	if err := checkStart(d); err != nil || d.Account == "" {
		return err
	}
	return c.checkAccount(d)
}

// checkStart checks the fields of an agent that start its CLI.
func checkStart(d *agent.AgentDef) error {
	if d.CLI != "" && !knownHarness(d.CLI) {
		return invalid("The cli %s is not a known harness.", d.CLI)
	}
	harness := cmp.Or(d.CLI, d.Name)
	if d.Mode != "" {
		if _, ok := agent.ModeFlags(harness, d.Mode); !ok {
			return invalid("The harness %s has no mode %s.", harness, d.Mode)
		}
	}
	for _, f := range []struct {
		name  string
		value string
		max   int
	}{{"model", d.Model, 200}, {"effort", d.Effort, 40}, {"command", d.Command, 2000}} {
		if utf8.RuneCountInString(f.value) > f.max {
			return invalid("The %s has at most %d characters.", f.name, f.max)
		}
	}
	if p := agent.FlagProblems(d.Flags); len(p) > 0 {
		return invalid("%s", p[0])
	}
	if len(d.RunsOn) > 50 || slices.Contains(d.RunsOn, "") {
		return invalid("Runs on has at most 50 machine names, none empty.")
	}
	if len(d.Env) > agent.MaxEnvVars {
		return invalid("An agent has at most %d env rows.", agent.MaxEnvVars)
	}
	if p := agent.EnvProblems(d.Env, "agent"); len(p) > 0 {
		return invalid("%s", p[0])
	}
	return nil
}

// checkAccount checks that the account of d is there, is for its harness and sets no env key of d.
func (c *Catalog) checkAccount(d *agent.AgentDef) error {
	if !agent.ValidAccountID(d.Account) {
		return invalid("The account %s is not an id like claude:btd.", d.Account)
	}
	a, ok, err := c.accounts.Account(d.Account)
	switch {
	case err != nil:
		return err
	case !ok:
		return invalid("The account %s does not exist.", d.Account)
	case d.CLI != a.Harness:
		return invalid("The account %s is for %s. Set the cli of the agent to %s.", d.Account, a.Harness, a.Harness)
	}
	set := map[string]bool{}
	for _, r := range a.Preview() {
		set[r.Key] = true
	}
	for _, v := range d.Env {
		if set[v.Key] {
			return invalid("The account %s sets %s already. Remove the env row: oversire agent set %s --unset-env %s", d.Account, v.Key, d.Name, v.Key)
		}
	}
	return nil
}

// checkAllEnv checks the record * (the env of all agents): env rows only.
func checkAllEnv(d *agent.AgentDef) error {
	if d.CLI != "" || d.Command != "" || d.Account != "" || d.Model != "" || d.Effort != "" || d.Mode != "" || len(d.Flags) > 0 || len(d.RunsOn) > 0 {
		return invalid("The env of all agents has only env rows.")
	}
	if len(d.Env) > agent.MaxEnvVars {
		return invalid("The env of all agents has at most %d rows.", agent.MaxEnvVars)
	}
	if p := agent.EnvProblems(d.Env, "agent"); len(p) > 0 {
		return invalid("%s", p[0])
	}
	return nil
}

// label names an agent in an event summary.
func label(name string) string {
	if name == agent.AllAgents {
		return "The env for all agents"
	}
	return "Agent " + name
}

func knownHarness(s string) bool {
	h := agentwire.Harness(s)
	return h != agentwire.Fake && slices.Contains(agentwire.Harnesses(), h)
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
