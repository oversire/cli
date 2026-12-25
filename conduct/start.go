package conduct

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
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
		return fmt.Errorf("Relations %d of %d loaded: try again.", s.Relations.Loaded, s.Relations.Total)
	}
	return nil
}

// Start gives the scope, the tickets and the repos of a start. The repos of a ticket come from the headings of its
// spec. The repos of the run are repos, else the union of the repos of the tickets, else known (the repos of the
// root). The caller sets the other choices.
func (s Scope) Start(kind wire.ConductWorkerKind, known, repos []string, spec func(key string) (string, error)) (wire.ConductStart, error) {
	tickets := make([]wire.ConductWorker, 0, len(s.Leaves))
	for _, l := range s.Leaves {
		md, err := spec(l.Key)
		if err != nil {
			return wire.ConductStart{}, err
		}
		tickets = append(tickets, wire.ConductWorker{Key: l.Key, Title: l.Title, Parent: l.Parent, Blockers: l.Blockers, External: l.External,
			Repos: SpecRepos(md, known), Kind: kind, State: wire.WorkerOpen})
	}
	if len(repos) == 0 {
		for _, r := range known {
			if slices.ContainsFunc(tickets, func(t wire.ConductWorker) bool { return slices.Contains(t.Repos, r) }) {
				repos = append(repos, r)
			}
		}
		if len(repos) == 0 {
			repos = known
		}
	}
	return wire.ConductStart{
		Scope: wire.ConductScope{Kind: wire.ConductScopeKind(s.Kind), Project: s.Project, Epic: s.Epic, ShortID: s.ShortID, Key: s.Key,
			Item: s.Item, Title: s.Title},
		Repos: repos, Workers: kind, Tickets: tickets,
	}, nil
}

// CheckWorkerMachines refuses a worker machine that is not a member of the group other than self, the machine of
// the run.
func CheckWorkerMachines(machines []string, members []wire.GroupMember, self string) error {
	var known []string
	for _, m := range members {
		known = append(known, m.Machine)
	}
	for _, m := range machines {
		switch {
		case m == self:
			return fmt.Errorf("Give only other machines: %s is the machine of the run.", m)
		case !slices.Contains(known, m):
			return fmt.Errorf("%s is not a machine of the group. The group has %s.", m, strings.Join(known, ", "))
		}
	}
	return nil
}

// Peers is the group of the machines, as the start of a run uses it (group.Store).
type Peers interface {
	Members() []wire.GroupMember
	Call(ctx context.Context, machine, method, path string, body, out any) error
}

// StartDeps is what the start of a run for a person reads.
type StartDeps struct {
	Book *action.Book                     // has epic.scope
	Spec func(key string) (string, error) // the Markdown of a leaf, as the tracker has it
	// Project gives the workspace folder of a project and its GitHub links (org or owner/repo), from the settings.
	Project func(project string) (root string, github []string)
	Machine func() string // the machine of Settings › Machines › Run sessions on
	Peers   Peers
}

type starter struct {
	rt *Routes
	d  StartDeps
}

// startArgs are the args of conduct.preview and conduct.start.
type startArgs struct {
	Epic, Key, Project, Conductor, Machine, Root, Workers, Agent, GateMerge, Finish string
	Slots                                                                           int
	Repos, WorkerMachines, FinishCheck                                              []string
}

// Actions gives conduct.preview and conduct.start: the start of a run for a person, on home. The web page and
// `conduct start --launch` use them.
func (rt *Routes) Actions(d StartDeps) []action.Spec {
	st := &starter{rt, d}
	arg := func(name string, t action.ArgType, help string, enum ...string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help, Enum: enum}
	}
	args := []action.Arg{
		arg("epic", action.String, "The epic of the run. Give an epic or a key."),
		arg("key", action.String, "The parent item of the run, for example OVERSIRE-12."),
		arg("project", action.String, "The project of the epic, when two projects have the epic."),
		arg("conductor", action.String, "The harness and the model of the conductor, HARNESS[:MODEL]. Empty: the default agent of the runtime."),
		arg("machine", action.String, "The machine of the conductor. Empty: Run sessions on."),
		arg("root", action.String, "The workspace folder on that machine. Empty: the workspace of the project."),
		arg("workers", action.String, "subagent: a native subagent of the conductor (default). session: an oversire worker session.", "subagent", "session"),
		arg("agent", action.String, "The OverSire agent of a session worker, or the type of a subagent."),
		arg("slots", action.Int, "The most workers that run at the same time, 1 to 8. Default 4."),
		arg("repos", action.Strings, "The repos of the run. Empty: the union of the repos of the tickets."),
		arg("workerMachines", action.Strings, "The other machines of the group where the run lets session workers start."),
		arg("gateMerge", action.String, "Gate 2 after a merge into the run branch. Default touched.", "touched", "each", "off"),
		arg("finish", action.String, "What gate 3 does at the end: merge to main (default), or stop for you.", "merge", "stop"),
		arg("finishCheck", action.Strings, "Extra commands of gate 3, each REPO:CMD."),
	}
	return []action.Spec{
		{ID: "conduct.preview", Title: "Plan a run", Kind: action.Read, Command: "conduct start", Args: args, Run: st.preview,
			Help: "Plans a run of an epic or of a parent item, and starts nothing: the slots that the pace allows now, the forecast " +
				"and the problems. The repos come from the specs of the tickets."},
		{ID: "conduct.start", Title: "Start a run", Kind: action.Change, Command: "conduct start", Args: args, Run: st.start, HumanOnly: true,
			Help: "Starts a conductor run of an epic or of a parent item: the daemon of the conductor machine starts the conductor " +
				"session, and the conductor runs the start. It refuses a plan with a problem (conduct.preview) and a scope with an open run."},
	}
}

