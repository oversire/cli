package conduct

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const noDaemon = "Only an app or the CLI changes a run."

// maxBody is the largest body of the run routes: a start with 500 tickets.
const maxBody = 1 << 20

// launchTTL is how long the order of a launched conductor stays valid.
const launchTTL = 30 * time.Minute

// Routes serves the conductor runs. Each route is for members and runs on home: a member daemon
// forwards the call (server.Forward). A daemon of the group changes a run only for the CLI of its machine.
type Routes struct {
	e      *Engine
	fwd    *webserver.Forward
	self   string // the machine of this daemon
	tokens func(ctx context.Context, f usage.UsageSumFilter) (wire.TokenCounts, int, error)
	pick   Picker                                // gives the runtime of a launched conductor
	launch Launcher                              // starts it
	group  interface{ Info() (id, home string) } // names home, which may send a launch here
	agents func() ([]wire.AgentView, error)      // the agent definitions, for a dry run with session workers
	root   func(project string) string           // the workspace folder of a project, for a launch with no root
}

// Launcher starts a session on a runtime of this machine (orders.Runner).
type Launcher interface {
	Launch(ctx context.Context, rt string, o runtime.Order, r wire.LaunchRequest) (runtime.Started, error)
}

// Picker gives the runtime of a new session (runtime.Registry).
type Picker interface {
	Pick(ctx context.Context, id string) (string, error)
}

// NewRoutes makes the routes. self is the machine of this daemon. tokens sums the usage rows of the
// events store (events.Store.UsageSum); the reads fill the tokens of the runs with it. nil fills nothing.
func NewRoutes(e *Engine, fwd *webserver.Forward, self string, tokens func(ctx context.Context, f usage.UsageSumFilter) (wire.TokenCounts, int, error)) *Routes {
	return &Routes{e: e, fwd: fwd, self: self, tokens: tokens}
}

// WithLaunch lets an app launch the conductor session (POST /v1/runs with launch): pick gives the runtime of the
// sessions of this machine, and launch starts the session there. Without it, a launch gets 503. group names home
// (group.Store): home sends the launch of a run whose conductor is on this machine.
func (rt *Routes) WithLaunch(pick Picker, launch Launcher, group interface{ Info() (id, home string) }) *Routes {
	rt.pick, rt.launch, rt.group = pick, launch, group
	return rt
}

// WithRoots gives the workspace folder of a project, for a launch with no root: a web page knows no folder.
func (rt *Routes) WithRoots(root func(project string) string) *Routes {
	rt.root = root
	return rt
}

// WithAgents gives the agent definitions of this daemon (agents.Catalog.List) for the dry run of a run with
// session workers. The preview then names them.
func (rt *Routes) WithAgents(list func() ([]wire.AgentView, error)) *Routes {
	rt.agents = list
	return rt
}

func (rt *Routes) Routes() []server.Route {
	home := func(h http.HandlerFunc) http.HandlerFunc { return rt.fwd.Wrap(h) }
	write := func(pattern string, f func(string, server.Who) (wire.ConductRun, error)) server.Route {
		return server.Route{Pattern: pattern, Access: server.Member, Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(rt.change(f)))}
	}
	return []server.Route{
		{Pattern: "GET /v1/runs", Access: server.Member, Handle: home(rt.list)},
		{Pattern: "GET /v1/runs/{id}", Access: server.Member, Handle: home(rt.get)},
		{Pattern: "POST /v1/runs", Access: server.Member, Handle: rt.start},
		write("POST /v1/runs/{id}/pause", rt.e.Pause),
		write("POST /v1/runs/{id}/resume", rt.e.Resume),
		write("POST /v1/runs/{id}/stop", rt.e.Stop),
		{Pattern: "POST /v1/runs/{id}/next", Access: server.Member, Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(rt.next))},
		{Pattern: "PATCH /v1/runs/{id}/workers/{key}", Access: server.Member, Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(rt.patch))},
		{Pattern: "POST /v1/runs/{id}/workers/{key}/report", Access: server.Member, Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(rt.report))},
		{Pattern: "POST /v1/runs/{id}/workers/{key}/merge", Access: server.Member, Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(rt.merge))},
		{Pattern: "POST /v1/runs/{id}/finish", Access: server.Member, Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(rt.finish))},
	}
}

