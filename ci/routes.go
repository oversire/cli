package ci

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	defaultRuns = 30
	maxRuns     = 200
)

var (
	ErrMissingCapability = errors.New("the CI provider lacks the capability")
	ErrTooSoon           = errors.New("a fresh read ran lately")
)

// capabilityError tells that the CI of a repo lacks a capability.
type capabilityError struct{ ci, capability string }

func (e capabilityError) Error() string      { return e.ci + " has no " + e.capability + "." }
func (capabilityError) Is(target error) bool { return target == ErrMissingCapability }

// TooSoonError tells that a fresh read of the same thing ran less than a window ago.
type TooSoonError struct {
	retry, window time.Duration
	what          string
}

// Wait is the time to wait, in seconds.
func (e *TooSoonError) Wait() int { return int(math.Ceil(e.retry.Seconds())) }
func (e *TooSoonError) Error() string {
	return fmt.Sprintf("Wait %d s. OverSire fetched this %s %d s ago.", e.Wait(), e.what, int(e.window.Seconds())-e.Wait())
}
func (*TooSoonError) Is(target error) bool { return target == ErrTooSoon }

// Routes serves /v1/ci: the reads, the wait and the writes.
type Routes struct {
	x    *Index
	desk *Desk
	logs *Logs
	fwd  *Forward
}

func NewRoutes(x *Index, desk *Desk, logs *Logs, fwd *Forward) *Routes {
	return &Routes{x: x, desk: desk, logs: logs, fwd: fwd}
}

// Routes gives the routes. A member daemon sends each request to home.
func (r *Routes) Routes() []server.Route {
	routes := []server.Route{
		{Pattern: "GET /v1/ci/status", Access: server.Member, Handle: r.status},
		{Pattern: "GET /v1/ci/wait", Access: server.Member, Handle: r.wait},
		{Pattern: "GET /v1/ci/runs", Access: server.Member, Handle: r.runs},
		{Pattern: "GET /v1/ci/runs/{id}", Access: server.Member, Handle: r.run},
		{Pattern: "GET /v1/ci/runs/{id}/failures", Access: server.Member, Handle: r.failures},
		{Pattern: "GET /v1/ci/jobs/{id}/log", Access: server.Member, Handle: r.log},
		{Pattern: "GET /v1/ci/workflows", Access: server.Member, Handle: r.workflows},
		{Pattern: "GET /v1/ci/stats", Access: server.Member, Handle: r.stats},
	}
	routes = append(routes, r.writes()...)
	for i := range routes {
		routes[i].Handle = r.fwd.Wrap(routes[i].Handle)
	}
	return routes
}

// query reads the parameters of a request.
type query struct{ url.Values }

func (q query) repo() (string, error) { return CheckRepo(q.Get("repo")) }

// intIn reads an integer from lo to hi. A missing parameter gives def.
func (q query) intIn(name string, def, lo, hi int) (int, error) {
	s := q.Get(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, invalid("Give %s as a number from %d to %d.", name, lo, hi)
	}
	return n, nil
}

func (q query) flag(name string) bool {
	v := q.Get(name)
	return v == "1" || v == "true"
}

func (r *Routes) fail(w http.ResponseWriter, err error) { failWith(w, err, r.desk.SourceMachine()) }

// failWith writes the status of an error. source is the machine of the source app.
func failWith(w http.ResponseWriter, err error, source string) {
	var soon *TooSoonError
	var refused *RefusedCall
	var call *CallError
	var vendor *provider.Error
	switch {
	case errors.Is(err, provider.ErrNotFound):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, provider.ErrRateLimited):
		server.WriteError(w, http.StatusTooManyRequests, err.Error())
	case errors.As(err, &vendor):
		server.WriteError(w, http.StatusBadGateway, err.Error())
	case errors.Is(err, ErrUntracked):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrNoCIData):
		server.WriteError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, ErrMissingCapability):
		server.WriteError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.As(err, &soon):
		w.Header().Set("Retry-After", strconv.Itoa(soon.Wait()))
		server.WriteError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		server.WriteError(w, http.StatusGatewayTimeout, "The daemon on "+source+" did not answer in time. Try again.")
	case errors.As(err, &refused) && refused.NotAllowed:
		server.WriteError(w, http.StatusUnprocessableEntity, refused.Summary)
	case errors.As(err, &refused):
		server.WriteError(w, http.StatusBadGateway, refused.Summary)
	case errors.As(err, &call):
		server.WriteError(w, call.Status, call.Text)
	default:
		server.Fail(w, err)
	}
}

func (r *Routes) status(w http.ResponseWriter, req *http.Request) {
	q := query{req.URL.Query()}
	repo, err := q.repo()
	if err != nil {
		r.fail(w, err)
		return
	}
	roll, err := r.desk.Status(req.Context(), repo, q.Get("ref"), q.flag("fresh"))
	r.reply(w, roll, err)
}

// reply writes v, or the error of the call.
func (r *Routes) reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		r.fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, v)
}

