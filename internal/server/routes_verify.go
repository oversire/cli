package server

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/app"
)

const (
	maxVerifyRequest = 256 << 10
	maxRunWait       = 60 * time.Second
	maxLogWait       = 30 * time.Second
	cancelWait       = 12 * time.Second // SIGTERM, then SIGKILL after 10 s
)

// VerifyRoutes are the /v1/verify routes of the runs.
type VerifyRoutes struct{ b *verify.Broker }

// NewVerifyRoutes makes the routes.
func NewVerifyRoutes(b *verify.Broker) *VerifyRoutes { return &VerifyRoutes{b: b} }

// Routes gives the routes.
func (v *VerifyRoutes) Routes() []Route {
	// The callers of a loopback route and the home daemon, which passes the call of a browser on.
	write := func(h http.HandlerFunc) http.HandlerFunc {
		return RefuseDaemonUnlessHome(v.b.HomeMachine, "Only an app or the home starts or stops a run of this machine.", h)
	}
	return []Route{
		{Pattern: "POST /v1/verify/runs", Access: LoopbackOnly, Handle: v.post},
		{Pattern: "GET /v1/verify/runs", Access: Member, Handle: v.list},
		{Pattern: "GET /v1/verify/runs/{id}", Access: Member, Handle: v.get},
		{Pattern: "GET /v1/verify/runs/{id}/log", Access: Member, Handle: v.readLog},
		{Pattern: "DELETE /v1/verify/runs/{id}/waiters/{waiter}", Access: LoopbackOnly, Handle: v.leave},
		{Pattern: "POST /v1/verify/runs/{id}/cancel", Access: Member, Handle: write(func(w http.ResponseWriter, r *http.Request) {
			// A run that this machine has in its queue stops here, also when another machine asked for it.
			if _, here := v.b.Live(r.PathValue("id")); here {
				v.cancel(w, r)
				return
			}
			v.toRequester(v.cancel)(w, r)
		})},
		{Pattern: "POST /v1/verify/runs/{id}/again", Access: Member, Handle: write(v.toRequester(v.again))},
		{Pattern: "GET /v1/verify/machines", Access: Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			WriteJSON(w, http.StatusOK, v.b.Machines(r.Context()))
		}},
		{Pattern: "GET /v1/verify/stats", Access: Member, Handle: v.stats},
		{Pattern: "GET /v1/verify/load", Access: Member, Handle: v.load},
	}
}

// toRequester passes a write on a run of another requester to the machine of the requester. Only that machine
// holds the run that it can stop, and the folder of the command.
func (v *VerifyRoutes) toRequester(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		group, machine, err := v.b.RequesterOf(r.Context(), r.PathValue("id"))
		if err != nil {
			verifyFail(w, err)
			return
		}
		if machine == "" {
			next(w, r)
			return
		}
		r.URL.RawQuery = url.Values{"machine": {machine}}.Encode()
		OnMember(group, cancelWait+verify.CallTimeout, next)(w, r)
	}
}

// verifyFail writes err. A missing run gives 404.
func verifyFail(w http.ResponseWriter, err error) {
	if err == verify.ErrNotFound {
		err = app.Refuse(app.NotFound, "%s", err.Error())
	}
	Fail(w, err)
}

// visible hides the command line from a caller that is not trusted and does not run the command.
func visible(c Caller, run checks.VerifyRun) checks.VerifyRun {
	if c.Trusted() || c.Machine != "" && c.Machine == run.Machine {
		return run
	}
	return run.Summary()
}

func (v *VerifyRoutes) post(w http.ResponseWriter, r *http.Request) {
	var req checks.VerifyRequest
	if !Decode(w, r, maxVerifyRequest, "", &req) {
		return
	}
	a, err := v.b.Request(r.Context(), req)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, a)
}

