package agentsecret

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"syscall"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
)

// Roster tells where home is (fleet.Roster).
type Roster interface {
	Snapshot() (fleet.Group, bool)
	Self() fleet.GroupMember
	HomeEndpoint() (base, token string, self bool)
}

// Resolver gives the values on this daemon when it is home (*Home).
type Resolver interface {
	Resolve(ctx context.Context, in agent.AgentSecretResolve) (agent.AgentSecretValues, error)
}

// Launch is the part of a start that needs secrets.
type Launch struct {
	Order   string // the name of the start in the secret.resolved event
	Account string // the AgentAccountDef id
	Agent   string // the agent name, for the texts
	Env     map[string]string
	Secrets map[string]agent.AgentSecretRef
}

// need names what the start needs from home, in an error text.
func (l Launch) need() string {
	if len(l.Secrets) > 0 {
		return "the secret " + slices.Sorted(maps.Keys(l.Secrets))[0]
	}
	return "the account " + l.Account
}

// Env fills the secret env of a launch. On home it reads the store in process. Else it calls
// POST /v1/agent-secrets/resolve on home with the group credential of this daemon. The values stay in memory.
type Env struct {
	Log *slog.Logger

	group  Roster
	local  Resolver
	remote fleet.Remote
}

// NewEnv makes the filler. local is nil on a daemon with no secret store. The calls of remote need a time limit.
func NewEnv(group Roster, local Resolver, remote fleet.Remote) *Env {
	return &Env{Log: slog.Default(), group: group, local: local, remote: remote}
}

// Fill checks the env keys and gives a copy of l.Env with the values of l.Secrets. With l.Account, it also puts the
// env of the account into the copy. The account wins over the env of the agent on the same key: the log names the key.
// With no secret and no account, it gives l.Env.
func (e *Env) Fill(ctx context.Context, l Launch) (map[string]string, error) {
	if err := agent.CheckLaunchEnv(l.Env, l.Secrets); err != nil {
		return nil, err
	}
	if len(l.Secrets) == 0 && l.Account == "" {
		return l.Env, nil
	}
	v, home, err := e.values(ctx, l)
	if err != nil {
		return nil, err
	}
	env := e.merge(l, v.Env)
	for _, k := range slices.Sorted(maps.Keys(l.Secrets)) {
		if _, ok := v.Env[k]; !ok {
			return nil, &Error{statusNotFound, fmt.Sprintf("%s has no value for %s of %s. Type it again in Settings › Agents.", home, k, l.Secrets[k].Agent)}
		}
	}
	return env, nil
}

// values gets the secret values from this daemon when it is home, else from home. home is the name of the home.
func (e *Env) values(ctx context.Context, l Launch) (v agent.AgentSecretValues, home string, err error) {
	me := e.group.Self().Machine
	in := agent.AgentSecretResolve{Order: l.Order, Machine: me, Account: l.Account, Refs: l.Secrets}
	if in.Refs == nil {
		in.Refs = map[string]agent.AgentSecretRef{}
	}
	g, ok := e.group.Snapshot()
	switch {
	case !ok:
		err = &Error{statusUnavailable, me + " has no group. A secret needs a route to home."}
	case g.Cloud != nil:
		err = &Error{statusUnavailable, "The cloud holds the group of " + me + ". A secret needs a home daemon."}
	case g.Home == me && e.local != nil:
		v, err = e.local.Resolve(ctx, in)
	case g.Home == me:
		err = &Error{statusUnavailable, me + " (home) has no secret store."}
	default:
		v, err = e.ask(ctx, g.Home, l, in)
	}
	return v, g.Home, err
}

// merge puts the values into a copy of the env of the launch.
func (e *Env) merge(l Launch, values map[string]string) map[string]string {
	env := maps.Clone(l.Env)
	if env == nil {
		env = map[string]string{}
	}
	var shadowed []string
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if _, plain := l.Env[k]; plain && l.Account != "" {
			shadowed = append(shadowed, k)
		}
		env[k] = values[k]
	}
	if len(shadowed) > 0 {
		e.Log.Info("the account env wins over the agent env", "account", l.Account, "agent", l.Agent, "keys", shadowed)
	}
	return env
}

// ask calls home. A home that does not answer is offline; a network with no path to home cannot reach it.
func (e *Env) ask(ctx context.Context, home string, l Launch, in agent.AgentSecretResolve) (agent.AgentSecretValues, error) {
	var none, v agent.AgentSecretValues
	noRoute := &Error{statusBadGateway, fmt.Sprintf("%s cannot reach %s (home). A secret needs a route to home.", in.Machine, home)}
	notValid := &Error{statusBadGateway, home + " (home) gave an answer that is not valid."}
	base, token, self := e.group.HomeEndpoint()
	if self || base == "" || token == "" {
		return none, noRoute
	}
	// The raw answer: a 2xx answer with no body leaves it empty, and that is not a valid answer.
	var raw json.RawMessage
	err := e.remote.Do(ctx, "POST", base+"/v1/agent-secrets/resolve", token, in, &raw)
	var dns *net.DNSError
	answer, refused := errors.AsType[*fleet.RemoteError](err)
	switch {
	case refused:
		return none, refusal(answer, home, l, noRoute)
	case errors.Is(err, fleet.ErrBadAnswer):
		return none, notValid
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &dns):
		return none, noRoute
	case errors.Is(err, fleet.ErrDown):
		return none, &Error{statusUnavailable, fmt.Sprintf("%s (home) is offline. %s needs %s.", home, l.Agent, l.need())}
	case err != nil: // the request did not go out
		return none, noRoute
	}
	if json.Unmarshal(raw, &v) != nil {
		return none, notValid
	}
	return v, nil
}

// refusal gives the error of an answer of home that is not 2xx.
func refusal(answer *fleet.RemoteError, home string, l Launch, noRoute *Error) *Error {
	switch {
	case (answer.Code == statusForbidden || answer.Code == statusNotFound) && answer.Text != "":
		return &Error{answer.Code, answer.Text}
	case answer.Code == statusUnauthorized:
		return noRoute
	case answer.Code == statusBadRequest && l.Account != "":
		return &Error{statusBadGateway, fmt.Sprintf("%s (home) does not know the account %s. Update the OverSire daemon on %s.", home, l.Account, home)}
	}
	return &Error{statusBadGateway, fmt.Sprintf("%s (home) refused the secrets of %s: %d %s", home, l.Agent, answer.Code, answer.Text)}
}
