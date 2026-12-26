package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/core/event"
)

const maxSecretBody = 64 << 10

// AgentSecrets holds the secrets of the agents on home (agentsecret.Home).
type AgentSecrets interface {
	List() agent.AgentSecretList
	Set(ctx context.Context, k agent.AgentSecretKey, in agent.AgentSecretSet, by event.Actor) (agent.AgentSecretKey, error)
	Remove(ctx context.Context, k agent.AgentSecretKey, by event.Actor) error
	Resolve(ctx context.Context, in agent.AgentSecretResolve) (agent.AgentSecretValues, error)
}

// AgentSecretRoutes gives the secret routes. A member forwards the routes of the keys to home; a daemon that is not
// home answers 409 with the home name. Only a person sets or removes a secret. A member forwards the call of its own
// CLI, and home accepts it.
func AgentSecretRoutes(secrets AgentSecrets, g HomeGroup, fwd *Forward) []Route {
	s := secretRoutes{secrets}
	keys := func(next http.HandlerFunc) http.HandlerFunc { return fwd.Wrap(onHome(g, true, next)) }
	const noDaemon = "only an app or the CLI sets the secrets"
	const noAgent = "only a person sets or removes a secret"
	write := func(next http.HandlerFunc) http.HandlerFunc {
		return RefuseDaemonUnlessForwarded(noDaemon, HumanOnly(noAgent, keys(next)))
	}
	return []Route{
		{Pattern: "GET /v1/agent-secrets", Access: Member, Handle: RefuseDaemonUnlessForwarded(noDaemon, keys(s.list))},
		{Pattern: "PUT /v1/agent-secrets/{scope}/{agent}/{key}", Access: Member, Handle: write(s.set)},
		{Pattern: "DELETE /v1/agent-secrets/{scope}/{agent}/{key}", Access: Member, Handle: write(s.remove)},
		{Pattern: "POST /v1/agent-secrets/resolve", Access: Member, Handle: onHome(g, true, s.resolve)},
	}
}

type secretRoutes struct{ secrets AgentSecrets }

func (s secretRoutes) list(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, s.secrets.List())
}

// secretKey reads {scope}, {agent} and {key}.
func secretKey(r *http.Request) agent.AgentSecretKey {
	return agent.AgentSecretKey{Scope: r.PathValue("scope"), Agent: r.PathValue("agent"), Key: r.PathValue("key")}
}

// secretWriter is who sets or removes a secret.
func secretWriter(r *http.Request) event.Actor {
	c, _ := CallerFrom(r.Context())
	return event.Actor{Type: event.ActorHuman, Via: cmp.Or(ForwardedVia(r), c.Via()), Machine: c.Machine}
}

func (s secretRoutes) set(w http.ResponseWriter, r *http.Request) {
	var in agent.AgentSecretSet
	if ReadJSON(r, maxSecretBody, &in) != nil {
		in = agent.AgentSecretSet{} // Set refuses it, after the checks of the names
	}
	row, err := s.secrets.Set(r.Context(), secretKey(r), in, secretWriter(r))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, row)
}

func (s secretRoutes) remove(w http.ResponseWriter, r *http.Request) {
	if err := s.secrets.Remove(r.Context(), secretKey(r), secretWriter(r)); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resolve answers the values to a daemon of the group over Tailscale, for its own machine. It refuses loopback
// (an app on home) and app credentials: no app reads a value back.
func (s secretRoutes) resolve(w http.ResponseWriter, r *http.Request) {
	c, ok := CallerFrom(r.Context())
	if !ok || c.Loopback || !c.IsDaemon() {
		WriteError(w, http.StatusForbidden, "only a daemon of the group reads the secrets")
		return
	}
	var in agent.AgentSecretResolve
	err := ReadJSON(r, maxSecretBody, &in)
	if err == nil {
		err = agent.CheckLaunchEnv(nil, in.Refs)
	}
	if err == nil && in.Account != "" && !agent.ValidAccountID(in.Account) {
		err = fmt.Errorf("The account id %q is not <harness>:<name>.", in.Account) //nolint:staticcheck // a person reads the text
	}
	if err != nil || len(in.Refs) == 0 && in.Account == "" || in.Machine == "" {
		WriteError(w, http.StatusBadRequest, "The body must be {machine, refs} with valid env keys and a valid account.")
		return
	}
	if in.Machine != c.Machine {
		WriteError(w, http.StatusForbidden, "a daemon reads the secrets only for its own machine")
		return
	}
	v, err := s.secrets.Resolve(r.Context(), in)
	if err != nil {
		code := http.StatusInternalServerError
		var e *agentsecret.Error
		if errors.As(err, &e) {
			code = e.Status
		}
		WriteError(w, code, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, v)
}
