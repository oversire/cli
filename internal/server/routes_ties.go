package server

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/usage"
)

// maxTieBody is the largest body of POST /v1/spans/ties.
const maxTieBody = 4 << 10

// tie serves POST /v1/spans/ties, a manual tie (OVERSIRE-930).
func (rt *UsageRoutes) tie(w http.ResponseWriter, req *http.Request) {
	var body usage.AgentSpanTieRequest
	if !Decode(w, req, maxTieBody, "", &body) {
		return
	}
	res, err := rt.tieBy(req.Context(), body, WhoCalls(req, rt.machine))
	switch {
	case errors.Is(err, usage.ErrBadTie):
		WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, usage.ErrNoSession):
		WriteError(w, http.StatusNotFound, err.Error())
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		WriteJSON(w, http.StatusOK, res)
	}
}

func (rt *UsageRoutes) untiedSessions(w http.ResponseWriter, req *http.Request) {
	f, err := usage.ParseUntiedQuery(req.URL.Query(), rt.st.Now())
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := rt.st.Untied(req.Context(), f)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

// tieBy ties for a caller. A person with no name is the user of this machine.
func (rt *UsageRoutes) tieBy(ctx context.Context, req usage.AgentSpanTieRequest, by event.Actor) (usage.AgentSpanTieResult, error) {
	if by.Type == event.ActorHuman && by.Name == "" {
		by.Name = rt.human
	}
	return rt.st.TieManual(ctx, req, by)
}

// Actions gives the action of the manual ties.
func (rt *UsageRoutes) Actions() []Action {
	return []Action{{ID: "time.tie", Title: "Tie agent time to an item",
		Help: "Ties the agent time of a session to an item by hand, or unties it. The tie wins over each inferred tie. " +
			"Since and until limit the time. No agent ties all agents of the session.",
		Kind: ActionChange, Command: "item time tie", Run: rt.tieAction, Args: []ActionArg{
			{Name: "item", Type: ArgString, Help: "The item key. Not with untie."},
			{Name: "session", Type: ArgString, Help: "The harness session id, or a unique start of 8 or more characters."},
			{Name: "agent", Type: ArgString, Help: "main, or a subagent id. None: all agents."},
			{Name: "since", Type: ArgString, Help: "The start of the time, RFC 3339."},
			{Name: "until", Type: ArgString, Help: "The end of the time, RFC 3339."},
			{Name: "untie", Type: ArgBool, Help: "Remove the manual tie."},
		}}}
}

func (rt *UsageRoutes) tieAction(ctx context.Context, call Call) (Answer, error) {
	var in struct {
		Item, Session, Agent, Since, Until string
		Untie                              bool
	}
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	req := usage.AgentSpanTieRequest{Item: strings.ToUpper(strings.TrimSpace(in.Item)), Session: in.Session, Agent: in.Agent, Untie: in.Untie}
	switch {
	case req.Session == "":
		return Answer{}, NotAllowed("Give the session.")
	case req.Untie && req.Item != "":
		return Answer{}, NotAllowed("An untie takes no item.")
	case !req.Untie && req.Item == "":
		return Answer{}, NotAllowed("Give the item.")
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
			return Answer{}, NotAllowed("Give since and until as RFC 3339 times.")
		}
		*t.at = at
	}
	res, err := rt.tieBy(ctx, req, call.Who)
	if err != nil {
		if errors.Is(err, usage.ErrBadTie) || errors.Is(err, usage.ErrNoSession) {
			err = NotAllowed("%s", err)
		}
		return Answer{}, err
	}
	rows := func(n int, word string) string {
		if n != 1 {
			word += "s"
		}
		return strconv.Itoa(n) + " " + word
	}
	text := rows(res.Spans, "span") + " and " + rows(res.Usage, "usage row") + " of session " + usage.ShortSession(res.Session)
	if req.Untie {
		return Answer{Summary: "Untied " + text + ".", Data: res}, nil
	}
	return Answer{Summary: "Tied " + text + " to " + cmp.Or(res.Item, req.Item) + ".", Data: res}, nil
}
