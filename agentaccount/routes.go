package agentaccount

import (
	"cmp"
	"errors"
	"net/http"
	"regexp"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"

	"github.com/oversire/cli/server"
)

const (
	maxUserBody = 4 << 10
	maxActorLen = 200
)

var windowRefRE = regexp.MustCompile(`^[a-z_]+(/[^/:\s]{1,64})?$`)

// WithForward makes a member forward the user routes to home. Without it, a member answers 409 with the home name.
func (r *Routes) WithForward(f Wrapper) *Routes {
	r.fwd = f
	return r
}

// userRoutes are the routes of the app and the CLI. Only home answers them.
func (r *Routes) userRoutes() []server.Route {
	home := r.home
	if r.fwd != nil {
		home = r.fwd.Wrap
	}
	return []server.Route{
		{Pattern: "GET /v1/agent-accounts", Access: server.Member, Handle: home(r.list)},
		{Pattern: "POST /v1/agent-accounts/ack", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded("only an app or the CLI acknowledges", home(r.ack))},
		{Pattern: "PUT /v1/agent-accounts/levels", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded("only an app or the CLI changes the levels", home(r.levels))},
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
	var in agent.AgentAccountAckRequest
	if !server.Decode(w, req, maxUserBody, "bad json: ", &in) {
		return
	}
	if msg := checkAck(in); msg != "" {
		server.WriteError(w, http.StatusBadRequest, msg)
		return
	}
	res, err := r.ledger.Ack(req.Context(), in, r.actor(req, in.Via, in.Agent))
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
func checkAck(in agent.AgentAccountAckRequest) string {
	switch {
	case in.Account != "" && !AccountIDRE.MatchString(in.Account):
		return "The account id " + in.Account + " is not valid."
	case in.Window != "" && !windowRefRE.MatchString(in.Window):
		return "The window " + in.Window + " is not valid. Use a key such as five_hour, or key/scope."
	case in.Level != "" && in.Level != agent.AgentLevelWarn && in.Level != agent.AgentLevelHigh && in.Level != agent.AgentLevelReached:
		return "The level must be warn, high or reached."
	case len(in.Agent) > maxActorLen || len(in.Via) > maxActorLen:
		return "The agent and the via text have at most 200 characters."
	}
	return ""
}

func (r *Routes) levels(w http.ResponseWriter, req *http.Request) {
	var in agent.AgentLimitLevels
	if !server.Decode(w, req, maxUserBody, "bad json: ", &in) {
		return
	}
	if len(in.Via) > maxActorLen {
		server.WriteError(w, http.StatusBadRequest, "The via text has at most 200 characters.")
		return
	}
	out, err := r.ledger.SetLevels(req.Context(), in, r.actor(req, in.Via, server.WhoCalls(req, "").Name))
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
// the user (no email), else the machine name. Via is the body via, else cli for loopback, else cli@<machine> for a
// paired CLI, else app@<machine>.
// Machine is the caller machine; a loopback caller is this machine.
func (r *Routes) actor(req *http.Request, via, agent string) Actor {
	c, _ := server.CallerFrom(req.Context())
	machine := cmp.Or(c.Machine, c.Name)
	if c.Loopback || machine == "" {
		machine = r.group.Self().Machine
	}
	if via == "" {
		via = server.ForwardedVia(req)
	}
	if via == "" {
		via = cmp.Or(c.Via(), "app@"+machine)
		if c.Loopback {
			via = cmp.Or(c.Via(), "cli")
		}
	}
	a := Actor{Type: event.ActorHuman, Via: via, Machine: machine}
	if agent != "" {
		a.Type, a.Name = event.ActorAgent, agent
	}
	return r.named(a)
}

// named gives a person with no name the name of the user, else of the machine.
func (r *Routes) named(a Actor) Actor {
	if a.Name == "" && r.human != nil {
		a.Name = r.human()
	}
	a.Name = cmp.Or(a.Name, a.Machine)
	return a
}
