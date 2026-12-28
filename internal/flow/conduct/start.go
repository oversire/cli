package conduct

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
)

// Scope is the answer of epic.scope: the leaf tickets of a run of an epic or of a parent item.
type Scope struct {
	Kind, Project, Epic, ShortID, Key, Item, Title string
	Relations                                      struct{ Loaded, Total, Failed int }
	Leaves                                         []ScopeLeaf
}

// ScopeLeaf is one leaf ticket of a run scope. Blockers are open in the scope, External is open outside it.
type ScopeLeaf struct {
	Key, Title, State, Status, Parent string
	Blockers, External, Unknown       []string
}

// Loaded refuses a scope whose relations are not all read: the order of the plan can be wrong.
func (s Scope) Loaded() error {
	if s.Relations.Loaded < s.Relations.Total {
		return fmt.Errorf("Relations %d of %d loaded: try again.", s.Relations.Loaded, s.Relations.Total) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// Start gives the scope, the tickets and the repos of a start. The repos of a ticket come from the headings of its
// spec. The repos of the run are repos, else the union of the repos of the tickets, else known (the repos of the
// root). The caller sets the other choices.
func (s Scope) Start(kind ConductWorkerKind, known, repos []string, spec func(key string) (string, error)) (ConductStart, error) {
	tickets := make([]ConductWorker, 0, len(s.Leaves))
	for _, l := range s.Leaves {
		md, err := spec(l.Key)
		if err != nil {
			return ConductStart{}, err
		}
		tickets = append(tickets, ConductWorker{Key: l.Key, Title: l.Title, Parent: l.Parent, Blockers: l.Blockers, External: l.External,
			Repos: SpecRepos(md, known), Kind: kind, State: WorkerOpen})
	}
	if len(repos) == 0 {
		for _, r := range known {
			if slices.ContainsFunc(tickets, func(t ConductWorker) bool { return slices.Contains(t.Repos, r) }) {
				repos = append(repos, r)
			}
		}
		if len(repos) == 0 {
			repos = known
		}
	}
	return ConductStart{
		Scope: ConductScope{Kind: ConductScopeKind(s.Kind), Project: s.Project, Epic: s.Epic, ShortID: s.ShortID, Key: s.Key,
			Item: s.Item, Title: s.Title},
		Repos: repos, Workers: kind, Tickets: tickets,
	}, nil
}

// CheckWorkerMachines refuses a worker machine that is not a member of the group other than self, the machine of
// the run.
func CheckWorkerMachines(machines []string, members []fleet.GroupMember, self string) error {
	var known []string
	for _, m := range members {
		known = append(known, m.Machine)
	}
	for _, m := range machines {
		switch {
		case m == self:
			return fmt.Errorf("Give only other machines: %s is the machine of the run.", m) //nolint:staticcheck // a person reads the text
		case !slices.Contains(known, m):
			return fmt.Errorf("%s is not a machine of the group. The group has %s.", m, strings.Join(known, ", ")) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// Peers is the group of the machines, as the start of a run uses it (fleet.Roster).
type Peers interface {
	Members() []fleet.GroupMember
	Call(ctx context.Context, machine, method, path string, body, out any) error
}

// Picker gives the runtime of a new session (runtime.Registry).
type Picker interface {
	Pick(ctx context.Context, id string) (string, error)
}

// Launcher starts a session on a runtime of this machine (orders.Runner).
type Launcher interface {
	Launch(ctx context.Context, rt string, o runtime.Order, r session.LaunchRequest) (runtime.Started, error)
}

// launchTTL is how long the order of a launched conductor stays valid.
const launchTTL = 30 * time.Minute

// Starter is the start of a run from this machine: the preview of a start, the launch of the conductor session and
// the actions of a person.
type Starter struct {
	e      *Engine
	self   string // the machine of this daemon
	pick   Picker // gives the runtime of a launched conductor
	launch Launcher
	agents func() ([]agent.AgentView, error) // the agent definitions, for a dry run with session workers
	root   func(project string) string       // the workspace folder of a project, for a launch with no root
}

// NewStarter makes the starter. self is the machine of this daemon.
func NewStarter(e *Engine, self string) *Starter {
	return &Starter{e: e, self: self}
}

// WithLaunch lets an app launch the conductor session (POST /v1/runs with launch): pick gives the runtime of the
// sessions of this machine, and launch starts the session there. Without it, a launch is unavailable.
func (s *Starter) WithLaunch(pick Picker, launch Launcher) *Starter {
	s.pick, s.launch = pick, launch
	return s
}

// WithRoots gives the workspace folder of a project, for a launch with no root: a web page knows no folder.
func (s *Starter) WithRoots(root func(project string) string) *Starter {
	s.root = root
	return s
}

// WithAgents gives the agent definitions of this daemon (agents.Catalog.List) for the dry run of a run with
// session workers. The preview then names them.
func (s *Starter) WithAgents(list func() ([]agent.AgentView, error)) *Starter {
	s.agents = list
	return s
}

// Preview gives the plan of a start (Engine.Preview). It names the agents of this daemon for session workers.
func (s *Starter) Preview(start ConductStart) ConductPreview {
	p := s.e.Preview(start)
	if start.Workers == ConductSession && s.agents != nil {
		if list, err := s.agents(); err == nil {
			for _, a := range list {
				p.Agents = append(p.Agents, a.Def.Name)
			}
		}
	}
	return p
}

// Launch starts the conductor session of a launch on this machine, with the prompt that tells it to run the
// start itself. The daemon saves no run: the record appears when the conductor runs the start. kind tells why the
// launch is refused. It is 0 when the runtime did not start the session.
func (s *Starter) Launch(ctx context.Context, start ConductStart) (out ConductLaunched, kind app.Kind, err error) {
	if start.Machine != s.self {
		return out, app.Conflict, fmt.Errorf("Send the launch to the daemon of %s.", start.Machine) //nolint:staticcheck // a person reads the text
	}
	if s.pick == nil || s.launch == nil {
		return out, app.Unavailable, errors.New("This daemon cannot start a session.") //nolint:staticcheck // a person reads the text
	}
	if start.Root == "" && s.root != nil {
		start.Root = s.root(start.Scope.Project)
	}
	if start.Root == "" {
		return out, app.Conflict, fmt.Errorf("The project %s has no workspace root. Set it in Settings › Projects.", start.Scope.Project) //nolint:staticcheck // a person reads the text
	}
	start.Root = settings.Expand(start.Root)
	rtID, err := s.pick.Pick(ctx, "")
	if err != nil {
		return out, app.Unavailable, err
	}
	id := RunID(start.Scope)
	order := runtime.Order{ID: "conduct-" + id + "-" + app.RandomHex(4), ExpiresAt: s.e.clock().Add(launchTTL)}
	st, err := s.launch.Launch(ctx, rtID, order, session.LaunchRequest{Key: "conduct:" + id, InPlace: true, Repo: start.Root,
		Agent: start.Conductor.Harness, Model: start.Conductor.Model, Prompt: ConductorPrompt(start)})
	if err != nil {
		return out, 0, err
	}
	return ConductLaunched{Scope: start.Scope, Machine: s.self, Session: cmp.Or(st.PaneKey, st.Session.ID), Key: "conduct:" + id}, 0, nil
}

// ActionRunner runs an action of the daemon (server.ActionBook).
type ActionRunner interface {
	Run(ctx context.Context, id string, c app.Call) (app.Answer, error)
}

// StartDeps is what the start of a run for a person reads.
type StartDeps struct {
	Book ActionRunner                     // has epic.scope
	Spec func(key string) (string, error) // the Markdown of a leaf, as the tracker has it
	// Project gives the workspace folder of a project and its GitHub links (org or owner/repo), from the settings.
	Project func(project string) (root string, github []string)
	Machine func() string // the machine of Settings › Machines › Run sessions on
	Peers   Peers
}

type startActions struct {
	s *Starter
	d StartDeps
}

// startArgs are the args of conduct.preview and conduct.start.
type startArgs struct {
	Epic, Key, Project, Conductor, Machine, Root, Workers, Agent, GateMerge, Finish string
	Slots                                                                           int
	Repos, WorkerMachines, FinishCheck                                              []string
}

// Actions gives conduct.preview and conduct.start: the start of a run for a person, on home. The web page and
// `conduct start --launch` use them.
func (s *Starter) Actions(d StartDeps) []app.Action {
	st := &startActions{s, d}
	arg := func(name string, t app.ActionArgType, help string, enum ...string) app.ActionArg {
		return app.ActionArg{Name: name, Type: t, Help: help, Enum: enum}
	}
	args := []app.ActionArg{
		arg("epic", app.ArgString, "The epic of the run. Give an epic or a key."),
		arg("key", app.ArgString, "The parent item of the run, for example OVERSIRE-12."),
		arg("project", app.ArgString, "The project of the epic, when two projects have the epic."),
		arg("conductor", app.ArgString, "The harness and the model of the conductor, HARNESS[:MODEL]. Empty: the default agent of the runtime."),
		arg("machine", app.ArgString, "The machine of the conductor. Empty: Run sessions on."),
		arg("root", app.ArgString, "The workspace folder on that machine. Empty: the workspace of the project."),
		arg("workers", app.ArgString, "subagent: a native subagent of the conductor (default). session: an oversire worker session.", "subagent", "session"),
		arg("agent", app.ArgString, "The OverSire agent of a session worker, or the type of a subagent."),
		arg("slots", app.ArgInt, "The most workers that run at the same time, 1 to 8. Default 4."),
		arg("repos", app.ArgStrings, "The repos of the run. Empty: the union of the repos of the tickets."),
		arg("workerMachines", app.ArgStrings, "The other machines of the group where the run lets session workers start."),
		arg("gateMerge", app.ArgString, "Gate 2 after a merge into the run branch. Default touched.", "touched", "each", "off"),
		arg("finish", app.ArgString, "What gate 3 does at the end: merge to main (default), or stop for you.", "merge", "stop"),
		arg("finishCheck", app.ArgStrings, "Extra commands of gate 3, each REPO:CMD."),
	}
	return []app.Action{
		{ID: "conduct.preview", Title: "Plan a run", Kind: app.ActionRead, Command: "conduct start", Args: args, Run: st.preview,
			Help: "Plans a run of an epic or of a parent item, and starts nothing: the slots that the pace allows now, the forecast " +
				"and the problems. The repos come from the specs of the tickets."},
		{ID: "conduct.start", Title: "Start a run", Kind: app.ActionChange, Command: "conduct start", Args: args, Run: st.start, HumanOnly: true,
			Help: "Starts a conductor run of an epic or of a parent item: the daemon of the conductor machine starts the conductor " +
				"session, and the conductor runs the start. It refuses a plan with a problem (conduct.preview) and a scope with an open run."},
	}
}

func (st *startActions) preview(ctx context.Context, c app.Call) (app.Answer, error) {
	_, p, err := st.plan(ctx, c)
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: strings.Join(p.Lines, "\n"), Data: p}, nil
}

func (st *startActions) start(ctx context.Context, c app.Call) (app.Answer, error) {
	s, p, err := st.plan(ctx, c)
	if err != nil {
		return app.Answer{}, err
	}
	// A launch cannot be undone: the plan must be clean.
	if len(p.Problems) > 0 {
		return app.Answer{}, app.NotAllowed("%s", p.Problems[0])
	}
	s.Launch = true
	var out ConductLaunched
	if s.Machine == st.s.self {
		var kind app.Kind
		out, kind, err = st.s.Launch(ctx, s)
		if kind == app.Conflict {
			err = app.NotAllowed("%s", err)
		}
	} else if err = st.d.Peers.Call(ctx, s.Machine, "POST", "/v1/runs", s, &out); err != nil {
		err = fmt.Errorf("%s: %w", s.Machine, err)
	}
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: fmt.Sprintf("The conductor starts on %s as %s.", out.Machine, out.Key), Data: out}, nil
}

// plan builds the start of the args and its preview.
func (st *startActions) plan(ctx context.Context, c app.Call) (ConductStart, ConductPreview, error) {
	none := func(err error) (ConductStart, ConductPreview, error) {
		return ConductStart{}, ConductPreview{}, err
	}
	a := startArgs{Slots: 4, Workers: string(ConductSubagent), GateMerge: string(MergeGateTouched), Finish: string(FinishMerge)}
	if err := c.Decode(&a); err != nil {
		return none(err)
	}
	scope, err := st.scope(ctx, c, a)
	if err != nil {
		return none(err)
	}
	if err := scope.Loaded(); err != nil {
		return none(app.NotAllowed("%s", err))
	}
	root, github := st.d.Project(scope.Project)
	if root = cmp.Or(a.Root, root); root == "" {
		return none(app.NotAllowed("The project %s has no workspace root. Set it in Settings › Projects.", scope.Project))
	}
	known := knownRepos(root, github)
	s, err := scope.Start(ConductWorkerKind(a.Workers), known, a.Repos, st.d.Spec)
	if err != nil {
		return none(err)
	}
	s.Machine, s.Root = cmp.Or(a.Machine, st.d.Machine()), root
	// Another machine expands the ~ of its own home folder.
	if s.Machine == st.s.self {
		s.Root = settings.Expand(root)
	}
	s.Slots, s.Agent, s.WorkerMachines = a.Slots, a.Agent, a.WorkerMachines
	s.Gates = ConductGates{Merge: ConductMergeGate(a.GateMerge), Finish: ConductFinishMode(a.Finish), Extra: a.FinishCheck}
	s.Conductor.Harness, s.Conductor.Model, _ = strings.Cut(a.Conductor, ":")
	var problems []string
	if s.Workers == ConductSession {
		if err := st.agent(&s); err != nil {
			problems = append(problems, err.Error())
		}
	}
	for _, r := range a.Repos {
		if len(known) > 0 && !slices.Contains(known, r) {
			problems = append(problems, fmt.Sprintf("The workspace has no repo %s.", r))
		}
	}
	p := st.s.Preview(s)
	if err := CheckWorkerMachines(a.WorkerMachines, st.d.Peers.Members(), s.Machine); err != nil && !slices.Contains(p.Problems, err.Error()) {
		problems = append(problems, err.Error())
	}
	if len(problems) > 0 {
		p.Problems = append(p.Problems, problems...)
		p.Lines = PreviewLines(p)
	}
	return s, p, nil
}

// knownRepos gives the repos of the workspace root. When the root is not on this machine: the linked repos of
// the project (github, each org or org/repo).
func knownRepos(root string, github []string) []string {
	known, err := (&Kit{}).Repos(settings.Expand(root))
	if err != nil || len(known) == 0 {
		for _, link := range github {
			if _, repo, ok := strings.Cut(link, "/"); ok {
				known = append(known, repo)
			}
		}
	}
	return known
}

// scope reads the scope of the run from the tracker (epic.scope).
func (st *startActions) scope(ctx context.Context, c app.Call, a startArgs) (Scope, error) {
	var s Scope
	args, err := json.Marshal(map[string]string{"epic": a.Epic, "key": a.Key, "project": a.Project})
	if err != nil {
		return s, err
	}
	res, err := st.d.Book.Run(ctx, "epic.scope", app.Call{Who: c.Who, Args: args})
	if err != nil {
		return s, err
	}
	data, err := json.Marshal(res.Data)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

// agent sets the agent of the session workers and its account, which the pace of the run uses.
func (st *startActions) agent(s *ConductStart) error {
	if s.Agent == "" {
		return errors.New("Give the agent of the session workers.") //nolint:staticcheck // a person reads the text
	}
	list, err := st.s.agents()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(v agent.AgentView) bool { return v.Def.Name == s.Agent })
	if i < 0 {
		return fmt.Errorf("There is no agent %s.", s.Agent) //nolint:staticcheck // a person reads the text
	}
	s.AgentAccount = list[i].Def.Account
	return nil
}
