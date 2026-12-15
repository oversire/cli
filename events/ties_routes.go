package events

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// maxTieBody is the largest body of POST /v1/spans/ties.
const maxTieBody = 4 << 10

// tieRoutes serves the manual ties (OVERSIRE-930): POST /v1/spans/ties and GET /v1/spans/untied.
// A member that is not home sends the call to home, as GET /v1/usage does.
func (r *Routes) tieRoutes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/spans/ties", Access: server.Member, Handle: r.tie},
		{Pattern: "GET /v1/spans/untied", Access: server.Member, Handle: r.untiedSessions},
	}
}

// WithMachine sets the machine of this daemon and the user of this machine, the actor of a human tie row.
func (r *Routes) WithMachine(machine, human string) *Routes {
	r.machine, r.human = machine, human
	return r
}

func (r *Routes) tie(w http.ResponseWriter, req *http.Request) {
	if r.sendHome(w, req) {
		return
	}
	var body wire.AgentSpanTieRequest
	if !server.Decode(w, req, maxTieBody, "", &body) {
		return
	}
	by := server.WhoCalls(req, r.machine)
	if by.Type == wire.ActorHuman && by.Name == "" {
		by.Name = r.human
	}
	res, err := r.store.TieManual(req.Context(), body, by)
	switch {
	case errors.Is(err, ErrBadTie):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNoSession):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, res)
	}
}

func (r *Routes) untiedSessions(w http.ResponseWriter, req *http.Request) {
	if r.sendHome(w, req) {
		return
	}
	f, err := ParseUntiedQuery(req.URL.Query(), r.store.clock())
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := r.store.Untied(req.Context(), f)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}
