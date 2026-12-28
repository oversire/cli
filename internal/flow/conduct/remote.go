package conduct

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/worker"
)

// Members finds and calls the other daemons of the group and home (fleet.Roster).
type Members interface {
	MemberEndpoint(machine string) (base, token string, ok bool)
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
	Self() fleet.GroupMember
	Call(ctx context.Context, machine, method, path string, body, out any) error
}

// The limits of a call to another daemon. A start fetches the branches and makes the worktrees in the call.
const (
	readLimit  = 15 * time.Second
	startLimit = 330 * time.Second
)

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
	g       Members
	kit     *Kit
	workers WorkerStarter
	runs    func(ctx context.Context, id string) (ConductRun, error)
}

func NewRemote(g Members, kit *Kit, workers WorkerStarter, runs func(ctx context.Context, id string) (ConductRun, error)) *Remote {
	return &Remote{g: g, kit: kit, workers: workers, runs: runs}
}

// run reads a run on home: the engine when this machine is home, else the daemon of home with the group token.
func (rm *Remote) run(ctx context.Context, id string) (ConductRun, error) {
	var r ConductRun
	if _, _, self := rm.g.MirrorHome(); self {
		return rm.runs(ctx, id)
	}
	_, home := rm.g.Info()
	err := rm.call(ctx, readLimit, home, "GET", "/v1/runs/"+url.PathEscape(id), nil, &r)
	return r, err
}

