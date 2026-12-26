package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"os"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/usage"
)

const noConductWrite = "Only an app or the CLI changes a run."

// maxConductBody is the largest body of the run routes: a start with 500 tickets.
const maxConductBody = 1 << 20

// ConductRoutes serves the conductor runs. Each route is for members and runs on home: a member daemon
// forwards the call (Forward). A daemon of the group changes a run only for the CLI of its machine.
type ConductRoutes struct {
	e       *conduct.Engine
	starter *conduct.Starter
	fwd     *Forward
	self    string // the machine of this daemon
	tokens  func(ctx context.Context, f usage.UsageSumFilter) (usage.TokenCounts, int, error)
	group   interface{ Info() (id, home string) } // names home, which may send a launch here
}

// NewConductRoutes makes the routes. self is the machine of this daemon. tokens sums the usage rows of the
// events store (events.Store.UsageSum); the reads fill the tokens of the runs with it. nil fills nothing.
func NewConductRoutes(e *conduct.Engine, starter *conduct.Starter, fwd *Forward, self string,
	tokens func(ctx context.Context, f usage.UsageSumFilter) (usage.TokenCounts, int, error)) *ConductRoutes {
	return &ConductRoutes{e: e, starter: starter, fwd: fwd, self: self, tokens: tokens}
}

// WithHome names home (group.Store): home sends the launch of a run whose conductor is on this machine.
func (rt *ConductRoutes) WithHome(group interface{ Info() (id, home string) }) *ConductRoutes {
	rt.group = group
	return rt
}

func (rt *ConductRoutes) Routes() []Route {
	home := func(h http.HandlerFunc) http.HandlerFunc { return rt.fwd.Wrap(h) }
	write := func(pattern string, f func(string, event.Actor) (conduct.ConductRun, error)) Route {
		return Route{Pattern: pattern, Access: Member, Handle: RefuseDaemonUnlessForwarded(noConductWrite, home(rt.change(f)))}
	}
	return []Route{
		{Pattern: "GET /v1/runs", Access: Member, Handle: home(rt.list)},
		{Pattern: "GET /v1/runs/{id}", Access: Member, Handle: home(rt.get)},
		{Pattern: "POST /v1/runs", Access: Member, Handle: rt.start},
		write("POST /v1/runs/{id}/pause", rt.e.Pause),
		write("POST /v1/runs/{id}/resume", rt.e.Resume),
		write("POST /v1/runs/{id}/stop", rt.e.Stop),
		{Pattern: "POST /v1/runs/{id}/next", Access: Member, Handle: RefuseDaemonUnlessForwarded(noConductWrite, home(rt.next))},
		{Pattern: "PATCH /v1/runs/{id}/workers/{key}", Access: Member, Handle: RefuseDaemonUnlessForwarded(noConductWrite, home(rt.patch))},
		{Pattern: "POST /v1/runs/{id}/workers/{key}/report", Access: Member, Handle: RefuseDaemonUnlessForwarded(noConductWrite, home(rt.report))},
		{Pattern: "POST /v1/runs/{id}/workers/{key}/merge", Access: Member, Handle: RefuseDaemonUnlessForwarded(noConductWrite, home(rt.merge))},
		{Pattern: "POST /v1/runs/{id}/finish", Access: Member, Handle: RefuseDaemonUnlessForwarded(noConductWrite, home(rt.finish))},
	}
}

func (rt *ConductRoutes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	runs := rt.e.List(q.Get("open") == "1", q.Get("worker"))
	if err := rt.fillTokens(r.Context(), runs); err != nil {
		Fail(w, err)
		return
	}
	rt.fillForecast(runs)
	WriteJSON(w, http.StatusOK, runs)
}

