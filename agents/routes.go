package agents

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxBody = 64 << 10

// Wrapper runs a handler on home (ci.Forward).
type Wrapper interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
}

// Routes gives the /v1/agents routes. They run on home; a member forwards them. fwd nil: each daemon answers.
// Only a person removes an agent. self gives the machine of this daemon.
func (c *Catalog) Routes(fwd Wrapper, self func() string) []server.Route {
	home := func(h http.HandlerFunc) http.HandlerFunc {
		if fwd == nil {
			return h
		}
		return fwd.Wrap(h)
	}
	const noDaemon = "only an app or the CLI changes the agents"
	return []server.Route{
		{Pattern: "GET /v1/agents", Access: server.Member, Handle: home(c.list)},
		{Pattern: "GET /v1/agents/{name}", Access: server.Member, Handle: home(c.get)},
		{Pattern: "PUT /v1/agents/{name}", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(c.put(self)))},
		{Pattern: "DELETE /v1/agents/{name}", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded(noDaemon, server.HumanOnly("only a person removes an agent", home(c.remove(self))))},
	}
}

func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalid):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNotFound):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrStale):
		server.WriteError(w, http.StatusConflict, err.Error())
	default:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	}
}

func (c *Catalog) list(w http.ResponseWriter, _ *http.Request) {
	l, err := c.List()
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, wire.AgentList{Agents: l})
}

func (c *Catalog) get(w http.ResponseWriter, r *http.Request) {
	v, err := c.Get(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, v)
}

func (c *Catalog) put(self func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var d wire.AgentDef
		if !server.Decode(w, r, maxBody, "bad json: ", &d) {
			return
		}
		if d.Name == "" {
			d.Name = r.PathValue("name")
		}
		if d.Name != r.PathValue("name") {
			server.WriteError(w, http.StatusBadRequest, "The name in the body must be the name in the path.")
			return
		}
		v, err := c.Put(d, server.WhoCalls(r, self()))
		if err != nil {
			fail(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, v)
	}
}

func (c *Catalog) remove(self func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := c.Remove(r.PathValue("name"), server.WhoCalls(r, self())); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
