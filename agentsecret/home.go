package agentsecret

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/server"
)

const (
	maxBody = 64 << 10
	maxName = 200
)

// The status codes of an Error. Only the edges import net/http.
const (
	statusBadRequest   = 400
	statusUnauthorized = 401
	statusForbidden    = 403
	statusNotFound     = 404
	statusBadGateway   = 502
	statusUnavailable  = 503
)

// Error is a refusal with the HTTP status of the resolve route. Text names the machine and the key, never a value.
type Error struct {
	Status int
	Text   string
}

func (e *Error) Error() string { return e.Text }

// Group gives the roster of this machine (fleet.Roster).
type Group interface {
	Snapshot() (fleet.Group, bool)
	Self() fleet.GroupMember
}

// Agents reads a record of the home store (fleet.Records).
type Agents interface {
	Record(collection, id string) (json.RawMessage, bool, error)
}

// Rows takes the event rows (capture.Writer).
type Rows interface {
	Add(ctx context.Context, d event.Draft)
}

// Wrapper runs a handler on home (ci.Forward).
type Wrapper interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
}

// Home serves the secrets on the home daemon: the /v1/agent-secrets routes and the resolve of a launch on this machine.
type Home struct {
	Log *slog.Logger
	// OnChange runs after a set, a remove or a Forget that changed the keys.
	OnChange func()

	store  *Store
	group  Group
	agents Agents
	rows   Rows
	clock  func() time.Time
	fwd    Wrapper
}

func NewHome(store *Store, group Group, agents Agents, rows Rows, clock func() time.Time) *Home {
	if clock == nil {
		clock = time.Now
	}
	return &Home{Log: slog.Default(), store: store, group: group, agents: agents, rows: rows, clock: clock}
}

// WithForward makes a member forward the routes of the keys to home. Without it, a member answers 409 with the home name.
func (h *Home) WithForward(f Wrapper) *Home {
	h.fwd = f
	return h
}

// Routes gives the secret routes. A daemon that is not home forwards the routes of the keys, else it answers 409 with the home name.
// Only a person sets or removes a secret. A member forwards the call of its own CLI, and home accepts it.
func (h *Home) Routes() []server.Route {
	onHome := func(next http.HandlerFunc) http.HandlerFunc {
		if h.fwd != nil {
			return h.fwd.Wrap(h.home(next))
		}
		return h.home(next)
	}
	const noDaemon = "only an app or the CLI sets the secrets"
	const noAgent = "only a person sets or removes a secret"
	write := func(next http.HandlerFunc) http.HandlerFunc {
		return server.RefuseDaemonUnlessForwarded(noDaemon, server.HumanOnly(noAgent, onHome(next)))
	}
	return []server.Route{
		{Pattern: "GET /v1/agent-secrets", Access: server.Member, Handle: server.RefuseDaemonUnlessForwarded(noDaemon, onHome(h.list))},
		{Pattern: "PUT /v1/agent-secrets/{scope}/{agent}/{key}", Access: server.Member, Handle: write(h.set)},
		{Pattern: "DELETE /v1/agent-secrets/{scope}/{agent}/{key}", Access: server.Member, Handle: write(h.remove)},
		{Pattern: "POST /v1/agent-secrets/resolve", Access: server.Member, Handle: h.home(h.resolve)},
	}
}

// notHome is the 409 body, as in the store routes.
type notHome struct {
	Error string            `json:"error"`
	Home  string            `json:"home,omitempty"`
	Cloud *fleet.GroupCloud `json:"cloud,omitempty"`
}

func (h *Home) home(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		g, ok := h.group.Snapshot()
		switch {
		case !ok:
			server.WriteJSON(w, http.StatusConflict, notHome{Error: "this machine has no group"})
		case g.Cloud != nil:
			server.WriteJSON(w, http.StatusConflict, notHome{Error: "the cloud is home", Cloud: g.Cloud})
		case g.Home != h.group.Self().Machine:
			server.WriteJSON(w, http.StatusConflict, notHome{Error: g.Home + " is home", Home: g.Home})
		default:
			next(w, r)
		}
	}
}

