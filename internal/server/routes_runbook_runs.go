package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/flow/runbook"
)

const maxRunBody = 1 << 20

// RunbookRuns serves the runbook runs of the engine. All routes are for members. A member daemon only reads.
type RunbookRuns struct {
	engine *runbook.Engine
	home   func() string
}

func NewRunbookRuns(e *runbook.Engine, home func() string) *RunbookRuns {
	return &RunbookRuns{engine: e, home: home}
}

// runbookErrorBody is the body of each refused call. Problems are only in a 400 for a runbook that is not valid.
type runbookErrorBody struct {
	Error    string            `json:"error"`
	Problems []runbook.Problem `json:"problems,omitempty"`
}

// Routes gives the routes of the runbook runs.
func (rt *RunbookRuns) Routes() []Route {
	member := func(p string, h http.HandlerFunc) Route {
		return Route{Pattern: p, Access: Member, Handle: h}
	}
	// An app, loopback and the daemon of the home change a run.
	app := func(h http.HandlerFunc) http.HandlerFunc {
		return RefuseDaemonUnlessHome(rt.home, "Only an app changes a runbook run.", h)
	}
	human := func(id string, h http.HandlerFunc) http.HandlerFunc {
		return HumanOnly("An agent cannot run "+id+". Ask the user to run it.", app(h))
	}
	return []Route{
		member("POST /v1/runbook-runs", human("runbook.start", rt.start)),
		member("GET /v1/runbook-runs", rt.list),
		member("GET /v1/runbook-runs/{id}", rt.get),
		member("POST /v1/runbook-runs/{id}/approve", app(rt.run(rt.engine.Approve))),
		member("POST /v1/runbook-runs/{id}/pause", app(rt.run(rt.engine.Pause))),
		member("POST /v1/runbook-runs/{id}/resume", app(rt.run(rt.engine.Resume))),
		member("POST /v1/runbook-runs/{id}/stop", human("runbook.stop", rt.stop)),
		member("POST /v1/runbook-runs/{id}/steps/{step}/done", app(rt.done)),
		member("POST /v1/runbook-runs/{id}/steps/{step}/retry", app(rt.step(rt.engine.Retry))),
		member("POST /v1/runbook-runs/{id}/steps/{step}/skip", app(rt.step(rt.engine.Skip))),
		member("PATCH /v1/runbook-runs/{id}/steps/{step}", app(rt.patch)),
	}
}

func (rt *RunbookRuns) start(w http.ResponseWriter, r *http.Request) {
	var s runbook.RunbookStart
	if !Decode(w, r, maxRunBody, "The body is not valid JSON: ", &s) {
		return
	}
	run, err := rt.engine.Start(r.Context(), s)
	replyRun(w, http.StatusCreated, run, err)
}

func (rt *RunbookRuns) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	open := q.Get("open") == "1" || q.Get("open") == "true"
	out := []runbook.RunbookRun{}
	for _, run := range rt.engine.List(q.Get("item")) {
		if !open || run.State.Open() {
			out = append(out, run)
		}
	}
	WriteJSON(w, http.StatusOK, out)
}

func (rt *RunbookRuns) get(w http.ResponseWriter, r *http.Request) {
	run, ok := rt.engine.Get(r.PathValue("id"))
	if !ok {
		WriteError(w, http.StatusNotFound, "There is no run "+r.PathValue("id")+".")
		return
	}
	WriteJSON(w, http.StatusOK, run)
}

func (rt *RunbookRuns) run(f func(context.Context, string) (runbook.RunbookRun, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		run, err := f(r.Context(), r.PathValue("id"))
		replyRun(w, http.StatusOK, run, err)
	}
}

func (rt *RunbookRuns) stop(w http.ResponseWriter, r *http.Request) {
	run, err := rt.engine.Stop(r.Context(), r.PathValue("id"))
	replyRun(w, http.StatusOK, run, err)
}

func (rt *RunbookRuns) step(f func(ctx context.Context, run, step string) (runbook.RunbookRun, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		run, err := f(r.Context(), r.PathValue("id"), r.PathValue("step"))
		replyRun(w, http.StatusOK, run, err)
	}
}

func (rt *RunbookRuns) done(w http.ResponseWriter, r *http.Request) {
	var d runbook.StepDone
	if !Decode(w, r, maxRunBody, "The body is not valid JSON: ", &d) {
		return
	}
	run, err := rt.engine.Done(r.Context(), r.PathValue("id"), r.PathValue("step"), d)
	replyRun(w, http.StatusOK, run, err)
}

func (rt *RunbookRuns) patch(w http.ResponseWriter, r *http.Request) {
	var p runbook.StepPatch
	if !Decode(w, r, maxRunBody, "The body is not valid JSON: ", &p) {
		return
	}
	run, err := rt.engine.Patch(r.Context(), r.PathValue("id"), r.PathValue("step"), p)
	replyRun(w, http.StatusOK, run, err)
}

func replyRun(w http.ResponseWriter, code int, run runbook.RunbookRun, err error) {
	var e *runbook.Error
	switch {
	case err == nil:
		WriteJSON(w, code, run)
	case errors.As(err, &e):
		WriteJSON(w, Status(e.Kind), runbookErrorBody{e.Text, e.Problems})
	default:
		Fail(w, err)
	}
}
