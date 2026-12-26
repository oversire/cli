package server

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/vendors"
)

const (
	ciWriteBody   = 16 << 20 // the most of the body of a write
	ciExplainBody = 4096
	ciWatchBody   = 8 << 10
	ciExplainWait = 60 * time.Second
)

// CI serves /v1/ci: the reads, the wait and the writes.
type CI struct {
	x    *ci.Index
	desk *ci.Desk
	logs *ci.Logs
}

// NewCI gives the routes of the index x.
func NewCI(x *ci.Index, desk *ci.Desk, logs *ci.Logs) *CI {
	return &CI{x: x, desk: desk, logs: logs}
}

// Routes gives the routes. A member daemon sends each request to home. A daemon credential is let in on a write: a
// member daemon forwards the request of its CLI with it.
func (c *CI) Routes(fwd *Forward) []Route {
	routes := []Route{
		{Pattern: "GET /v1/ci/status", Access: Member, Handle: c.status},
		{Pattern: "GET /v1/ci/wait", Access: Member, Handle: c.wait},
		{Pattern: "GET /v1/ci/runs", Access: Member, Handle: c.runs},
		{Pattern: "GET /v1/ci/runs/{id}", Access: Member, Handle: c.run},
		{Pattern: "GET /v1/ci/runs/{id}/failures", Access: Member, Handle: c.failures},
		{Pattern: "GET /v1/ci/jobs/{id}/log", Access: Member, Handle: c.log},
		{Pattern: "GET /v1/ci/workflows", Access: Member, Handle: c.workflows},
		{Pattern: "GET /v1/ci/stats", Access: Member, Handle: c.stats},
	}
	routes = append(routes, c.writes()...)
	for i := range routes {
		routes[i].Handle = fwd.Wrap(routes[i].Handle)
	}
	return routes
}

// writes gives the POST routes. Each one runs an app call.
func (c *CI) writes() []Route {
	run := func(in *checks.CIActionRequest, id string) error { in.Run = id; return nil }
	job := func(in *checks.CIActionRequest, id string) error {
		if in.Run == "" {
			return app.Refuse(app.Invalid, "Give the run of job %s.", id)
		}
		in.Job = id
		return nil
	}
	dispatch := func(in *checks.CIActionRequest, _ string) error {
		if in.Workflow == "" || in.Ref == "" {
			return app.Refuse(app.Invalid, "Give the workflow and the ref.")
		}
		return nil
	}
	return []Route{
		{Pattern: "POST /v1/ci/runs/{id}/rerun", Access: Member, Handle: c.write(ci.CallRerun, run)},
		{Pattern: "POST /v1/ci/jobs/{id}/rerun", Access: Member, Handle: c.write(ci.CallRerunJob, job)},
		{Pattern: "POST /v1/ci/runs/{id}/cancel", Access: Member, Handle: c.write(ci.CallCancel, run)},
		{Pattern: "POST /v1/ci/dispatch", Access: Member, Handle: c.write(ci.CallDispatch, dispatch)},
		{Pattern: "POST /v1/ci/runs/{id}/approve", Access: Member, Handle: c.write(ci.CallApprove, run)},
	}
}

// write is the handler of one write route. fill sets the {id} of the path, which wins over the body, and checks the body.
func (c *CI) write(name string, fill func(in *checks.CIActionRequest, id string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var in checks.CIActionRequest
		if !Decode(w, req, ciWriteBody, "", &in) {
			return
		}
		repo, err := ci.CheckRepo(in.Repo)
		if err == nil {
			err = fill(&in, req.PathValue("id"))
		}
		if err != nil {
			c.fail(w, err)
			return
		}
		in.Repo = repo
		res, err := c.desk.Write(req.Context(), WhoCalls(req, c.desk.Self()), name, in)
		c.reply(w, res, err)
	}
}

func (c *CI) fail(w http.ResponseWriter, err error) { ciFail(w, err, c.desk.SourceMachine()) }

