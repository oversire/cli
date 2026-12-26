package verify

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/server"
)

const (
	maxRequest = 256 << 10
	maxRunWait = 60 * time.Second
	maxLogWait = 30 * time.Second
	cancelWait = 12 * time.Second // SIGTERM, then SIGKILL after 10 s
)

// Routes gives the /v1/verify routes.
func (b *Broker) Routes() []server.Route {
	// The callers of a loopback route and the home daemon, which passes the call of a browser on.
	write := func(h http.HandlerFunc) http.HandlerFunc {
		return server.RefuseDaemonUnlessHome(b.homeMachine, "Only an app or the home starts or stops a run of this machine.", h)
	}
	return []server.Route{
		{Pattern: "POST /v1/verify/runs", Access: server.LoopbackOnly, Handle: b.post},
		{Pattern: "GET /v1/verify/runs", Access: server.Member, Handle: b.list},
		{Pattern: "GET /v1/verify/runs/{id}", Access: server.Member, Handle: b.get},
		{Pattern: "GET /v1/verify/runs/{id}/log", Access: server.Member, Handle: b.readLog},
		{Pattern: "DELETE /v1/verify/runs/{id}/waiters/{waiter}", Access: server.LoopbackOnly, Handle: b.leave},
		{Pattern: "POST /v1/verify/runs/{id}/cancel", Access: server.Member, Handle: write(func(w http.ResponseWriter, r *http.Request) {
			// A run that this machine has in its queue stops here, also when another machine asked for it.
			b.mu.Lock()
			here := b.live[r.PathValue("id")] != nil
			b.mu.Unlock()
			if here {
				b.cancel(w, r)
				return
			}
			b.toRequester(b.cancel)(w, r)
		})},
		{Pattern: "POST /v1/verify/runs/{id}/again", Access: server.Member, Handle: write(b.toRequester(b.again))},
		{Pattern: "GET /v1/verify/machines", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			server.WriteJSON(w, http.StatusOK, b.Machines(r.Context()))
		}},
		{Pattern: "GET /v1/verify/stats", Access: server.Member, Handle: b.stats},
		{Pattern: "GET /v1/verify/load", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			l := b.Load()
			if l.TakeRemote {
				l.Toolchains = b.Toolchains(r.Context())
				l.Installs = b.Installs(r.Context())
			}
			server.WriteJSON(w, http.StatusOK, l)
		}},
	}
}

func (b *Broker) homeMachine() string {
	if b.home == nil {
		return ""
	}
	_, home := b.home.g.Info()
	return home
}

// toRequester passes a write on a run of another requester to the machine of the requester. Only that machine
// holds the run that it can stop, and the folder of the command.
func (b *Broker) toRequester(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		run, err := b.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			server.Fail(w, notFound(err))
			return
		}
		if b.place == nil || run.Requester == "" || run.Requester == b.o.Machine {
			next(w, r)
			return
		}
		r.URL.RawQuery = url.Values{"machine": {run.Requester}}.Encode()
		server.OnMember(b.place.g, cancelWait+callTimeout, next)(w, r)
	}
}

// view hides the command line from a caller that is not trusted and does not run the command.
func view(r *http.Request, run checks.VerifyRun) checks.VerifyRun {
	return visible(callerOf(r), run)
}

func (b *Broker) post(w http.ResponseWriter, r *http.Request) {
	var req checks.VerifyRequest
	if !server.Decode(w, r, maxRequest, "", &req) {
		return
	}
	a, err := b.Request(r.Context(), req)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, a)
}

func (b *Broker) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			server.WriteError(w, http.StatusBadRequest, "limit is not a number")
			return
		}
		limit = min(n, maxLimit)
	}
	page, err := b.List(r.Context(), ListQuery{Repo: q.Get("repo"), State: q.Get("state"), After: q.Get("after"), Limit: limit})
	if err != nil {
		server.Fail(w, notFound(err))
		return
	}
	for i := range page.Runs {
		page.Runs[i] = view(r, page.Runs[i])
		page.Runs[i].Spans = nil
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// notFound maps ErrNotFound to a 404 Refusal.
func notFound(err error) error {
	if err == ErrNotFound {
		return app.Refuse(app.NotFound, "%s", err.Error())
	}
	return err
}

func waitParam(w http.ResponseWriter, r *http.Request, limit time.Duration) (time.Duration, bool) {
	v := r.URL.Query().Get("wait")
	if v == "" {
		return 0, true
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		server.WriteError(w, http.StatusBadRequest, "wait is not a duration")
		return 0, false
	}
	return min(d, limit), true
}

func (b *Broker) get(w http.ResponseWriter, r *http.Request) {
	wait, ok := waitParam(w, r, maxRunWait)
	if !ok {
		return
	}
	run, err := b.Wait(r.Context(), r.PathValue("id"), wait)
	if err != nil {
		server.Fail(w, notFound(err))
		return
	}
	server.WriteJSON(w, http.StatusOK, view(r, run))
}

func (b *Broker) readLog(w http.ResponseWriter, r *http.Request) {
	wait, ok := waitParam(w, r, maxLogWait)
	if !ok {
		return
	}
	var after, tail int64
	for name, to := range map[string]*int64{"after": &after, "tail": &tail} {
		if v := r.URL.Query().Get(name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				server.WriteError(w, http.StatusBadRequest, name+" is not a number")
				return
			}
			*to = n
		}
	}
	lg, err := b.ReadLog(r.Context(), r.PathValue("id"), after, tail, wait)
	if err != nil {
		server.Fail(w, notFound(err))
		return
	}
	server.WriteJSON(w, http.StatusOK, lg)
}

func (b *Broker) leave(w http.ResponseWriter, r *http.Request) {
	b.Leave(r.PathValue("id"), r.PathValue("waiter"))
	w.WriteHeader(http.StatusNoContent)
}

func (b *Broker) again(w http.ResponseWriter, r *http.Request) {
	var in checks.VerifyAgain
	if !server.Decode(w, r, 1<<10, "", &in) {
		return
	}
	a, err := b.Again(r.Context(), r.PathValue("id"), in)
	if err != nil {
		server.Fail(w, notFound(err))
		return
	}
	server.WriteJSON(w, http.StatusOK, a)
}

func (b *Broker) cancel(w http.ResponseWriter, r *http.Request) {
	var none struct{}
	if !server.Decode(w, r, 1<<10, "", &none) {
		return
	}
	id := r.PathValue("id")
	b.mu.Lock()
	l := b.live[id]
	b.mu.Unlock()
	if err := b.Cancel(id); err != nil {
		server.Fail(w, notFound(err))
		return
	}
	if l != nil {
		select {
		case <-l.done:
		case <-time.After(cancelWait):
		case <-r.Context().Done():
		}
	}
	run, err := b.Get(r.Context(), id)
	if err != nil {
		server.Fail(w, notFound(err))
		return
	}
	server.WriteJSON(w, http.StatusOK, view(r, run))
}
