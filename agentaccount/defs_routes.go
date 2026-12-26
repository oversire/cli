package agentaccount

import (
	"errors"
	"io"
	"net/http"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/server"
)

const maxDefBody = 64 << 10

// Wrapper runs a handler on home (ci.Forward).
type Wrapper interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
}

// Routes gives the /v1/agent-accounts/{id} routes. They run on home; a member forwards them. fwd nil: each daemon answers.
// Only a person removes an account. self gives the machine of this daemon.
func (d *Defs) Routes(fwd Wrapper, self func() string) []server.Route {
	home := func(h http.HandlerFunc) http.HandlerFunc {
		if fwd == nil {
			return h
		}
		return fwd.Wrap(h)
	}
	const noDaemon = "only an app or the CLI changes the accounts"
	return []server.Route{
		{Pattern: "GET /v1/agent-accounts/{id}", Access: server.Member, Handle: home(d.get)},
		{Pattern: "PUT /v1/agent-accounts/{id}", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(d.put(self)))},
		{Pattern: "DELETE /v1/agent-accounts/{id}", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded(noDaemon, server.HumanOnly("only a person removes an account", home(d.remove(self))))},
		{Pattern: "POST /v1/agent-accounts/{id}/check", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(d.checkRoute))},
	}
}

func failDef(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalid):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNotFound):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrInUse), errors.Is(err, ErrStale):
		server.WriteError(w, http.StatusConflict, err.Error())
	default:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	}
}

// pathID gives {id}, or writes 400 for a text that is not an account id.
func pathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !agent.ValidAccountID(id) {
		server.WriteError(w, http.StatusBadRequest, "The account id is <harness>:<name>, for example claude:btd.")
		return "", false
	}
	return id, true
}

func (d *Defs) get(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	v, err := d.Get(id)
	if err != nil {
		failDef(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, v)
}

func (d *Defs) put(self func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		var def agent.AgentAccountDef
		if !server.Decode(w, r, maxDefBody, "bad json: ", &def) {
			return
		}
		if def.ID == "" {
			def.ID = id
		}
		if def.ID != id {
			server.WriteError(w, http.StatusBadRequest, "The id in the body must be the id in the path.")
			return
		}
		v, err := d.Put(r.Context(), def, server.WhoCalls(r, self()))
		if err != nil {
			failDef(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, v)
	}
}

func (d *Defs) remove(self func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		if err := d.Remove(r.Context(), id, server.WhoCalls(r, self())); err != nil {
			failDef(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (d *Defs) checkRoute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in agent.AgentAccountCheckRequest
	if body, err := io.ReadAll(io.LimitReader(r.Body, maxUserBody)); err != nil || (len(body) > 0 && app.Decode(body, &in) != nil) {
		server.WriteError(w, http.StatusBadRequest, "The body must be {machine} or empty.")
		return
	}
	res, err := d.Check(r.Context(), id, in.Machine)
	if err != nil {
		failDef(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, res)
}