func (rt *ConductRoutes) get(w http.ResponseWriter, r *http.Request) {
	run, ok := rt.e.Get(r.PathValue("id"))
	if !ok {
		WriteError(w, http.StatusNotFound, "There is no run "+r.PathValue("id")+".")
		return
	}
	runs := []conduct.ConductRun{run}
	if err := rt.fillTokens(r.Context(), runs); err != nil {
		Fail(w, err)
		return
	}
	rt.fillForecast(runs)
	WriteJSON(w, http.StatusOK, runs[0])
}

// fillForecast sets Forecast of each run on the read; the store keeps no forecast.
func (rt *ConductRoutes) fillForecast(runs []conduct.ConductRun) {
	for i := range runs {
		runs[i].Forecast = rt.e.ForecastOf(&runs[i])
	}
}

// start answers POST /v1/runs. A launch starts the conductor on this machine: it does not go to home. Each other
// start runs on home, so a member forwards it: post answers 201 with the run, or 200 with the preview of a dry run.
// A daemon changes a run only for the CLI of its machine, and home also sends a launch here.
func (rt *ConductRoutes) start(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxConductBody+1))
	if err != nil || len(body) > maxConductBody {
		WriteError(w, http.StatusBadRequest, "The body is too large or unreadable.")
		return
	}
	var s conduct.ConductStart
	if err := app.Decode(body, &s); err != nil {
		WriteError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	if c, _ := CallerFrom(r.Context()); c.IsDaemon() && ForwardedVia(r) == "" && (!s.Launch || !rt.isHome(c.Machine)) {
		WriteError(w, http.StatusForbidden, noConductWrite)
		return
	}
	if !s.Launch {
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		rt.fwd.Wrap(rt.post)(w, r)
		return
	}
	if s.DryRun {
		WriteError(w, http.StatusBadRequest, "A dry run does not launch the conductor.")
		return
	}
	rt.launchConductor(w, r, s)
}

// post is the start and the dry run on home.
func (rt *ConductRoutes) post(w http.ResponseWriter, r *http.Request) {
	var s conduct.ConductStart
	if !Decode(w, r, maxConductBody, "bad json: ", &s) {
		return
	}
	if !s.DryRun {
		run, err := rt.e.Start(s, WhoCalls(r, rt.self))
		if err != nil {
			Fail(w, err)
			return
		}
		WriteJSON(w, http.StatusCreated, run)
		return
	}
	WriteJSON(w, http.StatusOK, rt.starter.Preview(s))
}

func (rt *ConductRoutes) isHome(machine string) bool {
	if rt.group == nil {
		return false
	}
	_, home := rt.group.Info()
	return machine == home
}

func (rt *ConductRoutes) launchConductor(w http.ResponseWriter, r *http.Request, s conduct.ConductStart) {
	out, kind, err := rt.starter.Launch(r.Context(), s)
	if err != nil {
		code := http.StatusBadGateway // the runtime did not start the session
		if kind != 0 {
			code = Status(kind)
		}
		WriteError(w, code, err.Error())
		return
	}
	WriteJSON(w, http.StatusAccepted, out)
}

func (rt *ConductRoutes) next(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxConductBody+1))
	if err != nil || len(body) > maxConductBody {
		WriteError(w, http.StatusBadRequest, "The body is too large or unreadable.")
		return
	}
	var req conduct.ConductNextRequest
	if err = app.Decode(body, &req); len(bytes.TrimSpace(body)) > 0 && err != nil {
		WriteError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	out, err := rt.e.Next(r.Context(), r.PathValue("id"), req, WhoCalls(r, rt.self))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

func (rt *ConductRoutes) patch(w http.ResponseWriter, r *http.Request) {
	var p conduct.ConductWorkerPatch
	if !Decode(w, r, maxConductBody, "bad json: ", &p) {
		return
	}
	run, err := rt.e.PatchWorker(r.PathValue("id"), r.PathValue("key"), p, WhoCalls(r, rt.self))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, run)
}