// runsLimit gives the query limit, at most verify.MaxLimit, or writes 400.
func runsLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		WriteError(w, http.StatusBadRequest, "limit is not a number")
		return 0, false
	}
	return min(n, verify.MaxLimit), true
}

func (v *VerifyRoutes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, ok := runsLimit(w, r)
	if !ok {
		return
	}
	page, err := v.b.List(r.Context(), verify.ListQuery{Repo: q.Get("repo"), State: q.Get("state"), After: q.Get("after"), Limit: limit})
	if err != nil {
		verifyFail(w, err)
		return
	}
	for i := range page.Runs {
		page.Runs[i] = visible(caller(r), page.Runs[i])
		page.Runs[i].Spans = nil
	}
	WriteJSON(w, http.StatusOK, page)
}

func waitParam(w http.ResponseWriter, r *http.Request, limit time.Duration) (time.Duration, bool) {
	v := r.URL.Query().Get("wait")
	if v == "" {
		return 0, true
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		WriteError(w, http.StatusBadRequest, "wait is not a duration")
		return 0, false
	}
	return min(d, limit), true
}

func (v *VerifyRoutes) get(w http.ResponseWriter, r *http.Request) {
	wait, ok := waitParam(w, r, maxRunWait)
	if !ok {
		return
	}
	run, err := v.b.Wait(r.Context(), r.PathValue("id"), wait)
	if err != nil {
		verifyFail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, visible(caller(r), run))
}

func (v *VerifyRoutes) readLog(w http.ResponseWriter, r *http.Request) {
	wait, ok := waitParam(w, r, maxLogWait)
	if !ok {
		return
	}
	var after, tail int64
	for name, to := range map[string]*int64{"after": &after, "tail": &tail} {
		if s := r.URL.Query().Get(name); s != "" {
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil || n < 0 {
				WriteError(w, http.StatusBadRequest, name+" is not a number")
				return
			}
			*to = n
		}
	}
	lg, err := v.b.ReadLog(r.Context(), r.PathValue("id"), after, tail, wait)
	if err != nil {
		verifyFail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, lg)
}

func (v *VerifyRoutes) leave(w http.ResponseWriter, r *http.Request) {
	v.b.Leave(r.PathValue("id"), r.PathValue("waiter"))
	w.WriteHeader(http.StatusNoContent)
}

func (v *VerifyRoutes) again(w http.ResponseWriter, r *http.Request) {
	var in checks.VerifyAgain
	if !Decode(w, r, 1<<10, "", &in) {
		return
	}
	a, err := v.b.Again(r.Context(), r.PathValue("id"), in)
	if err != nil {
		verifyFail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, a)
}

func (v *VerifyRoutes) cancel(w http.ResponseWriter, r *http.Request) {
	var none struct{}
	if !Decode(w, r, 1<<10, "", &none) {
		return
	}
	id := r.PathValue("id")
	ended, live := v.b.Live(id)
	if err := v.b.Cancel(id); err != nil {
		verifyFail(w, err)
		return
	}
	if live {
		select {
		case <-ended:
		case <-time.After(cancelWait):
		case <-r.Context().Done():
		}
	}
	run, err := v.b.Get(r.Context(), id)
	if err != nil {
		verifyFail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, visible(caller(r), run))
}

// stats serves GET /v1/verify/stats?days=7|30&org=.
func (v *VerifyRoutes) stats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days := 7
	if s := q.Get("days"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n != 7 && n != 30 {
			Fail(w, app.Refuse(app.Invalid, "Give days as 7 or 30."))
			return
		}
		days = n
	}
	s, err := v.b.Stats(r.Context(), days, strings.TrimSpace(q.Get("org")))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, s)
}

func (v *VerifyRoutes) load(w http.ResponseWriter, r *http.Request) {
	l := v.b.Load()
	if l.TakeRemote {
		l.Toolchains = v.b.Toolchains(r.Context())
		l.Installs = v.b.Installs(r.Context())
	}
	WriteJSON(w, http.StatusOK, l)
}
