package conduct

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/worker"
)

// Members finds the other daemons of the group and home (group.Store).
type Members interface {
	MemberEndpoint(machine string) (base, token string, ok bool)
	MirrorHome() (base, token string, self bool)
	Self() wire.GroupMember
}

// WorkerStarter starts a session worker on this machine (worker.Engine.Start).
type WorkerStarter interface {
	Start(ctx context.Context, r worker.StartRequest) (worker.Record, bool, error)
}

// RemoteStart is the body of POST /v1/conduct/workers: the daemon of the conductor machine asks the daemon of
// another machine to start a session worker of a run there. Prompt is the worker prompt with the paths of that
// machine. It is not in the contract: daemons only, as worker.StartRequest.
type RemoteStart struct {
	Run      string `json:"run"`
	Key      string `json:"key"`
	Root     string `json:"root,omitempty"` // the workspace root on the machine of the worker; empty: the root of the run
	Harness  string `json:"harness"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Account  string `json:"account,omitempty"`
	Prompt   string `json:"prompt"`
	Overseer string `json:"overseer"`
}

// RemoteStarted is the answer of a start: the session of the worker, its group and its branch, and the commit of
// the run branch in each repo, as that machine fetched it.
type RemoteStarted struct {
	Session string            `json:"session"`
	Group   string            `json:"group"`
	Branch  string            `json:"branch"`
	Base    map[string]string `json:"base"`
}

// FetchRequest is the body of POST /v1/conduct/fetch.
type FetchRequest struct {
	Run string `json:"run"`
	Key string `json:"key"`
}

// RemoteWorker is the body of POST /v1/conduct/remote-workers: a start, and the machine of its worker.
type RemoteWorker struct {
	RemoteStart
	Machine string `json:"machine"`
}

// Fetched is the answer: the head of the branch of the ticket in each repo of the ticket.
type Fetched struct {
	Heads map[string]string `json:"heads"`
}

// baseRef is the ref that holds the run branch on a machine that fetches it from the conductor machine.
const baseRef = "refs/oversire/conduct/"

// Remote does the parts of a run that go between the daemons of the group: the start of a session worker on
// another machine, the git route that serves the branches of a run, and the copy of a worker branch back.
// It runs in each daemon. The engine is on home: runs reads a run there.
type Remote struct {
	Log *slog.Logger

	g       Members
	client  *http.Client
	kit     *Kit
	workers WorkerStarter
	runs    func(ctx context.Context, id string) (wire.ConductRun, error)
}

func NewRemote(g Members, client *http.Client, kit *Kit, workers WorkerStarter, runs func(ctx context.Context, id string) (wire.ConductRun, error)) *Remote {
	if client == nil {
		client = http.DefaultClient
	}
	return &Remote{Log: slog.Default(), g: g, client: client, kit: kit, workers: workers, runs: runs}
}

// run reads a run on home: the engine when this machine is home, else the daemon of home with the group token.
func (rm *Remote) run(ctx context.Context, id string) (wire.ConductRun, error) {
	var r wire.ConductRun
	base, token, self := rm.g.MirrorHome()
	if self {
		return rm.runs(ctx, id)
	}
	err := rm.call(ctx, http.MethodGet, base+"/v1/runs/"+url.PathEscape(id), token, nil, &r)
	return r, err
}

// StartHere starts a session worker of a run on this machine, for the daemon of the machine of the run. The run
// grants the start: it is open, its workerMachines has this machine, and the ticket is a session worker that is
// starting. It fetches the run branch from the daemon of the conductor machine into baseRef<run>, makes the mirror
// run worktree and the group of the ticket, then starts the session. root is the root on this machine: the body
// names it, else it is the root of the run.
// Errors: a Refusal for each failed check, the git failure text.
func (rm *Remote) StartHere(ctx context.Context, caller server.Caller, s RemoteStart) (RemoteStarted, error) {
	out := RemoteStarted{}
	run, err := rm.run(ctx, s.Run)
	if err != nil {
		return out, err
	}
	self := rm.g.Self().Machine
	w := ticket(&run, s.Key)
	switch {
	case !caller.IsDaemon():
		return out, errors.New("Only a daemon of the group can start a worker here.")
	case caller.Machine != run.Machine:
		return out, server.Refuse(server.Conflict, "Only the daemon of %s starts the workers of the run %s. This daemon is %s.", run.Machine, run.ID, caller.Machine)
	case !run.State.Open():
		return out, server.Refuse(server.Conflict, "The run %s is %s.", run.ID, run.State)
	case !slices.Contains(run.WorkerMachines, self):
		return out, server.Refuse(server.Conflict, "The run %s does not let workers run on %s.", run.ID, self)
	case w == nil:
		return out, server.Refuse(server.NotFound, "The run %s has no ticket %s.", run.ID, s.Key)
	case w.Kind != wire.ConductSession:
		return out, server.Refuse(server.Conflict, "The ticket %s is a subagent of the conductor. It runs on %s.", s.Key, run.Machine)
	case w.State != wire.WorkerStarting:
		return out, server.Refuse(server.Conflict, "The ticket %s is %s. It cannot start a worker.", s.Key, w.State)
	}
	root, into, repos := cmp.Or(s.Root, run.Root), baseRef+run.ID+"/base", reposOf(&run, w)
	for _, repo := range run.Repos {
		if !isDir(filepath.Join(root, repo, ".git")) {
			return out, server.Refuse(server.Invalid, "The root %s has no git repo %s.", root, repo)
		}
	}
	base, token, ok := rm.g.MemberEndpoint(run.Machine)
	if !ok {
		return out, server.Refuse(server.Unavailable, "%s has no address.", run.Machine)
	}
	refs := map[string]string{}
	for _, repo := range run.Repos {
		if refs[repo], err = rm.kit.Fetch(ctx, filepath.Join(root, repo), base, token, run.ID, repo, run.Branch, into); err != nil {
			return out, fmt.Errorf("%s: %w", repo, err)
		}
	}
	mirror := filepath.Join(root, ".wt", run.Branch)
	if err := rm.kit.Mirror(ctx, root, run.Branch, refs); err != nil {
		return out, err
	}
	trees := map[string]string{}
	for _, repo := range repos {
		trees[repo] = into
	}
	out.Group, out.Branch = filepath.Join(root, ".wt", GroupName(s.Key)), GroupName(s.Key)
	if _, err := rm.kit.groups.EnsureMixed(ctx, root, out.Group, trees, out.Branch, mirror); err != nil {
		return out, err
	}
	rm.kit.ready(ctx, root, out.Group, repos)
	rec, _, err := rm.workers.Start(ctx, worker.StartRequest{Key: s.Key, Harness: s.Harness, Model: s.Model, Effort: s.Effort, Dir: out.Group, Plan: s.Prompt,
		Overseer: s.Overseer, Account: s.Account, Run: s.Run})
	if err != nil {
		return out, err
	}
	out.Session, out.Base = rec.Session, refs
	return out, nil
}

// StartThere asks the daemon of machine to start the worker there (StartHere), with the group token.
// Errors: "<machine> has no address." when the group has no route to it; the text of the answer of that daemon.
func (rm *Remote) StartThere(ctx context.Context, machine string, s RemoteStart) (RemoteStarted, error) {
	base, token, ok := rm.g.MemberEndpoint(machine)
	if !ok {
		return RemoteStarted{}, server.Refuse(server.NotFound, "%s has no address.", machine)
	}
	var out RemoteStarted
	err := rm.call(ctx, http.MethodPost, base+"/v1/conduct/workers", token, s, &out)
	return out, err
}

// FetchBack copies the branch of a ticket to the machine of the run, before its merge: for each repo of the
// ticket, the branch <key> from the machine of its worker into the local branch <key>. Each head must be the commit
// that the report of the worker names (the report has a short SHA).
// Errors: Conflict for a ticket with no machine or no report, or a head that differs; the git failure text.
func (rm *Remote) FetchBack(ctx context.Context, f FetchRequest) (Fetched, error) {
	out := Fetched{Heads: map[string]string{}}
	run, err := rm.run(ctx, f.Run)
	if err != nil {
		return out, err
	}
	w := ticket(&run, f.Key)
	if w == nil {
		return out, server.Refuse(server.NotFound, "The run %s has no ticket %s.", run.ID, f.Key)
	}
	if w.Machine == "" || w.Report == nil {
		return out, server.Refuse(server.Conflict, "The ticket %s has no report from another machine yet.", f.Key)
	}
	base, token, ok := rm.g.MemberEndpoint(w.Machine)
	if !ok {
		return out, server.Refuse(server.Unavailable, "%s has no address.", w.Machine)
	}
	branch := GroupName(f.Key)
	for _, repo := range reposOf(&run, w) {
		head, err := rm.kit.Fetch(ctx, filepath.Join(run.Root, repo), base, token, run.ID, repo, branch, "refs/heads/"+branch)
		if err != nil {
			return out, fmt.Errorf("%s: %w", repo, err)
		}
		if want := w.Report.Commits[repo]; want != "" && !strings.HasPrefix(head, want) {
			return out, server.Refuse(server.Conflict, "%s has %s for %s, the report says %s. The worker did not commit all its work.",
				w.Machine, head[:min(7, len(head))], repo, want)
		}
		out.Heads[repo] = head
	}
	return out, nil
}

// Routes gives the routes that run in each daemon. The worker routes are the protocol of the daemons: the loopback
// routes start a worker on another machine and copy a worker branch back.
func (rm *Remote) Routes() []server.Route {
	daemon := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if c, _ := server.CallerFrom(r.Context()); !c.IsDaemon() {
				server.WriteError(w, http.StatusForbidden, "Only a daemon of the group can call this route.")
				return
			}
			next(w, r)
		}
	}
	return []server.Route{
		{Pattern: "POST /v1/conduct/workers", Access: server.Member, Handle: daemon(rm.startHere)},
		{Pattern: "GET /v1/conduct/git/{run}/{path...}", Access: server.Member, Handle: daemon(rm.gitHTTP)},
		{Pattern: "POST /v1/conduct/git/{run}/{path...}", Access: server.Member, Handle: daemon(rm.gitHTTP)},
		{Pattern: "POST /v1/conduct/remote-workers", Access: server.LoopbackOnly, Handle: rm.startThere},
		{Pattern: "POST /v1/conduct/fetch", Access: server.LoopbackOnly, Handle: rm.fetchBack},
	}
}

func (rm *Remote) startHere(w http.ResponseWriter, r *http.Request) {
	var s RemoteStart
	if !server.Decode(w, r, maxBody, "bad json: ", &s) {
		return
	}
	caller, _ := server.CallerFrom(r.Context())
	out, err := rm.StartHere(r.Context(), caller, s)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusCreated, out)
}

func (rm *Remote) startThere(w http.ResponseWriter, r *http.Request) {
	var b RemoteWorker
	if !server.Decode(w, r, maxBody, "bad json: ", &b) {
		return
	}
	out, err := rm.StartThere(r.Context(), b.Machine, b.RemoteStart)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusCreated, out)
}

func (rm *Remote) fetchBack(w http.ResponseWriter, r *http.Request) {
	var f FetchRequest
	if !server.Decode(w, r, maxBody, "bad json: ", &f) {
		return
	}
	out, err := rm.FetchBack(r.Context(), f)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, out)
}

// maxGitBody is the largest request of a fetch: the wants and the haves of the client.
const maxGitBody = 4 << 20

// gitHTTP serves the branches of a run that are on this machine to the daemons of the group, read only: git smart
// HTTP (git http-backend) for the upload pack. The project root is the root of the run on the machine of the run,
// else the root of a ticket whose worker is on this machine. Only the run branch (on the machine of the run) and
// the branches of the tickets of this machine are visible.
func (rm *Remote) gitHTTP(w http.ResponseWriter, r *http.Request) {
	repo, rest, ok := strings.Cut(r.PathValue("path"), "/")
	if repo, ok = strings.CutSuffix(repo, ".git"); !ok || repo == "" || strings.Contains(rest, "..") {
		server.WriteError(w, http.StatusNotFound, "The repo path is not valid.")
		return
	}
	if r.URL.Query().Get("service") == "git-receive-pack" || r.Header.Get("Content-Type") == "application/x-git-receive-pack-request" {
		server.WriteError(w, http.StatusForbidden, "This route is read only. Nothing is pushed between the daemons.")
		return
	}
	run, err := rm.run(r.Context(), r.PathValue("run"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	if !run.State.Open() {
		server.WriteError(w, http.StatusConflict, fmt.Sprintf("The run %s is %s.", run.ID, run.State))
		return
	}
	self, root, branches := rm.g.Self().Machine, "", []string{}
	if run.Machine == self {
		root, branches = run.Root, []string{run.Branch}
	}
	for _, t := range run.Tickets {
		if t.Machine == self {
			root, branches = cmp.Or(t.Root, run.Root), append(branches, t.Branch)
		}
	}
	if root == "" || !slices.Contains(run.Repos, repo) || !isDir(filepath.Join(root, repo, ".git")) {
		server.WriteError(w, http.StatusNotFound, fmt.Sprintf("The run %s has no repo %s here.", run.ID, repo))
		return
	}
	bin, err := exec.LookPath("git")
	if err != nil {
		server.WriteError(w, http.StatusServiceUnavailable, "git is not installed.")
		return
	}
	caller, _ := server.CallerFrom(r.Context())
	// git hides each ref, then shows the branches of the run again (a ! entry undoes an earlier pattern).
	env := []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"REMOTE_USER=" + caller.Machine, "GIT_CONFIG_COUNT=" + strconv.Itoa(1+len(branches)), "GIT_CONFIG_KEY_0=transfer.hideRefs", "GIT_CONFIG_VALUE_0=refs/"}
	for i, b := range branches {
		env = append(env, "GIT_CONFIG_KEY_"+strconv.Itoa(i+1)+"=transfer.hideRefs", "GIT_CONFIG_VALUE_"+strconv.Itoa(i+1)+"=!refs/heads/"+b)
	}
	// http-backend serves the repo at <root>/<repo>/.git, a repo with a work tree.
	r.URL.Path = "/v1/conduct/git/" + repo + "/.git/" + rest
	r.Body = http.MaxBytesReader(w, r.Body, maxGitBody)
	h := &cgi.Handler{Path: bin, Args: []string{"http-backend"}, Root: "/v1/conduct/git", Env: env,
		Logger: slog.NewLogLogger(rm.Log.Handler(), slog.LevelDebug)}
	h.ServeHTTP(w, r)
}

// call sends body as JSON to a daemon of the group with the group token, and decodes the answer into out.
// An answer that is not 2xx gives a Refusal with the kind of its status and the text of that daemon.
func (rm *Remote) call(ctx context.Context, method, url, token string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := rm.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s does not answer: %w", req.URL.Host, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode/100 != 2 {
		return refused(resp.StatusCode, data)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// refused is an answer of a daemon that is not 2xx: a Refusal of the kind of its status, with the text of the
// answer. A status with no kind is a plain error.
func refused(status int, data []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &e)
	if e.Error == "" {
		e.Error = fmt.Sprintf("The daemon answered %d.", status)
	}
	var kind server.RefusalKind
	switch status {
	case http.StatusNotFound:
		kind = server.NotFound
	case http.StatusConflict:
		kind = server.Conflict
	case http.StatusBadRequest:
		kind = server.Invalid
	case http.StatusServiceUnavailable:
		kind = server.Unavailable
	default:
		return errors.New(e.Error)
	}
	return server.Refuse(kind, "%s", e.Error)
}