// reply writes v, or the error of the call.
func (c *CI) reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		c.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

// ciFail writes the status of an error of a CI read or write. source is the machine of the source app.
func ciFail(w http.ResponseWriter, err error, source string) {
	var soon *ci.TooSoonError
	var refused *ci.RefusedCall
	var call *ci.CallError
	var vendor *vendors.Error
	switch {
	case errors.Is(err, vendors.ErrNotFound):
		WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, vendors.ErrRateLimited):
		WriteError(w, http.StatusTooManyRequests, err.Error())
	case errors.As(err, &vendor):
		WriteError(w, http.StatusBadGateway, err.Error())
	case errors.Is(err, ci.ErrUntracked):
		WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ci.ErrNoCIData):
		WriteError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, ci.ErrMissingCapability):
		WriteError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.As(err, &soon):
		w.Header().Set("Retry-After", strconv.Itoa(soon.Wait()))
		WriteError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		WriteError(w, http.StatusGatewayTimeout, "The daemon on "+source+" did not answer in time. Try again.")
	case errors.As(err, &refused) && refused.NotAllowed:
		WriteError(w, http.StatusUnprocessableEntity, refused.Summary)
	case errors.As(err, &refused):
		WriteError(w, http.StatusBadGateway, refused.Summary)
	case errors.As(err, &call):
		WriteError(w, call.Status, call.Text)
	default:
		Fail(w, err)
	}
}

// ciQuery reads the parameters of a request.
type ciQuery struct{ url.Values }

func (q ciQuery) repo() (string, error) { return ci.CheckRepo(q.Get("repo")) }

// intIn reads an integer from lo to hi. A missing parameter gives def.
func (q ciQuery) intIn(name string, def, lo, hi int) (int, error) {
	s := q.Get(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, app.Refuse(app.Invalid, "Give %s as a number from %d to %d.", name, lo, hi)
	}
	return n, nil
}

func (q ciQuery) flag(name string) bool {
	v := q.Get(name)
	return v == "1" || v == "true"
}

// attempt reads the repo and the attempt of a request for one run. No attempt is 0.
func (q ciQuery) attempt() (repo string, attempt int, err error) {
	if repo, err = q.repo(); err != nil {
		return "", 0, err
	}
	attempt, err = q.intIn("attempt", 0, 1, math.MaxInt32)
	return repo, attempt, err
}

// runQuery reads the filters of a list of runs.
func (q ciQuery) runQuery() (rq ci.RunQuery, err error) {
	if q.Get("repo") != "" { // no repo lists all tracked repos
		if rq.Repo, err = q.repo(); err != nil {
			return rq, err
		}
	}
	if rq.Limit, err = q.intIn("limit", ci.DefaultRuns, 1, ci.MaxRuns); err != nil {
		return rq, err
	}
	if rq.PR, err = q.intIn("pr", 0, 1, math.MaxInt32); err != nil {
		return rq, err
	}
	if rq.PR != 0 && rq.Repo == "" {
		return rq, app.Refuse(app.Invalid, "Give the repo with pr.")
	}
	rq.Branch, rq.SHA, rq.Workflow = q.Get("branch"), q.Get("sha"), q.Get("workflow")
	switch rq.State = checks.CIRollupState(q.Get("state")); rq.State {
	case "", checks.CIPending, checks.CIRunning, checks.CISuccess, checks.CIFailure, checks.CICancelled:
		return rq, nil
	}
	return rq, app.Refuse(app.Invalid, "Give state as pending, running, success, failure or cancelled.")
}