func (rt *Routes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	runs := rt.e.List(q.Get("open") == "1", q.Get("worker"))
	if err := rt.fillTokens(r.Context(), runs); err != nil {
		server.Fail(w, err)
		return
	}
	rt.fillForecast(runs)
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
	rt.fillForecast(runs)
	server.WriteJSON(w, http.StatusOK, runs[0])
}

// fillForecast sets Forecast of each run on the read; the store keeps no forecast.
func (rt *Routes) fillForecast(runs []wire.ConductRun) {
	for i := range runs {
		runs[i].Forecast = rt.e.forecastOf(&runs[i])
	}
}

// start answers POST /v1/runs. A launch starts the conductor on this machine: it does not go to home. Each other
// start runs on home, so a member forwards it: post answers 201 with the run, or 200 with the preview of a dry run.
// A daemon changes a run only for the CLI of its machine, and home also sends a launch here.
func (rt *Routes) start(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		server.WriteError(w, http.StatusBadRequest, "The body is too large or unreadable.")
		return
	}
	var s wire.ConductStart
	if err := wire.Decode(body, &s); err != nil {
		server.WriteError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	if c, _ := server.CallerFrom(r.Context()); c.IsDaemon() && server.ForwardedVia(r) == "" && (!s.Launch || !rt.isHome(c.Machine)) {
		server.WriteError(w, http.StatusForbidden, noDaemon)
		return
	}
	if !s.Launch {
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		rt.fwd.Wrap(rt.post)(w, r)
		return
	}
	if s.DryRun {
		server.WriteError(w, http.StatusBadRequest, "A dry run does not launch the conductor.")
		return
	}
	rt.launchConductor(w, r, s)
}

// post is the start and the dry run on home.
func (rt *Routes) post(w http.ResponseWriter, r *http.Request) {
	var s wire.ConductStart
	if !server.Decode(w, r, maxBody, "bad json: ", &s) {
		return
	}
	if !s.DryRun {
		run, err := rt.e.Start(s, server.WhoCalls(r, rt.self))
		if err != nil {
			server.Fail(w, err)
			return
		}
		server.WriteJSON(w, http.StatusCreated, run)
		return
	}
	server.WriteJSON(w, http.StatusOK, rt.preview(s))
}

// preview gives the plan of a start. It names the agents of this daemon for session workers.
func (rt *Routes) preview(s wire.ConductStart) wire.ConductPreview {
	p := rt.e.Preview(s)
	if s.Workers == wire.ConductSession && rt.agents != nil {
		if list, err := rt.agents(); err == nil {
			for _, a := range list {
				p.Agents = append(p.Agents, a.Def.Name)
			}
		}
	}
	return p
}

func (rt *Routes) isHome(machine string) bool {
	if rt.group == nil {
		return false
	}
	_, home := rt.group.Info()
	return machine == home
}