// runQuery reads the filters of a list of runs.
func (q query) runQuery() (rq RunQuery, err error) {
	if q.Get("repo") != "" { // no repo lists all tracked repos
		if rq.Repo, err = q.repo(); err != nil {
			return rq, err
		}
	}
	if rq.Limit, err = q.intIn("limit", defaultRuns, 1, maxRuns); err != nil {
		return rq, err
	}
	if rq.PR, err = q.intIn("pr", 0, 1, math.MaxInt32); err != nil {
		return rq, err
	}
	if rq.PR != 0 && rq.Repo == "" {
		return rq, invalid("Give the repo with pr.")
	}
	rq.Branch, rq.SHA, rq.Workflow = q.Get("branch"), q.Get("sha"), q.Get("workflow")
	switch rq.State = wire.CIRollupState(q.Get("state")); rq.State {
	case "", wire.CIPending, wire.CIRunning, wire.CISuccess, wire.CIFailure, wire.CICancelled:
		return rq, nil
	}
	return rq, invalid("Give state as pending, running, success, failure or cancelled.")
}

func (r *Routes) runs(w http.ResponseWriter, req *http.Request) {
	rq, err := query{req.URL.Query()}.runQuery()
	if err != nil {
		r.fail(w, err)
		return
	}
	page, err := r.x.Runs(rq)
	r.reply(w, page, err)
}

// attempt reads the repo and the attempt of a request for one run. No attempt is 0.
func (q query) attempt() (repo string, attempt int, err error) {
	if repo, err = q.repo(); err != nil {
		return "", 0, err
	}
	attempt, err = q.intIn("attempt", 0, 1, math.MaxInt32)
	return repo, attempt, err
}

func (r *Routes) run(w http.ResponseWriter, req *http.Request) {
	q := query{req.URL.Query()}
	repo, attempt, err := q.attempt()
	if err != nil {
		r.fail(w, err)
		return
	}
	ans, err := r.desk.Run(req.Context(), repo, req.PathValue("id"), attempt, q.flag("fresh"))
	r.reply(w, ans, err)
}

func (r *Routes) failures(w http.ResponseWriter, req *http.Request) {
	repo, attempt, err := query{req.URL.Query()}.attempt()
	if err != nil {
		r.fail(w, err)
		return
	}
	ans, err := r.desk.Failures(req.Context(), repo, req.PathValue("id"), attempt)
	r.reply(w, ans, err)
}

func (r *Routes) workflows(w http.ResponseWriter, req *http.Request) {
	q := query{req.URL.Query()}
	repo, err := q.repo()
	if err != nil {
		r.fail(w, err)
		return
	}
	wf, err := r.desk.Workflows(req.Context(), repo, q.flag("fresh"))
	r.reply(w, wf, err)
}

// waitQuery reads the parameters of GET /v1/ci/wait.
func (q query) waitQuery(now time.Time) (p WaitQuery, err error) {
	if p.Repo, err = q.repo(); err != nil {
		return p, err
	}
	if p.Ref = q.Get("ref"); p.Ref == "" {
		return p, invalid("Give the ref.")
	}
	timeout, err := q.intIn("timeout", 60, 1, 300)
	if err != nil {
		return p, err
	}
	settle, err := q.intIn("settle", 60, 0, 600)
	if err != nil {
		return p, err
	}
	if p.Until, err = wire.ParseCIWaitUntil(q.Get("until")); err != nil {
		return p, invalid("%s", err)
	}
	p.Since, p.Workflows = q.Get("since"), q.Values["workflow"]
	p.Timeout, p.Settle, p.Started = time.Duration(timeout)*time.Second, time.Duration(settle)*time.Second, now
	if s := q.Get("started"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return p, invalid("Give started as Unix seconds.")
		}
		p.Started = time.Unix(n, 0)
	}
	return p, nil
}

// wait is the long poll of Index.Await. A caller that leaves gets no answer.
func (r *Routes) wait(w http.ResponseWriter, req *http.Request) {
	p, err := query{req.URL.Query()}.waitQuery(r.x.now())
	if err != nil {
		r.fail(w, err)
		return
	}
	roll, ok, err := r.x.Await(req.Context(), p)
	if ok || err != nil {
		r.reply(w, roll, err)
	}
}

func (r *Routes) log(w http.ResponseWriter, req *http.Request) {
	q := query{req.URL.Query()}
	repo, err := q.repo()
	var lines int
	if err == nil {
		lines, err = q.intIn("lines", defaultLines, 1, maxLogLines)
	}
	if err != nil {
		r.fail(w, err)
		return
	}
	view, err := r.logs.Get(req.Context(), repo, req.PathValue("id"), lines, q.flag("fresh"))
	r.reply(w, view, err)
}

// stats serves GET /v1/ci/stats?days=7|30&org=.
func (r *Routes) stats(w http.ResponseWriter, req *http.Request) {
	q := query{req.URL.Query()}
	days := 7
	if v := q.Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n != 7 && n != 30 {
			r.fail(w, invalid("Give days as 7 or 30."))
			return
		}
		days = n
	}
	s, err := r.desk.Stats(days, strings.TrimSpace(q.Get("org")), q.flag("report"))
	r.reply(w, s, err)
}
