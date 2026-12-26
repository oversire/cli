package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/finding"
)

const (
	maxFindingBody = 1 << 16
	// maxFindingsAIBody holds 40 findings with diffs.
	maxFindingsAIBody = 1 << 20
)

// FindingRoutes are the /v1/verify/findings routes, GET /v1/verify/note and the action finding.fix.
type FindingRoutes struct {
	st  *finding.Store
	run *finding.Runner
	fix *finding.Fixer // nil: a finding has no "Copy prompt" text
}

// NewFindingRoutes makes the routes.
func NewFindingRoutes(st *finding.Store, run *finding.Runner, fix *finding.Fixer) *FindingRoutes {
	return &FindingRoutes{st: st, run: run, fix: fix}
}

// Routes gives the routes. Home keeps the findings, so a member forwards.
func (rt *FindingRoutes) Routes(fwd *Forward) []Route {
	home := fwd.Wrap
	return []Route{
		{Pattern: "GET /v1/verify/findings", Access: Member, Handle: home(rt.list)},
		{Pattern: "POST /v1/verify/findings/run", Access: Member, Handle: home(rt.runNow)},
		{Pattern: "POST /v1/verify/findings/ai", Access: Member, Handle: home(rt.putAI)},
		{Pattern: "GET /v1/verify/note", Access: Member, Handle: home(rt.note)},
		{Pattern: "GET /v1/verify/findings/{id}", Access: Member, Handle: home(rt.get)},
		{Pattern: "POST /v1/verify/findings/{id}/state", Access: Member, Handle: home(rt.setState)},
	}
}

// Actions gives the entry of the table that fixes a finding.
func (rt *FindingRoutes) Actions() []Action {
	arg := func(name, help string, required bool) ActionArg {
		return ActionArg{Name: name, Type: ArgString, Help: help, Required: required}
	}
	return []Action{{ID: "finding.fix", Title: "Fix CI finding", Kind: ActionOutward, Command: "verify findings fix", HumanOnly: true,
		Help: "Makes an item for the finding. `mode` session (default) also starts the Fix runbook on it. `project` is needed when no project links the repo.",
		Args: []ActionArg{arg("id", "The finding id.", true), arg("project", "The project identifier.", false), arg("mode", "session or item.", false)},
		Run:  rt.fixAction}}
}

func (rt *FindingRoutes) fixAction(ctx context.Context, call Call) (Answer, error) {
	var ask finding.FixAsk
	if err := call.Decode(&ask); err != nil {
		return Answer{}, err
	}
	res, err := rt.fix.Fix(ctx, call.Who, ask)
	if errors.Is(err, finding.ErrRefused) {
		err = NotAllowed("%s", err)
	}
	return Answer{Summary: res.Summary, Data: res.Data}, err
}

func (rt *FindingRoutes) list(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	query := finding.Query{Repos: q["repo"], Orgs: q["org"], After: q.Get("after")}
	for _, s := range q["state"] {
		for _, v := range strings.Split(s, ",") {
			query.States = append(query.States, checks.VerifyFindingState(v))
		}
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			WriteError(w, http.StatusBadRequest, "limit is a number of 0 or more.")
			return
		}
		query.Limit = n
	}
	page, err := rt.st.List(query)
	if err != nil {
		Fail(w, err)
		return
	}
	page.LastRun = rt.st.LastRun()
	WriteJSON(w, http.StatusOK, page)
}

func (rt *FindingRoutes) get(w http.ResponseWriter, req *http.Request) {
	f, ok, err := rt.st.Get(req.PathValue("id"))
	switch {
	case err != nil:
		Fail(w, err)
	case !ok:
		WriteError(w, http.StatusNotFound, "No finding has this id.")
	default:
		if rt.fix != nil {
			f.Prompt = rt.fix.CopyPrompt(req.Context(), WhoCalls(req, ""), f)
		}
		WriteJSON(w, http.StatusOK, f)
	}
}

func (rt *FindingRoutes) setState(w http.ResponseWriter, req *http.Request) {
	var patch checks.VerifyFindingPatch
	if !Decode(w, req, maxFindingBody, "state: ", &patch) {
		return
	}
	by := string(checks.ByHuman)
	if req.URL.Query().Get("by") == string(checks.ByAgent) {
		by = string(checks.ByAgent)
	}
	f, err := rt.run.SetState(req.Context(), req.PathValue("id"), patch, by)
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, f)
	case errors.Is(err, finding.ErrBadState):
		WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, finding.ErrNotFound):
		WriteError(w, http.StatusNotFound, "No finding has this id.")
	default:
		Fail(w, err)
	}
}

func (rt *FindingRoutes) runNow(w http.ResponseWriter, req *http.Request) {
	rep, err := rt.run.Once(req.Context())
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, rep)
}

func (rt *FindingRoutes) putAI(w http.ResponseWriter, req *http.Request) {
	var in checks.VerifyFindingsAI
	if !Decode(w, req, maxFindingsAIBody, "findings ai: ", &in) {
		return
	}
	n, err := rt.run.PutAI(in)
	switch {
	case errors.Is(err, finding.ErrBadAI):
		WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		Fail(w, err)
	default:
		WriteJSON(w, http.StatusOK, checks.VerifyFindingsAIResult{Updated: n})
	}
}

func (rt *FindingRoutes) note(w http.ResponseWriter, req *http.Request) {
	n, ok, err := rt.st.Note()
	switch {
	case err != nil:
		Fail(w, err)
	case !ok:
		WriteError(w, http.StatusNotFound, "The home has no note yet.")
	default:
		WriteJSON(w, http.StatusOK, n)
	}
}
