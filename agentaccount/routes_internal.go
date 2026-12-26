package agentaccount

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/agent"

	"github.com/oversire/cli/server"
)

// Routes serves the agent account routes. Each daemon keeps a ledger: home merges the group, and without a group
// or with a cloud home each daemon merges only its own rows.
type Routes struct {
	desk   *Desk
	ledger *Ledger
	group  Group
	fwd    Wrapper
}

func NewRoutes(desk *Desk, ledger *Ledger, group Group) *Routes {
	return &Routes{desk: desk, ledger: ledger, group: group}
}

func (r *Routes) Routes() []server.Route {
	return append(r.userRoutes(),
		server.Route{Pattern: "POST /v1/agent-accounts/report", Access: server.Member, Handle: r.home(r.report)},
		server.Route{Pattern: "POST /v1/agent-accounts/read", Access: server.Member, Handle: r.read},
	)
}

// notHome is the 409 body, as in the other home routes.
type notHome struct {
	Error string `json:"error"`
	Home  string `json:"home"`
}

// home answers 409 on a member of a group with a daemon home. Without a group or with a cloud home, each daemon
// answers from its own ledger.
func (r *Routes) home(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if g, ok := r.group.Snapshot(); ok && g.Cloud == nil && g.Home != "" && g.Home != r.group.Self().Machine {
			server.WriteJSON(w, http.StatusConflict, notHome{Error: g.Home + " is home", Home: g.Home})
			return
		}
		next(w, req)
	}
}

func (r *Routes) report(w http.ResponseWriter, req *http.Request) {
	c, ok := server.CallerFrom(req.Context())
	if !ok || c.Loopback || !c.IsDaemon() {
		server.WriteError(w, http.StatusForbidden, "only a daemon of the group reports agent accounts")
		return
	}
	var rep agent.AgentAccountReport
	if err := server.ReadJSON(req, maxReportBody, &rep); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, server.ErrTooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		server.WriteError(w, code, "bad json: "+err.Error())
		return
	}
	if rep.Machine != c.Machine {
		server.WriteError(w, http.StatusForbidden, "a daemon reports only the agent accounts of its own machine")
		return
	}
	if err := CheckReport(rep); err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := r.ledger.Merge(req.Context(), rep)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// read reads the accounts of this machine now, for a refresh of home.
func (r *Routes) read(w http.ResponseWriter, req *http.Request) {
	c, _ := server.CallerFrom(req.Context())
	g, ok := r.group.Snapshot()
	if !ok || c.Loopback || !c.IsDaemon() || c.Machine != g.Home {
		server.WriteError(w, http.StatusForbidden, "only the home daemon asks for a read of the agent accounts")
		return
	}
	server.WriteJSON(w, http.StatusOK, r.desk.ReadHere(req.Context()))
}
