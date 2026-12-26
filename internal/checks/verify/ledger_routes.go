package verify

import (
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/checks"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
)

// LedgerRoutes are the routes of the home ledger. A member daemon forwards a call from its own loopback to home.
type LedgerRoutes struct {
	l     *Ledger
	fwd   *webserver.Forward
	self  func() string
	clock func() time.Time
}

// NewLedgerRoutes makes the routes. self gives the name of this machine, for a loopback caller.
func NewLedgerRoutes(l *Ledger, fwd *webserver.Forward, self func() string, clock func() time.Time) *LedgerRoutes {
	if clock == nil {
		clock = time.Now
	}
	return &LedgerRoutes{l: l, fwd: fwd, self: self, clock: clock}
}

func (lr *LedgerRoutes) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/verify/ledger/claim", Access: server.Member, Handle: lr.fwd.Wrap(lr.claim)},
		{Pattern: "PUT /v1/verify/ledger/runs/{id}", Access: server.Member, Handle: lr.fwd.Wrap(lr.put)},
		{Pattern: "GET /v1/verify/ledger/runs/{id}", Access: server.Member, Handle: lr.fwd.Wrap(lr.get)},
		{Pattern: "GET /v1/verify/ledger/runs", Access: server.Member, Handle: lr.fwd.Wrap(lr.list)},
	}
}

// visible hides the command line from a caller that is not trusted and does not run the command.
func visible(c server.Caller, run checks.VerifyRun) checks.VerifyRun {
	if c.Trusted() || c.Machine != "" && c.Machine == run.Machine {
		return run
	}
	return run.Summary()
}

func callerOf(r *http.Request) server.Caller {
	c, _ := server.CallerFrom(r.Context())
	return c
}

// machine gives the machine of a loopback or daemon caller. An app gives "".
func (lr *LedgerRoutes) machine(c server.Caller) string {
	switch {
	case c.Loopback:
		return lr.self()
	case c.IsDaemon():
		return c.Machine
	}
	return ""
}

func (lr *LedgerRoutes) claim(w http.ResponseWriter, r *http.Request) {
	var c checks.VerifyClaim
	if !server.Decode(w, r, maxRequest, "", &c) {
		return
	}
	caller := callerOf(r)
	if m := lr.machine(caller); m == "" || !caller.Loopback && m != c.Machine {
		server.WriteError(w, http.StatusForbidden, "Only the machine of the claim can make it.")
		return
	}
	if c.Key == "" || c.Machine == "" {
		server.WriteError(w, http.StatusBadRequest, "The claim needs a key and a machine.")
		return
	}
	a, err := lr.l.Claim(r.Context(), c, lr.clock())
	if err != nil {
		server.Fail(w, err)
		return
	}
	if a.Run != nil {
		v := visible(caller, *a.Run)
		a.Run = &v
	}
	server.WriteJSON(w, http.StatusOK, a)
}

func (lr *LedgerRoutes) put(w http.ResponseWriter, r *http.Request) {
	var run checks.VerifyRun
	if !server.Decode(w, r, maxRequest, "", &run) {
		return
	}
	id := r.PathValue("id")
	if run.ID != id || run.Machine == "" {
		server.WriteError(w, http.StatusBadRequest, "The record does not fit the run id.")
		return
	}
	m := lr.machine(callerOf(r))
	if m == "" {
		server.WriteError(w, http.StatusForbidden, "Only a daemon can write a run.")
		return
	}
	machine, claimed, found, err := lr.l.Owners(r.Context(), id)
	if err != nil {
		server.Fail(w, err)
		return
	}
	if !found {
		machine, claimed = run.Machine, run.Requester
	}
	if m != machine && m != claimed {
		server.WriteError(w, http.StatusForbidden, "Only the machine of the run can write it.")
		return
	}
	if err := lr.l.Merge(r.Context(), run); err != nil {
		server.Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (lr *LedgerRoutes) get(w http.ResponseWriter, r *http.Request) {
	wait, ok := waitParam(w, r, maxRunWait)
	if !ok {
		return
	}
	id := r.PathValue("id")
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		changed := lr.l.Changes()
		run, err := lr.l.Get(r.Context(), id)
		if err != nil {
			server.Fail(w, notFound(err))
			return
		}
		if run.State.Done() || wait <= 0 {
			server.WriteJSON(w, http.StatusOK, visible(callerOf(r), run))
			return
		}
		select {
		case <-changed:
		case <-t.C:
			server.WriteJSON(w, http.StatusOK, visible(callerOf(r), run))
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (lr *LedgerRoutes) list(w http.ResponseWriter, r *http.Request) {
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
	page, err := lr.l.List(r.Context(), ListQuery{Repo: q.Get("repo"), Tree: q.Get("tree"), Key: q.Get("key"), State: q.Get("state"), After: q.Get("after"), Limit: limit})
	if err != nil {
		server.Fail(w, notFound(err))
		return
	}
	c := callerOf(r)
	for i := range page.Runs {
		page.Runs[i] = visible(c, page.Runs[i])
	}
	server.WriteJSON(w, http.StatusOK, page)
}