func (rt *Routes) launchConductor(w http.ResponseWriter, r *http.Request, s wire.ConductStart) {
	out, code, err := rt.launchHere(r.Context(), s)
	if err != nil {
		server.WriteError(w, code, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusAccepted, out)
}

// launchHere starts the conductor session of a launch on this machine, with the prompt that tells it to run the
// start itself. The daemon saves no run: the record appears when the conductor runs the start. code is the HTTP
// status of an error.
func (rt *Routes) launchHere(ctx context.Context, s wire.ConductStart) (out wire.ConductLaunched, code int, err error) {
	if s.Machine != rt.self {
		return out, http.StatusConflict, fmt.Errorf("Send the launch to the daemon of %s.", s.Machine)
	}
	if rt.pick == nil || rt.launch == nil {
		return out, http.StatusServiceUnavailable, errors.New("This daemon cannot start a session.")
	}
	if s.Root == "" && rt.root != nil {
		s.Root = rt.root(s.Scope.Project)
	}
	if s.Root == "" {
		return out, http.StatusConflict, fmt.Errorf("The project %s has no workspace root. Set it in Settings › Projects.", s.Scope.Project)
	}
	s.Root = settings.Expand(s.Root)
	rtID, err := rt.pick.Pick(ctx, "")
	if err != nil {
		return out, http.StatusServiceUnavailable, err
	}
	id := RunID(s.Scope)
	order := runtime.Order{ID: "conduct-" + id + "-" + wire.RandomHex(4), ExpiresAt: rt.e.clock().Add(launchTTL)}
	st, err := rt.launch.Launch(ctx, rtID, order, wire.LaunchRequest{Key: "conduct:" + id, InPlace: true, Repo: s.Root,
		Agent: s.Conductor.Harness, Model: s.Conductor.Model, Prompt: ConductorPrompt(s)})
	if err != nil {
		return out, http.StatusBadGateway, err
	}
	return wire.ConductLaunched{Scope: s.Scope, Machine: rt.self, Session: cmp.Or(st.PaneKey, st.Session.ID), Key: "conduct:" + id}, 0, nil
}

func (rt *Routes) next(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		server.WriteError(w, http.StatusBadRequest, "The body is too large or unreadable.")
		return
	}
	var req wire.ConductNextRequest
	if err = wire.Decode(body, &req); len(bytes.TrimSpace(body)) > 0 && err != nil {
		server.WriteError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	out, err := rt.e.Next(r.Context(), r.PathValue("id"), req, server.WhoCalls(r, rt.self))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, out)
}

func (rt *Routes) patch(w http.ResponseWriter, r *http.Request) {
	var p wire.ConductWorkerPatch
	if !server.Decode(w, r, maxBody, "bad json: ", &p) {
		return
	}
	run, err := rt.e.PatchWorker(r.PathValue("id"), r.PathValue("key"), p, server.WhoCalls(r, rt.self))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, run)
}

func (rt *Routes) report(w http.ResponseWriter, r *http.Request) {
	var rep wire.ConductReport
	if !server.Decode(w, r, maxBody, "bad json: ", &rep) {
		return
	}
	run, err := rt.e.Report(r.PathValue("id"), r.PathValue("key"), rep, server.WhoCalls(r, rt.self))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, run)
}

// merge answers POST /v1/runs/{id}/workers/{key}/merge: the CLI of the conductor merges with git, then posts
// the result.
func (rt *Routes) merge(w http.ResponseWriter, r *http.Request) {
	var m wire.ConductMerge
	if !server.Decode(w, r, maxBody, "bad json: ", &m) {
		return
	}
	run, err := rt.e.Merged(r.PathValue("id"), r.PathValue("key"), m, server.WhoCalls(r, rt.self))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, run)
}

// finish answers POST /v1/runs/{id}/finish: the start of the finish, then its end.
func (rt *Routes) finish(w http.ResponseWriter, r *http.Request) {
	var f wire.ConductFinish
	if !server.Decode(w, r, maxBody, "bad json: ", &f) {
		return
	}
	run, err := rt.e.Finished(r.PathValue("id"), f, server.WhoCalls(r, rt.self))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, run)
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
			c, _, err := rt.tokens(ctx, usage.UsageSumFilter{Session: r.Conductor.Session, Since: r.Started})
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
// that carry the conductor session in session and the child id in subagent (internal/usage/transcript).
func workerFilter(r *wire.ConductRun, w *wire.ConductWorker) (usage.UsageSumFilter, bool) {
	if w.Started == nil {
		return usage.UsageSumFilter{}, false
	}
	f := usage.UsageSumFilter{Since: *w.Started}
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
