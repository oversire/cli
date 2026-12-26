package finding

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/checks"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
)

const (
	maxBody = 1 << 16
	// maxAIBody holds 40 findings with diffs.
	maxAIBody = 1 << 20
)

// Routes are the /v1/verify/findings routes. Home keeps the findings, so a member forwards.
type Routes struct {
	st     *Store
	run    *Runner
	fwd    *webserver.Forward
	events Events
	notify func(checks.VerifyFinding)
	// prompts gives the "Copy prompt" text of a finding. NewFixer sets it.
	prompts func(context.Context, server.Who, checks.VerifyFinding) string
}

func NewRoutes(st *Store, run *Runner, fwd *webserver.Forward, events Events, notify func(checks.VerifyFinding)) *Routes {
	if notify == nil {
		notify = func(checks.VerifyFinding) {}
	}
	return &Routes{st: st, run: run, fwd: fwd, events: events, notify: notify}
}

func (r *Routes) Routes() []server.Route {
	routes := []server.Route{
		{Pattern: "GET /v1/verify/findings", Access: server.Member, Handle: r.list},
		{Pattern: "POST /v1/verify/findings/run", Access: server.Member, Handle: r.runNow},
		{Pattern: "POST /v1/verify/findings/ai", Access: server.Member, Handle: r.putAI},
		{Pattern: "GET /v1/verify/note", Access: server.Member, Handle: r.note},
		{Pattern: "GET /v1/verify/findings/{id}", Access: server.Member, Handle: r.get},
		{Pattern: "POST /v1/verify/findings/{id}/state", Access: server.Member, Handle: r.setState},
	}
	for i := range routes {
		routes[i].Handle = r.fwd.Wrap(routes[i].Handle)
	}
	return routes
}

func (r *Routes) list(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	query := Query{Repos: q["repo"], Orgs: q["org"], After: q.Get("after")}
	for _, s := range q["state"] {
		for _, v := range strings.Split(s, ",") {
			query.States = append(query.States, checks.VerifyFindingState(v))
		}
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			server.Fail(w, server.Refuse(server.Invalid, "limit is a number of 0 or more."))
			return
		}
		query.Limit = n
	}
	page, err := r.st.List(query)
	if err != nil {
		server.Fail(w, err)
		return
	}
	page.LastRun = r.st.LastRun()
	server.WriteJSON(w, http.StatusOK, page)
}

func (r *Routes) get(w http.ResponseWriter, req *http.Request) {
	f, ok, err := r.st.Get(req.PathValue("id"))
	switch {
	case err != nil:
		server.Fail(w, err)
	case !ok:
		server.Fail(w, server.Refuse(server.NotFound, "No finding has this id."))
	default:
		if r.prompts != nil {
			f.Prompt = r.prompts(req.Context(), server.WhoCalls(req, ""), f)
		}
		server.WriteJSON(w, http.StatusOK, f)
	}
}

func (r *Routes) setState(w http.ResponseWriter, req *http.Request) {
	var patch checks.VerifyFindingPatch
	if !server.Decode(w, req, maxBody, "state: ", &patch) {
		return
	}
	by := string(checks.ByHuman)
	if req.URL.Query().Get("by") == string(checks.ByAgent) {
		by = string(checks.ByAgent)
	}
	f, err := r.set(req.Context(), req.PathValue("id"), patch, by)
	switch {
	case err == nil:
		server.WriteJSON(w, http.StatusOK, f)
	case errors.Is(err, ErrBadState):
		server.Fail(w, server.Refuse(server.Invalid, "%s", err.Error()))
	case errors.Is(err, ErrNotFound):
		server.Fail(w, server.Refuse(server.NotFound, "No finding has this id."))
	default:
		server.Fail(w, err)
	}
}

// set changes the state of a finding, writes its event and tells the pages.
func (r *Routes) set(ctx context.Context, id string, patch checks.VerifyFindingPatch, by string) (checks.VerifyFinding, error) {
	before, ok, err := r.st.Get(id)
	if err == nil && !ok {
		err = ErrNotFound
	}
	if err != nil {
		return before, err
	}
	f, err := r.st.SetState(before.ID, patch, by)
	if err != nil {
		return f, err
	}
	if r.events != nil && before.State != f.State {
		r.events.AddSession(ctx, "", changedDraft(f, before.State, by, patch.Reason))
	}
	r.notify(f)
	return f, nil
}

func (r *Routes) runNow(w http.ResponseWriter, req *http.Request) {
	rep, err := r.run.Once(req.Context())
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, rep)
}

// putAI writes the weekly AI result. The AI changes no state, so it writes no event row.
func (r *Routes) putAI(w http.ResponseWriter, req *http.Request) {
	var in checks.VerifyFindingsAI
	if !server.Decode(w, req, maxAIBody, "findings ai: ", &in) {
		return
	}
	n, changed, err := r.st.PutAI(in)
	switch {
	case errors.Is(err, ErrBadAI):
		server.Fail(w, server.Refuse(server.Invalid, "%s", err.Error()))
		return
	case err != nil:
		server.Fail(w, err)
		return
	}
	for _, f := range changed {
		r.notify(f)
	}
	server.WriteJSON(w, http.StatusOK, checks.VerifyFindingsAIResult{Updated: n})
}

func (r *Routes) note(w http.ResponseWriter, req *http.Request) {
	n, ok, err := r.st.Note()
	switch {
	case err != nil:
		server.Fail(w, err)
	case !ok:
		server.Fail(w, server.Refuse(server.NotFound, "The home has no note yet."))
	default:
		server.WriteJSON(w, http.StatusOK, n)
	}
}