func (st *starter) preview(ctx context.Context, c action.Call) (action.Answer, error) {
	_, p, err := st.plan(ctx, c)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: strings.Join(p.Lines, "\n"), Data: p}, nil
}

func (st *starter) start(ctx context.Context, c action.Call) (action.Answer, error) {
	s, p, err := st.plan(ctx, c)
	if err != nil {
		return action.Answer{}, err
	}
	// A launch cannot be undone: the plan must be clean.
	if len(p.Problems) > 0 {
		return action.Answer{}, action.NotAllowed("%s", p.Problems[0])
	}
	s.Launch = true
	var out wire.ConductLaunched
	if s.Machine == st.rt.self {
		var code int
		out, code, err = st.rt.launchHere(ctx, s)
		if code == http.StatusConflict {
			err = action.NotAllowed("%s", err)
		}
	} else if err = st.d.Peers.Call(ctx, s.Machine, http.MethodPost, "/v1/runs", s, &out); err != nil {
		err = fmt.Errorf("%s: %w", s.Machine, err)
	}
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("The conductor starts on %s as %s.", out.Machine, out.Key), Data: out}, nil
}

// plan builds the start of the args and its preview.
func (st *starter) plan(ctx context.Context, c action.Call) (wire.ConductStart, wire.ConductPreview, error) {
	none := func(err error) (wire.ConductStart, wire.ConductPreview, error) {
		return wire.ConductStart{}, wire.ConductPreview{}, err
	}
	a := startArgs{Slots: 4, Workers: string(wire.ConductSubagent), GateMerge: string(wire.MergeGateTouched), Finish: string(wire.FinishMerge)}
	if err := c.Decode(&a); err != nil {
		return none(err)
	}
	scope, err := st.scope(ctx, c, a)
	if err != nil {
		return none(err)
	}
	if err := scope.Loaded(); err != nil {
		return none(action.NotAllowed("%s", err))
	}
	root, github := st.d.Project(scope.Project)
	if root = cmp.Or(a.Root, root); root == "" {
		return none(action.NotAllowed("The project %s has no workspace root. Set it in Settings › Projects.", scope.Project))
	}
	known, err := (&Kit{}).Repos(settings.Expand(root))
	if err != nil || len(known) == 0 {
		// The root is not on this machine: the linked repos of the project.
		for _, link := range github {
			if _, repo, ok := strings.Cut(link, "/"); ok {
				known = append(known, repo)
			}
		}
	}
	s, err := scope.Start(wire.ConductWorkerKind(a.Workers), known, a.Repos, st.d.Spec)
	if err != nil {
		return none(err)
	}
	s.Machine, s.Root = cmp.Or(a.Machine, st.d.Machine()), root
	// Another machine expands the ~ of its own home folder.
	if s.Machine == st.rt.self {
		s.Root = settings.Expand(root)
	}
	s.Slots, s.Agent, s.WorkerMachines = a.Slots, a.Agent, a.WorkerMachines
	s.Gates = wire.ConductGates{Merge: wire.ConductMergeGate(a.GateMerge), Finish: wire.ConductFinishMode(a.Finish), Extra: a.FinishCheck}
	s.Conductor.Harness, s.Conductor.Model, _ = strings.Cut(a.Conductor, ":")
	var problems []string
	if s.Workers == wire.ConductSession {
		if err := st.agent(&s); err != nil {
			problems = append(problems, err.Error())
		}
	}
	for _, r := range a.Repos {
		if len(known) > 0 && !slices.Contains(known, r) {
			problems = append(problems, fmt.Sprintf("The workspace has no repo %s.", r))
		}
	}
	p := st.rt.preview(s)
	if err := CheckWorkerMachines(a.WorkerMachines, st.d.Peers.Members(), s.Machine); err != nil && !slices.Contains(p.Problems, err.Error()) {
		problems = append(problems, err.Error())
	}
	if len(problems) > 0 {
		p.Problems = append(p.Problems, problems...)
		p.Lines = PreviewLines(p)
	}
	return s, p, nil
}

// scope reads the scope of the run from the tracker (epic.scope).
func (st *starter) scope(ctx context.Context, c action.Call, a startArgs) (Scope, error) {
	var s Scope
	args, err := json.Marshal(map[string]string{"epic": a.Epic, "key": a.Key, "project": a.Project})
	if err != nil {
		return s, err
	}
	res, err := st.d.Book.Run(ctx, "epic.scope", action.Call{Who: c.Who, Door: c.Door, Args: args})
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
func (st *starter) agent(s *wire.ConductStart) error {
	if s.Agent == "" {
		return errors.New("Give the agent of the session workers.")
	}
	list, err := st.rt.agents()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(v wire.AgentView) bool { return v.Def.Name == s.Agent })
	if i < 0 {
		return fmt.Errorf("There is no agent %s.", s.Agent)
	}
	s.AgentAccount = list[i].Def.Account
	return nil
}
