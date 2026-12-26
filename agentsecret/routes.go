package agentsecret

import (
	"cmp"
	"fmt"
	"net/http"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/server"
)

const maxBody = 64 << 10

// Wrapper runs a handler on home (ci.Forward).
type Wrapper interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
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
	server.WriteJSON(w, http.StatusOK, h.List())
}

// pathKey reads {scope}, {agent} and {key}.
func pathKey(r *http.Request) agent.AgentSecretKey {
	return agent.AgentSecretKey{Scope: r.PathValue("scope"), Agent: r.PathValue("agent"), Key: r.PathValue("key")}
}

// writer is who sets or removes a secret.
func writer(r *http.Request) event.Actor {
	c, _ := server.CallerFrom(r.Context())
	return event.Actor{Type: event.ActorHuman, Via: cmp.Or(server.ForwardedVia(r), c.Via()), Machine: c.Machine}
}

func (h *Home) set(w http.ResponseWriter, r *http.Request) {
	var in agent.AgentSecretSet
	if server.ReadJSON(r, maxBody, &in) != nil {
		in = agent.AgentSecretSet{} // Set refuses it, after the checks of the names
	}
	row, err := h.Set(r.Context(), pathKey(r), in, writer(r))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, row)
}

func (h *Home) remove(w http.ResponseWriter, r *http.Request) {
	if err := h.Remove(r.Context(), pathKey(r), writer(r)); err != nil {
		server.Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
