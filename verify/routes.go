package verify

import (
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxRequest = 256 << 10
	maxRunWait = 60 * time.Second
	maxLogWait = 30 * time.Second
	cancelWait = 12 * time.Second // SIGTERM, then SIGKILL after 10 s
)

// Routes gives the /v1/verify routes.
func (b *Broker) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/verify/runs", Access: server.LoopbackOnly, Handle: b.post},
		{Pattern: "GET /v1/verify/runs", Access: server.Member, Handle: b.list},
		{Pattern: "GET /v1/verify/runs/{id}", Access: server.Member, Handle: b.get},
		{Pattern: "GET /v1/verify/runs/{id}/log", Access: server.Member, Handle: b.readLog},
		{Pattern: "DELETE /v1/verify/runs/{id}/waiters/{waiter}", Access: server.LoopbackOnly, Handle: b.leave},
		{Pattern: "POST /v1/verify/runs/{id}/cancel", Access: server.LoopbackOnly, Handle: b.cancel},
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

// view hides the command line from a caller that is not trusted and does not run the command.
func view(r *http.Request, run wire.VerifyRun) wire.VerifyRun {
	return visible(callerOf(r), run)
}

func (b *Broker) post(w http.ResponseWriter, r *http.Request) {
	var req wire.VerifyRequest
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
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// notFound maps ErrNotFound to a 404 Refusal.
func notFound(err error) error {
	if err == ErrNotFound {
		return server.Refuse(server.NotFound, "%s", err.Error())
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
	var after int64
	if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			server.WriteError(w, http.StatusBadRequest, "after is not a number")
			return
		}
		after = n
	}
	lg, err := b.ReadLog(r.Context(), r.PathValue("id"), after, wait)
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

func (b *Broker) cancel(w http.ResponseWriter, r *http.Request) {
	var none struct{}
	if !server.Decode(w, r, 1<<10, "", &none) {
		return
	}
	id := r.PathValue("id")
	if err := b.Cancel(id); err != nil {
		server.Fail(w, notFound(err))
		return
	}
	run, err := b.Wait(r.Context(), id, cancelWait)
	if err != nil {
		server.Fail(w, notFound(err))
		return
	}
	server.WriteJSON(w, http.StatusOK, view(r, run))
}