// StartHere starts a session worker of a run on this machine, for the daemon of the machine of the run. from is
// the machine of the caller, and daemon tells that the caller is a daemon of the group. The run
// grants the start: it is open, its workerMachines has this machine, and the ticket is a session worker that is
// starting. It fetches the run branch from the daemon of the conductor machine into baseRef<run>, makes the mirror
// run worktree and the group of the ticket, then starts the session. root is the root on this machine: the body
// names it, else it is the root of the run.
// Errors: a Refusal for each failed check, the git failure text.
func (rm *Remote) StartHere(ctx context.Context, from string, daemon bool, s RemoteStart) (RemoteStarted, error) {
	out := RemoteStarted{}
	run, err := rm.run(ctx, s.Run)
	if err != nil {
		return out, err
	}
	w, err := run.grant(from, daemon, rm.g.Self().Machine, s.Key)
	if err != nil {
		return out, err
	}
	root, into, repos := cmp.Or(s.Root, run.Root), baseRef+run.ID+"/base", reposOf(&run, w)
	for _, repo := range run.Repos {
		if !isDir(filepath.Join(root, repo, ".git")) {
			return out, app.Refuse(app.Invalid, "The root %s has no git repo %s.", root, repo)
		}
	}
	base, token, ok := rm.g.MemberEndpoint(run.Machine)
	if !ok {
		return out, app.Refuse(app.Unavailable, "%s has no address.", run.Machine)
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

// grant gives the ticket key of the run when the run lets the caller start its worker on the machine self, else
// the reason why not.
func (r *ConductRun) grant(from string, daemon bool, self, key string) (*ConductWorker, error) {
	w := ticket(r, key)
	switch {
	case !daemon:
		return nil, errors.New("Only a daemon of the group can start a worker here.") //nolint:staticcheck // a person reads the text
	case from != r.Machine:
		return nil, app.Refuse(app.Conflict, "Only the daemon of %s starts the workers of the run %s. This daemon is %s.", r.Machine, r.ID, from)
	case !r.State.Open():
		return nil, app.Refuse(app.Conflict, "The run %s is %s.", r.ID, r.State)
	case !slices.Contains(r.WorkerMachines, self):
		return nil, app.Refuse(app.Conflict, "The run %s does not let workers run on %s.", r.ID, self)
	case w == nil:
		return nil, app.Refuse(app.NotFound, "The run %s has no ticket %s.", r.ID, key)
	case w.Kind != ConductSession:
		return nil, app.Refuse(app.Conflict, "The ticket %s is a subagent of the conductor. It runs on %s.", key, r.Machine)
	case w.State != WorkerStarting:
		return nil, app.Refuse(app.Conflict, "The ticket %s is %s. It cannot start a worker.", key, w.State)
	}
	return w, nil
}

// StartThere asks the daemon of machine to start the worker there (StartHere), with the group token.
// Errors: "<machine> has no address." when the group has no route to it; the text of the answer of that daemon.
func (rm *Remote) StartThere(ctx context.Context, machine string, s RemoteStart) (RemoteStarted, error) {
	if _, _, ok := rm.g.MemberEndpoint(machine); !ok {
		return RemoteStarted{}, app.Refuse(app.NotFound, "%s has no address.", machine)
	}
	var out RemoteStarted
	err := rm.call(ctx, startLimit, machine, "POST", "/v1/conduct/workers", s, &out)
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
		return out, app.Refuse(app.NotFound, "The run %s has no ticket %s.", run.ID, f.Key)
	}
	if w.Machine == "" || w.Report == nil {
		return out, app.Refuse(app.Conflict, "The ticket %s has no report from another machine yet.", f.Key)
	}
	base, token, ok := rm.g.MemberEndpoint(w.Machine)
	if !ok {
		return out, app.Refuse(app.Unavailable, "%s has no address.", w.Machine)
	}
	branch := GroupName(f.Key)
	for _, repo := range reposOf(&run, w) {
		head, err := rm.kit.Fetch(ctx, filepath.Join(run.Root, repo), base, token, run.ID, repo, branch, "refs/heads/"+branch)
		if err != nil {
			return out, fmt.Errorf("%s: %w", repo, err)
		}
		if want := w.Report.Commits[repo]; want != "" && !strings.HasPrefix(head, want) {
			return out, app.Refuse(app.Conflict, "%s has %s for %s, the report says %s. The worker did not commit all its work.",
				w.Machine, head[:min(7, len(head))], repo, want)
		}
		out.Heads[repo] = head
	}
	return out, nil
}

// Served gives the project root and the visible branches of the repo of a run on this machine, for the git route.
// The root is the root of the run on the machine of the run, else the root of a ticket whose worker is on this
// machine. Only the run branch (on the machine of the run) and the branches of the tickets of this machine are
// visible.
// Errors: a Refusal for no run, a closed run or a repo that is not here.
func (rm *Remote) Served(ctx context.Context, id, repo string) (root string, branches []string, err error) {
	run, err := rm.run(ctx, id)
	if err != nil {
		return "", nil, err
	}
	if !run.State.Open() {
		return "", nil, app.Refuse(app.Conflict, "The run %s is %s.", run.ID, run.State)
	}
	self := rm.g.Self().Machine
	if run.Machine == self {
		root, branches = run.Root, []string{run.Branch}
	}
	for _, t := range run.Tickets {
		if t.Machine == self {
			root, branches = cmp.Or(t.Root, run.Root), append(branches, t.Branch)
		}
	}
	if root == "" || !slices.Contains(run.Repos, repo) || !isDir(filepath.Join(root, repo, ".git")) {
		return "", nil, app.Refuse(app.NotFound, "The run %s has no repo %s here.", run.ID, repo)
	}
	return root, branches, nil
}

// call calls a daemon of the group within limit. An answer that is not 2xx gives a Refusal with the kind of its
// status and the text of that daemon.
func (rm *Remote) call(ctx context.Context, limit time.Duration, machine, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := rm.g.Call(ctx, machine, method, path, body, out)
	if re, ok := errors.AsType[*fleet.RemoteError](err); ok {
		return refused(re)
	}
	return err
}

// refused gives the answer of a daemon that is not 2xx as a Refusal of the kind of its status. A status with no kind
// is a plain error.
func refused(re *fleet.RemoteError) error {
	var kind app.Kind
	switch re.Code { // the statuses of server.Status
	case 404:
		kind = app.NotFound
	case 409:
		kind = app.Conflict
	case 400:
		kind = app.Invalid
	case 503:
		kind = app.Unavailable
	default:
		return errors.New(re.Error())
	}
	return app.Refuse(kind, "%s", re.Error())
}