func (h *Home) list(w http.ResponseWriter, _ *http.Request) {
	server.WriteJSON(w, http.StatusOK, agent.AgentSecretList{Secrets: h.store.List()})
}

// path reads and checks {scope}, {agent} and {key}.
func path(r *http.Request) (scope, name, key string, err error) {
	scope, name, key = r.PathValue("scope"), r.PathValue("agent"), r.PathValue("key")
	if !validName(scope) {
		return "", "", "", fmt.Errorf("The scope %q is not valid.", scope)
	}
	if !validName(name) {
		return "", "", "", fmt.Errorf("The agent name %q is not valid.", name)
	}
	return scope, name, key, agent.CheckEnvKey(key)
}

// validName is a scope or an agent name: 1 to 200 characters, no slash and no control character.
func validName(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= maxName && !strings.ContainsFunc(s, func(r rune) bool { return r == '/' || unicode.IsControl(r) })
}

func (h *Home) set(w http.ResponseWriter, r *http.Request) {
	scope, name, key, err := path(r)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	var in agent.AgentSecretSet
	err = server.ReadJSON(r, maxBody, &in)
	if err != nil || in.Value == "" || utf8.RuneCountInString(in.Value) > agent.MaxEnvValue {
		server.WriteError(w, http.StatusBadRequest, fmt.Sprintf("The body must be {value} with 1 to %d characters.", agent.MaxEnvValue))
		return
	}
	if scope == agent.AgentSecretAccount {
		if err := h.checkAccountKey(name, key); err != nil {
			server.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	row, err := h.store.Set(r.Context(), scope, name, key, in.Value, h.harnesses(scope, name, key))
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.changed(r, scope, name, key, "set")
	h.notify()
	server.WriteJSON(w, http.StatusOK, row)
}

func (h *Home) remove(w http.ResponseWriter, r *http.Request) {
	scope, name, key, err := path(r)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	ok, err := h.store.Delete(r.Context(), scope, name, key)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if ok {
		h.changed(r, scope, name, key, "removed")
		h.notify()
	}
	w.WriteHeader(http.StatusNoContent)
}

// changed writes secret.set, or account.secret_set for a secret of an account.
// via is the app and its machine, a paired CLI, or the CLI of a member that home got a forward from.
func (h *Home) changed(r *http.Request, scope, name, key, action string) {
	machine := h.group.Self().Machine
	if c, ok := server.CallerFrom(r.Context()); ok && c.Machine != "" {
		machine = c.Machine
	}
	via := server.ForwardedVia(r)
	if via == "" {
		c, _ := server.CallerFrom(r.Context())
		via = cmp.Or(c.Via(), "app@"+machine)
	}
	now := h.clock()
	verb := "set"
	if action == "removed" {
		verb = "removed"
	}
	d := event.Draft{ID: "secret:" + account(scope, name, key) + ":" + strconv.FormatInt(now.UnixMilli(), 10),
		At: now, Kind: "secret.set", ActorType: event.ActorHuman, Via: via,
		Summary: "Secret " + key + " of " + name + " " + verb,
		Payload: mustJSON(map[string]string{"agent": name, "scope": scope, "key": key, "action": action})}
	if scope == agent.AgentSecretAccount {
		d.Kind = agent.KindAccountSecretSet
		d.Summary = "Secret " + key + " of account " + name + " " + verb
		d.Payload = mustJSON(map[string]string{"account": name, "key": key, "action": action})
	}
	h.add(r.Context(), d)
}

// resolve answers the values to a daemon of the group over Tailscale, for its own machine. It refuses loopback
// (an app on home) and app credentials: no app reads a value back.
func (h *Home) resolve(w http.ResponseWriter, r *http.Request) {
	c, ok := server.CallerFrom(r.Context())
	if !ok || c.Loopback || !c.IsDaemon() {
		server.WriteError(w, http.StatusForbidden, "only a daemon of the group reads the secrets")
		return
	}
	var in agent.AgentSecretResolve
	err := server.ReadJSON(r, maxBody, &in)
	if err == nil {
		err = agent.CheckLaunchEnv(nil, in.Refs)
	}
	if err == nil && in.Account != "" && !agent.ValidAccountID(in.Account) {
		err = fmt.Errorf("The account id %q is not <harness>:<name>.", in.Account)
	}
	if err != nil || len(in.Refs) == 0 && in.Account == "" || in.Machine == "" {
		server.WriteError(w, http.StatusBadRequest, "The body must be {machine, refs} with valid env keys and a valid account.")
		return
	}
	if in.Machine != c.Machine {
		server.WriteError(w, http.StatusForbidden, "a daemon reads the secrets only for its own machine")
		return
	}
	v, err := h.Resolve(r.Context(), in)
	if err != nil {
		code := http.StatusInternalServerError
		if e, ok := err.(*Error); ok {
			code = e.Status
		}
		server.WriteError(w, code, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, v)
}

// Resolve gives the values for in.Machine. With in.Account it first gives the env of the account: the plain rows and the
// secrets. The account wins over a ref of the same key. It checks the machines list of the account and the Runs on list
// of each shared agent against in.Machine. The env for all agents and a secret of one Mac have no Runs on check.
// It writes secret.resolved with the keys only.
func (h *Home) Resolve(ctx context.Context, in agent.AgentSecretResolve) (agent.AgentSecretValues, error) {
	home := h.group.Self().Machine
	out := agent.AgentSecretValues{Env: map[string]string{}}
	var accountKeys []string
	if in.Account != "" {
		env, keys, err := h.accountEnv(ctx, in.Account, in.Machine)
		if err != nil {
			return agent.AgentSecretValues{}, err
		}
		out.Env, accountKeys = env, keys
	}
	refs := h.ownRefs(ctx, in, out.Env)
	keys := slices.Sorted(maps.Keys(refs))
	name, err := h.checkRunsOn(refs, keys, in.Machine)
	if err != nil {
		return agent.AgentSecretValues{}, err
	}
	for _, k := range keys {
		ref := refs[k]
		v, ok := h.store.Value(ctx, ref.Scope, ref.Agent, k)
		if !ok {
			owner := ref.Agent
			if owner == agent.AllAgents {
				owner = "all agents"
			}
			return agent.AgentSecretValues{}, &Error{statusNotFound,
				fmt.Sprintf("%s has no value for %s of %s. Type it again in Settings › Agents.", home, k, owner)}
		}
		out.Env[k] = v
	}
	all := slices.Sorted(slices.Values(append(accountKeys, keys...)))
	if len(all) == 0 {
		return out, nil
	}
	h.resolved(ctx, in, name, all, len(keys) > 0)
	return out, nil
}

// ownRefs gives the refs of in that the account env does not set. The log names the other keys.
func (h *Home) ownRefs(ctx context.Context, in agent.AgentSecretResolve, account map[string]string) map[string]agent.AgentSecretRef {
	refs := map[string]agent.AgentSecretRef{}
	var shadowed []string
	for k, ref := range in.Refs {
		if _, ok := account[k]; ok {
			shadowed = append(shadowed, k)
			continue
		}
		refs[k] = ref
	}
	if len(shadowed) > 0 {
		slices.Sort(shadowed)
		h.Log.InfoContext(ctx, "the account env wins over the agent secrets", "account", in.Account, "keys", shadowed)
	}
	return refs
}

// checkRunsOn checks the Runs on list of each shared agent of the refs against machine. It gives the first agent of
// the keys, else the agent "*".
func (h *Home) checkRunsOn(refs map[string]agent.AgentSecretRef, keys []string, machine string) (string, error) {
	name := agent.AllAgents
	for _, k := range keys {
		ref := refs[k]
		if ref.Agent != agent.AllAgents && name == agent.AllAgents {
			name = ref.Agent
		}
		if ref.Scope != agent.AgentSecretShared || ref.Agent == agent.AllAgents {
			continue
		}
		runsOn, err := h.runsOn(ref.Agent)
		if err != nil {
			return "", err
		}
		if len(runsOn) > 0 && !slices.Contains(runsOn, machine) {
			return "", &Error{statusForbidden, fmt.Sprintf("%s cannot run on %s. Its Runs on list is %s.", ref.Agent, machine, strings.Join(runsOn, ", "))}
		}
	}
	return name, nil
}

// resolved writes secret.resolved. withAgent is false when only the account gave secrets.
func (h *Home) resolved(ctx context.Context, in agent.AgentSecretResolve, name string, keys []string, withAgent bool) {
	now := h.clock()
	noun := "secrets"
	if len(keys) == 1 {
		noun = "secret"
	}
	pl := map[string]any{"keys": keys, "machine": in.Machine}
	var owners []string
	if withAgent || in.Account == "" {
		pl["agent"] = name
		owners = append(owners, name)
	}
	if in.Account != "" {
		pl["account"] = in.Account
		owners = append(owners, "account "+in.Account)
	}
	if in.Order != "" {
		pl["order"] = in.Order
	}
	h.add(ctx, event.Draft{ID: "secret:resolve:" + cmp.Or(in.Order, in.Machine) + ":" + strconv.FormatInt(now.UnixMilli(), 10),
		At: now, Kind: "secret.resolved", Session: in.Order, ActorType: event.ActorSystem, Actor: "agent-secrets", Via: "daemon",
		Summary: fmt.Sprintf("%s got %d %s of %s", in.Machine, len(keys), noun, strings.Join(owners, " and ")), Payload: mustJSON(pl)})
	h.Log.InfoContext(ctx, "agent secrets resolved", "machine", in.Machine, "order", in.Order, "account", in.Account, "keys", keys)
}

// accountEnv gives the env of a defined account for machine: the plain rows and the values of its secrets, with the secret keys.
func (h *Home) accountEnv(ctx context.Context, id, machine string) (env map[string]string, secretKeys []string, err error) {
	def, ok := h.accountDef(id)
	if !ok {
		return nil, nil, &Error{statusNotFound, fmt.Sprintf("No account %s.", id)}
	}
	if !def.UsableOn(machine) {
		return nil, nil, &Error{statusForbidden, fmt.Sprintf("%s cannot run on %s. Its machines are %s.", id, machine, strings.Join(def.Machines, ", "))}
	}
	env, keys := def.StartEnv()
	for _, k := range keys {
		v, ok := h.store.Value(ctx, agent.AgentSecretAccount, id, k)
		if !ok {
			return nil, nil, &Error{statusNotFound, fmt.Sprintf("%s has no value for %s of %s. Set it with: oversire agent secret set %s --account %s",
				h.group.Self().Machine, k, id, k, id)}
		}
		env[k] = v
	}
	return env, keys, nil
}

// runsOn reads the Runs on list of a shared agent. A missing agent has none.
func (h *Home) runsOn(name string) ([]string, error) {
	if h.agents == nil {
		return nil, nil
	}
	rec, ok, err := h.agents.Record(agent.CollectionAgents, name)
	if err != nil || !ok {
		return nil, err
	}
	var def struct {
		RunsOn []string `json:"runsOn"`
	}
	if err := json.Unmarshal(rec, &def); err != nil {
		return nil, fmt.Errorf("The record of the agent %s is not valid.", name) //nolint:staticcheck // a person reads the text
	}
	return def.RunsOn, nil
}

// Forget removes the secrets of each agent and each account that the home store deleted (store.OpLog.OnApply).
func (h *Home) Forget(accepted []fleet.StoreOp) {
	changed := false
	defer func() {
		if changed {
			h.notify()
		}
	}()
	for _, op := range accepted {
		scope := agent.AgentSecretShared
		switch {
		case op.Op != fleet.StoreDelete:
			continue
		case op.Collection == agent.CollectionAgentAccounts:
			scope = agent.AgentSecretAccount
		case op.Collection != agent.CollectionAgents:
			continue
		}
		gone, err := h.store.DropAgent(context.Background(), scope, op.ID)
		if err != nil {
			h.Log.Warn("agent secrets: forget", "scope", scope, "name", op.ID, "err", err)
		}
		if len(gone) > 0 {
			changed = true
			h.Log.Info("agent secrets: the owner is gone, its secrets too", "scope", scope, "name", op.ID, "keys", len(gone))
		}
	}
}

// loginHarnesses is the fixed order of the harnesses for a key of all agents: the first that knows the key wins.
var loginHarnesses = []agentwire.Harness{agentwire.Claude, agentwire.Codex, agentwire.Gemini, agentwire.Copilot, agentwire.Grok, agentwire.Cursor, agentwire.Pi} //nolint:gochecknoglobals // a list that no one writes

// loginKey tells whether key is a login key of harness h. TokenAccount needs a value but uses it only for the id.
func loginKey(h agentwire.Harness, key string) bool {
	_, ok := agentwire.TokenAccount(h, map[string]string{key: "-"})
	return ok
}

// harnesses gives the harnesses that know key as a login key. For an account it is the harness of the account.
// For an agent it is the cli of the agent record, else each of the fixed order.
func (h *Home) harnesses(scope, name, key string) []string {
	order := loginHarnesses
	switch cli := h.cli(scope, name); {
	case cli != "":
		order = []agentwire.Harness{agentwire.Harness(cli)}
	case scope == agent.AgentSecretAccount:
		return nil
	}
	var out []string
	for _, hs := range order {
		if loginKey(hs, key) {
			out = append(out, string(hs))
		}
	}
	return out
}

// checkAccountKey refuses a secret of an account that does not exist, or whose env has no such secret.
func (h *Home) checkAccountKey(id, key string) error {
	if !agent.ValidAccountID(id) {
		return fmt.Errorf("The account id %q is not <harness>:<name>.", id) //nolint:staticcheck // a person reads the text
	}
	def, ok := h.accountDef(id)
	if !ok {
		return fmt.Errorf("No account %s. Make it first.", id) //nolint:staticcheck // a person reads the text
	}
	if _, keys := def.StartEnv(); !slices.Contains(keys, key) {
		return fmt.Errorf("The account %s has no secret %s. Its secret keys are: %s.", id, key, strings.Join(keys, ", ")) //nolint:staticcheck // a person reads the text
	}
	return nil
}

func (h *Home) accountDef(id string) (agent.AgentAccountDef, bool) {
	if h.agents == nil {
		return agent.AgentAccountDef{}, false
	}
	rec, ok, err := h.agents.Record(agent.CollectionAgentAccounts, id)
	var def agent.AgentAccountDef
	if err != nil || !ok || json.Unmarshal(rec, &def) != nil {
		return agent.AgentAccountDef{}, false
	}
	return def, true
}

// cli reads the harness of an agent record, or of an account record (its id has it before the colon).
// The agent * and a record that is missing or not valid have none.
func (h *Home) cli(scope, name string) string {
	if scope == agent.AgentSecretAccount {
		if def, ok := h.accountDef(name); ok {
			return def.Harness
		}
		harness, _, _ := strings.Cut(name, ":")
		return harness
	}
	if name == agent.AllAgents || h.agents == nil {
		return ""
	}
	rec, ok, err := h.agents.Record(agent.CollectionAgents, name)
	if err != nil || !ok {
		return ""
	}
	var def struct {
		CLI string `json:"cli"`
	}
	if json.Unmarshal(rec, &def) != nil {
		return ""
	}
	return def.CLI
}

// Backfill gives a token account to each secret of an older index. Run it one time at the start of home.
func (h *Home) Backfill(ctx context.Context) (int, error) {
	n, err := h.store.Backfill(ctx, h.harnesses)
	if n > 0 {
		h.notify()
	}
	return n, err
}

func (h *Home) notify() {
	if h.OnChange != nil {
		h.OnChange()
	}
}

func (h *Home) add(ctx context.Context, d event.Draft) {
	if h.rows != nil {
		h.rows.Add(ctx, d)
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