// waitQuery reads the parameters of GET /v1/ci/wait.
func (q ciQuery) waitQuery() (p ci.WaitQuery, err error) {
	if p.Repo, err = q.repo(); err != nil {
		return p, err
	}
	if p.Ref = q.Get("ref"); p.Ref == "" {
		return p, app.Refuse(app.Invalid, "Give the ref.")
	}
	timeout, err := q.intIn("timeout", 60, 1, 300)
	if err != nil {
		return p, err
	}
	settle, err := q.intIn("settle", 60, 0, 600)
	if err != nil {
		return p, err
	}
	if p.Until, err = checks.ParseCIWaitUntil(q.Get("until")); err != nil {
		return p, app.Refuse(app.Invalid, "%s", err)
	}
	p.Since, p.Workflows = q.Get("since"), q.Values["workflow"]
	p.Timeout, p.Settle = time.Duration(timeout)*time.Second, time.Duration(settle)*time.Second
	if s := q.Get("started"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return p, app.Refuse(app.Invalid, "Give started as Unix seconds.")
		}
		p.Started = time.Unix(n, 0)
	}
	return p, nil
}

func (c *CI) status(w http.ResponseWriter, req *http.Request) {
	q := ciQuery{req.URL.Query()}
	repo, err := q.repo()
	if err != nil {
		c.fail(w, err)
		return
	}
	roll, err := c.desk.Status(req.Context(), repo, q.Get("ref"), q.flag("fresh"))
	c.reply(w, roll, err)
}

func (c *CI) runs(w http.ResponseWriter, req *http.Request) {
	rq, err := ciQuery{req.URL.Query()}.runQuery()
	if err != nil {
		c.fail(w, err)
		return
	}
	page, err := c.x.Runs(rq)
	c.reply(w, page, err)
}

func (c *CI) run(w http.ResponseWriter, req *http.Request) {
	q := ciQuery{req.URL.Query()}
	repo, attempt, err := q.attempt()
	if err != nil {
		c.fail(w, err)
		return
	}
	ans, err := c.desk.Run(req.Context(), repo, req.PathValue("id"), attempt, q.flag("fresh"))
	c.reply(w, ans, err)
}

func (c *CI) failures(w http.ResponseWriter, req *http.Request) {
	repo, attempt, err := ciQuery{req.URL.Query()}.attempt()
	if err != nil {
		c.fail(w, err)
		return
	}
	ans, err := c.desk.Failures(req.Context(), repo, req.PathValue("id"), attempt)
	c.reply(w, ans, err)
}

func (c *CI) workflows(w http.ResponseWriter, req *http.Request) {
	q := ciQuery{req.URL.Query()}
	repo, err := q.repo()
	if err != nil {
		c.fail(w, err)
		return
	}
	wf, err := c.desk.Workflows(req.Context(), repo, q.flag("fresh"))
	c.reply(w, wf, err)
}

// wait is the long poll of ci.Index.Await. A caller that leaves gets no answer.
func (c *CI) wait(w http.ResponseWriter, req *http.Request) {
	p, err := ciQuery{req.URL.Query()}.waitQuery()
	if err != nil {
		c.fail(w, err)
		return
	}
	roll, ok, err := c.x.Await(req.Context(), p)
	if ok || err != nil {
		c.reply(w, roll, err)
	}
}

func (c *CI) log(w http.ResponseWriter, req *http.Request) {
	q := ciQuery{req.URL.Query()}
	repo, err := q.repo()
	var lines int
	if err == nil {
		lines, err = q.intIn("lines", ci.DefaultLines, 1, ci.MaxLogLines)
	}
	if err != nil {
		c.fail(w, err)
		return
	}
	view, err := c.logs.Get(req.Context(), repo, req.PathValue("id"), lines, q.flag("fresh"))
	c.reply(w, view, err)
}

// stats serves GET /v1/ci/stats?days=7|30&org=.
func (c *CI) stats(w http.ResponseWriter, req *http.Request) {
	q := ciQuery{req.URL.Query()}
	days := 7
	if v := q.Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n != 7 && n != 30 {
			c.fail(w, app.Refuse(app.Invalid, "Give days as 7 or 30."))
			return
		}
		days = n
	}
	s, err := c.desk.Stats(days, strings.TrimSpace(q.Get("org")), q.flag("report"))
	c.reply(w, s, err)
}