func (rt *ConductRoutes) report(w http.ResponseWriter, r *http.Request) {
	var rep conduct.ConductReport
	if !Decode(w, r, maxConductBody, "bad json: ", &rep) {
		return
	}
	run, err := rt.e.Report(r.PathValue("id"), r.PathValue("key"), rep, WhoCalls(r, rt.self))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, run)
}

// merge answers POST /v1/runs/{id}/workers/{key}/merge: the CLI of the conductor merges with git, then posts
// the result.
func (rt *ConductRoutes) merge(w http.ResponseWriter, r *http.Request) {
	var m conduct.ConductMerge
	if !Decode(w, r, maxConductBody, "bad json: ", &m) {
		return
	}
	run, err := rt.e.Merged(r.PathValue("id"), r.PathValue("key"), m, WhoCalls(r, rt.self))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, run)
}

// finish answers POST /v1/runs/{id}/finish: the start of the finish, then its end.
func (rt *ConductRoutes) finish(w http.ResponseWriter, r *http.Request) {
	var f conduct.ConductFinish
	if !Decode(w, r, maxConductBody, "bad json: ", &f) {
		return
	}
	run, err := rt.e.Finished(r.PathValue("id"), f, WhoCalls(r, rt.self))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, run)
}

// fillTokens sets Tokens of each run and of each worker that used tokens, on the read; the store keeps no tokens.
// The run counts the conductor since the start of the run, and each worker since its own start.
func (rt *ConductRoutes) fillTokens(ctx context.Context, runs []conduct.ConductRun) error {
	if rt.tokens == nil {
		return nil
	}
	for i := range runs {
		r := &runs[i]
		var total usage.TokenCounts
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
func workerFilter(r *conduct.ConductRun, w *conduct.ConductWorker) (usage.UsageSumFilter, bool) {
	if w.Started == nil {
		return usage.UsageSumFilter{}, false
	}
	f := usage.UsageSumFilter{Since: *w.Started}
	if w.Kind == conduct.ConductSession {
		f.Session, f.Subagent = w.Session, "*"
	} else {
		f.Session, f.Subagent = r.Conductor.Session, w.Subagent
	}
	return f, f.Session != "" && f.Subagent != ""
}

// change runs a write on a run. The caller is the actor of the change.
func (rt *ConductRoutes) change(f func(string, event.Actor) (conduct.ConductRun, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		run, err := f(r.PathValue("id"), WhoCalls(r, rt.self))
		if err != nil {
			Fail(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, run)
	}
}

// ConductRemoteRoutes serves the parts of a run that go between the daemons of the group. They run in each daemon.
type ConductRemoteRoutes struct {
	Log *slog.Logger

	rm *conduct.Remote
}

func NewConductRemoteRoutes(rm *conduct.Remote) *ConductRemoteRoutes {
	return &ConductRemoteRoutes{Log: slog.Default(), rm: rm}
}

// Routes gives the routes that run in each daemon. The worker routes are the protocol of the daemons: the loopback
// routes start a worker on another machine and copy a worker branch back.
func (rt *ConductRemoteRoutes) Routes() []Route {
	daemon := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if c, _ := CallerFrom(r.Context()); !c.IsDaemon() {
				WriteError(w, http.StatusForbidden, "Only a daemon of the group can call this route.")
				return
			}
			next(w, r)
		}
	}
	return []Route{
		{Pattern: "POST /v1/conduct/workers", Access: Member, Handle: daemon(rt.startHere)},
		{Pattern: "GET /v1/conduct/git/{run}/{path...}", Access: Member, Handle: daemon(rt.gitHTTP)},
		{Pattern: "POST /v1/conduct/git/{run}/{path...}", Access: Member, Handle: daemon(rt.gitHTTP)},
		{Pattern: "POST /v1/conduct/remote-workers", Access: LoopbackOnly, Handle: rt.startThere},
		{Pattern: "POST /v1/conduct/fetch", Access: LoopbackOnly, Handle: rt.fetchBack},
	}
}

func (rt *ConductRemoteRoutes) startHere(w http.ResponseWriter, r *http.Request) {
	var s conduct.RemoteStart
	if !Decode(w, r, maxConductBody, "bad json: ", &s) {
		return
	}
	caller, _ := CallerFrom(r.Context())
	out, err := rt.rm.StartHere(r.Context(), caller.Machine, caller.IsDaemon(), s)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, out)
}

