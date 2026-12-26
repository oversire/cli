package events

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/usage"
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
	res, err := r.tieBy(req.Context(), body, server.WhoCalls(req, r.machine))
	switch {
	case errors.Is(err, usage.ErrBadTie):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, usage.ErrNoSession):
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
	f, err := usage.ParseUntiedQuery(req.URL.Query(), r.store.Usage().Now())
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := r.store.Usage().Untied(req.Context(), f)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// tieBy ties for a caller. A person with no name is the user of this machine.
func (r *Routes) tieBy(ctx context.Context, req wire.AgentSpanTieRequest, by server.Who) (wire.AgentSpanTieResult, error) {
	if by.Type == wire.ActorHuman && by.Name == "" {
		by.Name = r.human
	}
	return r.store.Usage().TieManual(ctx, req, by)
}

// Actions gives the action of the manual ties.
func (r *Routes) Actions() []action.Spec {
	return []action.Spec{{ID: "time.tie", Title: "Tie agent time to an item",
		Help: "Ties the agent time of a session to an item by hand, or unties it. The tie wins over each inferred tie. " +
			"Since and until limit the time. No agent ties all agents of the session.",
		Kind: action.Change, Command: "item time tie", Run: r.tieAction, Args: []action.Arg{
			{Name: "item", Type: action.String, Help: "The item key. Not with untie."},
			{Name: "session", Type: action.String, Help: "The harness session id, or a unique start of 8 or more characters."},
			{Name: "agent", Type: action.String, Help: "main, or a subagent id. None: all agents."},
			{Name: "since", Type: action.String, Help: "The start of the time, RFC 3339."},
			{Name: "until", Type: action.String, Help: "The end of the time, RFC 3339."},
			{Name: "untie", Type: action.Bool, Help: "Remove the manual tie."},
		}}}
}

func (r *Routes) tieAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct {
		Item, Session, Agent, Since, Until string
		Untie                              bool
	}
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	req := wire.AgentSpanTieRequest{Item: strings.ToUpper(strings.TrimSpace(in.Item)), Session: in.Session, Agent: in.Agent, Untie: in.Untie}
	switch {
	case req.Session == "":
		return action.Answer{}, action.NotAllowed("Give the session.")
	case req.Untie && req.Item != "":
		return action.Answer{}, action.NotAllowed("An untie takes no item.")
	case !req.Untie && req.Item == "":
		return action.Answer{}, action.NotAllowed("Give the item.")
	}
	for _, t := range []struct {
		given string
		at    *time.Time
	}{{in.Since, &req.Since}, {in.Until, &req.Until}} {
		if t.given == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339, t.given)
		if err != nil {
			return action.Answer{}, action.NotAllowed("Give since and until as RFC 3339 times.")
		}
		*t.at = at
	}
	res, err := r.tieBy(ctx, req, call.Who)
	if err != nil {
		return action.Answer{}, action.Refuse(err, usage.ErrBadTie, usage.ErrNoSession)
	}
	rows := func(n int, word string) string {
		if n != 1 {
			word += "s"
		}
		return strconv.Itoa(n) + " " + word
	}
	text := rows(res.Spans, "span") + " and " + rows(res.Usage, "usage row") + " of session " + usage.ShortSession(res.Session)
	if req.Untie {
		return action.Answer{Summary: "Untied " + text + ".", Data: res}, nil
	}
	return action.Answer{Summary: "Tied " + text + " to " + cmp.Or(res.Item, req.Item) + ".", Data: res}, nil
}
