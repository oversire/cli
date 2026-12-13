package agentaccount

import (
	"cmp"
	"errors"
	"net/http"
	"regexp"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxUserBody = 4 << 10
	maxActorLen = 200
)

var windowRefRE = regexp.MustCompile(`^[a-z_]+(/[^/:\s]{1,64})?$`)

// userRoutes are the routes of the app and the CLI. Only home answers them.
func (r *Routes) userRoutes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/agent-accounts", Access: server.Member, Handle: r.home(r.list)},
		{Pattern: "POST /v1/agent-accounts/ack", Access: server.Member,
			Handle: server.RefuseDaemon("only an app or the CLI acknowledges", r.home(r.ack))},
		{Pattern: "PUT /v1/agent-accounts/levels", Access: server.Member,
			Handle: server.RefuseDaemon("only an app or the CLI changes the levels", r.home(r.levels))},
	}
}

// list answers the page. With ?refresh=1 it reads each machine of the group first.
func (r *Routes) list(w http.ResponseWriter, req *http.Request) {
	if q := req.URL.Query().Get("refresh"); q == "1" || q == "true" {
		if err := r.Refresh(req.Context()); err != nil {
			r.Log.Warn("agentaccount: refresh", "err", err)
		}
	}
	server.WriteJSON(w, http.StatusOK, r.ledger.Page())
}

func (r *Routes) ack(w http.ResponseWriter, req *http.Request) {
	var in wire.AgentAccountAckRequest
	if !server.Decode(w, req, maxUserBody, "bad json: ", &in) {
		return
	}
	if msg := checkAck(in); msg != "" {
		server.WriteError(w, http.StatusBadRequest, msg)
		return
	}
	res, err := r.ledger.Ack(in, r.actor(req, in.Via, in.Agent))
	switch {
	case errors.Is(err, ErrNoAccount), errors.Is(err, ErrNoWindow):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, res)
	}
}

// checkAck gives the 400 text of a bad ack body, or "".
func checkAck(in wire.AgentAccountAckRequest) string {
	switch {
	case in.Account != "" && !accountIDRE.MatchString(in.Account):
		return "The account id " + in.Account + " is not valid."
	case in.Window != "" && !windowRefRE.MatchString(in.Window):
		return "The window " + in.Window + " is not valid. Use a key such as five_hour, or key/scope."
	case in.Level != "" && in.Level != wire.AgentLevelWarn && in.Level != wire.AgentLevelHigh && in.Level != wire.AgentLevelReached:
		return "The level must be warn, high or reached."
	case len(in.Agent) > maxActorLen || len(in.Via) > maxActorLen:
		return "The agent and the via text have at most 200 characters."
	}
	return ""
}

func (r *Routes) levels(w http.ResponseWriter, req *http.Request) {
	var in wire.AgentLimitLevels
	if !server.Decode(w, req, maxUserBody, "bad json: ", &in) {
		return
	}
	if len(in.Via) > maxActorLen {
		server.WriteError(w, http.StatusBadRequest, "The via text has at most 200 characters.")
		return
	}
	out, err := r.ledger.SetLevels(in, r.actor(req, in.Via, ""))
	switch {
	case errors.Is(err, ErrBadLevels):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, out)
	}
}

// actor is who calls. With agent (harness/session) the type is agent. Else the type is human, with the name of
// the user (no email), else the machine name. Via is the body via, else cli for loopback, else app@<machine>.
// Machine is the caller machine; a loopback caller is this machine.
func (r *Routes) actor(req *http.Request, via, agent string) Actor {
	c, _ := server.CallerFrom(req.Context())
	machine := cmp.Or(c.Machine, c.Name)
	if c.Loopback || machine == "" {
		machine = r.group.Self().Machine
	}
	if via == "" {
		via = "app@" + machine
		if c.Loopback {
			via = "cli"
		}
	}
	a := Actor{Type: wire.ActorHuman, Via: via, Machine: machine}
	if agent != "" {
		a.Type, a.Name = wire.ActorAgent, agent
		return a
	}
	if r.human != nil {
		a.Name = r.human()
	}
	a.Name = cmp.Or(a.Name, machine)
	return a
}