func (rt *ConductRemoteRoutes) startThere(w http.ResponseWriter, r *http.Request) {
	var b conduct.RemoteWorker
	if !Decode(w, r, maxConductBody, "bad json: ", &b) {
		return
	}
	out, err := rt.rm.StartThere(r.Context(), b.Machine, b.RemoteStart)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, out)
}

func (rt *ConductRemoteRoutes) fetchBack(w http.ResponseWriter, r *http.Request) {
	var f conduct.FetchRequest
	if !Decode(w, r, maxConductBody, "bad json: ", &f) {
		return
	}
	out, err := rt.rm.FetchBack(r.Context(), f)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// maxGitBody is the largest request of a fetch: the wants and the haves of the client.
const maxGitBody = 4 << 20

// gitHTTP serves the branches of a run that are on this machine (Served) to the daemons of the group, read only:
// git smart HTTP (git http-backend) for the upload pack.
func (rt *ConductRemoteRoutes) gitHTTP(w http.ResponseWriter, r *http.Request) {
	repo, rest, _ := strings.Cut(r.PathValue("path"), "/")
	repo, ok := strings.CutSuffix(repo, ".git")
	if !ok || repo == "" || strings.Contains(rest, "..") {
		WriteError(w, http.StatusNotFound, "The repo path is not valid.")
		return
	}
	if r.URL.Query().Get("service") == "git-receive-pack" || r.Header.Get("Content-Type") == "application/x-git-receive-pack-request" {
		WriteError(w, http.StatusForbidden, "This route is read only. Nothing is pushed between the daemons.")
		return
	}
	root, branches, err := rt.rm.Served(r.Context(), r.PathValue("run"), repo)
	if err != nil {
		Fail(w, err)
		return
	}
	bin, err := proc.LookPath("git")
	if err != nil {
		WriteError(w, http.StatusServiceUnavailable, "git is not installed.")
		return
	}
	caller, _ := CallerFrom(r.Context())
	// git hides each ref, then shows the branches of the run again (a ! entry undoes an earlier pattern).
	env := []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"REMOTE_USER=" + caller.Machine, "GIT_CONFIG_COUNT=" + strconv.Itoa(2+len(branches)),
		"GIT_CONFIG_KEY_0=http.getanyfile", "GIT_CONFIG_VALUE_0=false", // no dumb protocol: it reads the files of all branches
		"GIT_CONFIG_KEY_1=transfer.hideRefs", "GIT_CONFIG_VALUE_1=refs/"}
	for i, b := range branches {
		env = append(env, "GIT_CONFIG_KEY_"+strconv.Itoa(i+2)+"=transfer.hideRefs", "GIT_CONFIG_VALUE_"+strconv.Itoa(i+2)+"=!refs/heads/"+b)
	}
	// Protocol v2 gives each commit by its hash, also a hidden one. Without the header, git uses the older smart protocol.
	r.Header.Del("Git-Protocol")
	// http-backend serves the repo at <root>/<repo>/.git, a repo with a work tree.
	r.URL.Path = "/v1/conduct/git/" + repo + "/.git/" + rest
	r.Body = http.MaxBytesReader(w, r.Body, maxGitBody)
	h := &cgi.Handler{Path: bin, Args: []string{"http-backend"}, Root: "/v1/conduct/git", Env: env,
		Logger: slog.NewLogLogger(rt.Log.Handler(), slog.LevelDebug)}
	h.ServeHTTP(w, r)
}
