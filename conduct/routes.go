package conduct

import (
	"context"
	"net/http"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const noDaemon = "Only an app or the CLI changes a run."

// Routes serves the conductor runs. Each route is for members and runs on home: a member daemon
// forwards the call (ci.Forward). A daemon of the group changes a run only for the CLI of its machine.
type Routes struct {
	e      *Engine
	fwd    *ci.Forward
	self   string // the machine of this daemon
	tokens func(ctx context.Context, f events.UsageSumFilter) (wire.TokenCounts, int, error)
}

// NewRoutes makes the routes. self is the machine of this daemon. tokens sums the usage rows of the
// events store (events.Store.UsageSum); the reads fill the tokens of the runs with it. nil fills nothing.
func NewRoutes(e *Engine, fwd *ci.Forward, self string, tokens func(ctx context.Context, f events.UsageSumFilter) (wire.TokenCounts, int, error)) *Routes {
	return &Routes{e: e, fwd: fwd, self: self, tokens: tokens}
}

func (rt *Routes) Routes() []server.Route {
	home := func(h http.HandlerFunc) http.HandlerFunc { return rt.fwd.Wrap(h) }
	write := func(pattern string, f func(string, server.Who) (wire.ConductRun, error)) server.Route {
		return server.Route{Pattern: pattern, Access: server.Member, Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(rt.change(f)))}
	}
	return []server.Route{
		{Pattern: "GET /v1/runs", Access: server.Member, Handle: home(rt.list)},
		{Pattern: "GET /v1/runs/{id}", Access: server.Member, Handle: home(rt.get)},
		write("POST /v1/runs/{id}/pause", rt.e.Pause),
		write("POST /v1/runs/{id}/resume", rt.e.Resume),
		write("POST /v1/runs/{id}/stop", rt.e.Stop),
	}
}

func (rt *Routes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	runs := rt.e.List(q.Get("open") == "1", q.Get("worker"))
	if err := rt.fillTokens(r.Context(), runs); err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, runs)
}

func (rt *Routes) get(w http.ResponseWriter, r *http.Request) {
	run, ok := rt.e.Get(r.PathValue("id"))
	if !ok {
		server.WriteError(w, http.StatusNotFound, "There is no run "+r.PathValue("id")+".")
		return
	}
	runs := []wire.ConductRun{run}
	if err := rt.fillTokens(r.Context(), runs); err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, runs[0])
}

// fillTokens sets Tokens of each run and of each worker that used tokens, on the read; the store keeps no tokens.
// The run counts the conductor since the start of the run, and each worker since its own start.
func (rt *Routes) fillTokens(ctx context.Context, runs []wire.ConductRun) error {
	if rt.tokens == nil {
		return nil
	}
	for i := range runs {
		r := &runs[i]
		var total wire.TokenCounts
		if r.Conductor.Session != "" {
			c, _, err := rt.tokens(ctx, events.UsageSumFilter{Session: r.Conductor.Session, Since: r.Started})
			if err != nil {
				return err
			}
			total = c
		}
		for j := range r.Tickets {
			w := &r.Tickets[j]
			f, ok := workerFilter(r, w)
			if !ok {
				continue
			}
			sum, _, err := rt.tokens(ctx, f)
			if err != nil {
				return err
			}
			if !sum.IsZero() {
				w.Tokens = &sum
			}
			total.Add(sum)
		}
		if !total.IsZero() {
			r.Tokens = &total
		}
	}
	return nil
}

// workerFilter selects the usage rows of a worker since its start, and tells if the worker has a session.
// A session worker is a root: its rows and the rows of its subagents. A subagent of the conductor has rows
// that carry the conductor session in session and the child id in subagent (usage/transcript.go).
func workerFilter(r *wire.ConductRun, w *wire.ConductWorker) (events.UsageSumFilter, bool) {
	if w.Started == nil {
		return events.UsageSumFilter{}, false
	}
	f := events.UsageSumFilter{Since: *w.Started}
	if w.Kind == wire.ConductSession {
		f.Session, f.Subagent = w.Session, "*"
	} else {
		f.Session, f.Subagent = r.Conductor.Session, w.Subagent
	}
	return f, f.Session != "" && f.Subagent != ""
}

// change runs a write on a run. The caller is the actor of the change.
func (rt *Routes) change(f func(string, server.Who) (wire.ConductRun, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		run, err := f(r.PathValue("id"), server.WhoCalls(r, rt.self))
		if err != nil {
			server.Fail(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, run)
	}
}
