package conduct

import (
	"net/http"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const noDaemon = "Only an app or the CLI changes a run."

// Routes serves the conductor runs. Each route is for members and runs on home: a member daemon
// forwards the call (ci.Forward). A daemon of the group changes a run only for the CLI of its machine.
type Routes struct {
	e    *Engine
	fwd  *ci.Forward
	self string // the machine of this daemon
}

func NewRoutes(e *Engine, fwd *ci.Forward, self string) *Routes {
	return &Routes{e: e, fwd: fwd, self: self}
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
	server.WriteJSON(w, http.StatusOK, rt.e.List(q.Get("open") == "1", q.Get("worker")))
}

func (rt *Routes) get(w http.ResponseWriter, r *http.Request) {
	run, ok := rt.e.Get(r.PathValue("id"))
	if !ok {
		server.WriteError(w, http.StatusNotFound, "There is no run "+r.PathValue("id")+".")
		return
	}
	server.WriteJSON(w, http.StatusOK, run)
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
