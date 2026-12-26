package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
)

// The Capability raw values of the app that the parts of a runtime give.
const (
	CapSessionInput    = "sessionInput"
	CapSessionTail     = "sessionTail"
	CapSessionHistory  = "sessionHistory"
	CapHostFiles       = "hostFiles"
	CapReveal          = "reveal"
	CapRemoveWorkspace = "removeWorkspace"
	CapWorkspaces      = "workspaces"
	CapSessionStream   = "sessionStream"
	CapSessionKey      = "sessionKey"
	CapSessionHandover = "sessionHandover"
	// CapAgentKinds is the part AgentKinds: the runtime lists the agent kinds that it detects, with their models.
	CapAgentKinds = "agentKinds"
	// CapRunbooks is not a part of the runtime: the daemon runs runbook steps on it (API.AddCapabilities).
	CapRunbooks = "runbooks"
	// CapReviews is not a part of the runtime: the review gate of the daemon starts sessions on it (OVERSIRE-365).
	CapReviews = "reviews"
)

// Capabilities are the parts that rt has. Each runtime takes files and keys: the daemon does them, not the runtime.
func Capabilities(rt Runtime) []string {
	caps := []string{CapSessionInput, CapSessionTail, CapSessionHistory, CapHostFiles, CapSessionKey}
	if _, ok := rt.(Catalog); ok {
		caps = append(caps, CapWorkspaces)
	}
	if _, ok := rt.(Revealer); ok {
		caps = append(caps, CapReveal)
	}
	if _, ok := rt.(WorkspaceRemover); ok {
		caps = append(caps, CapRemoveWorkspace)
	}
	if _, ok := rt.(Opener); ok {
		caps = append(caps, CapSessionStream)
	}
	if _, ok := rt.(Handoverer); ok {
		caps = append(caps, CapSessionHandover)
	}
	if _, ok := rt.(AgentKinds); ok {
		caps = append(caps, CapAgentKinds)
	}
	return caps
}

// Status gives each runtime in the order of IDs. A runtime with no Prober is installed and reachable.
func (r *Registry) Status(ctx context.Context) []session.DaemonRuntime {
	ids := r.IDs()
	out := make([]session.DaemonRuntime, len(ids))
	r.each(ids, func(i int, rt Runtime) { out[i] = probe(ctx, rt) })
	return out
}

// Pick gives the runtime of a launch: id when the registry has it.
// An empty id gives the first reachable runtime with workspaces, else the first reachable runtime, as the app does.
func (r *Registry) Pick(ctx context.Context, id string) (string, error) {
	if id != "" {
		if !r.Has(id) {
			return "", fmt.Errorf("%w: %s", ErrNoRuntime, id)
		}
		return id, nil
	}
	first := ""
	for _, d := range r.Status(ctx) {
		if !d.Reachable {
			continue
		}
		if slices.Contains(d.Capabilities, CapWorkspaces) {
			return d.ID, nil
		}
		if first == "" {
			first = d.ID
		}
	}
	if first == "" {
		return "", errors.New("No agent runtime runs on this machine.") //nolint:staticcheck // a person reads the text
	}
	return first, nil
}

// Handover moves session id in the runtime that has it.
func (r *Registry) Handover(ctx context.Context, id string, view session.SessionView) error {
	for _, rid := range r.IDs() {
		h, ok := r.byID[rid].(Handoverer)
		if !ok {
			continue
		}
		if err := h.Handover(ctx, id, view); !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return fmt.Errorf("%w: no runtime that can move a session has %s", ErrNotFound, id)
}

// Inspect reads the asks, tokens and times of session s from its runtime.
func (r *Registry) Inspect(ctx context.Context, s session.DaemonSession) (Inspection, error) {
	o, ref, err := r.oversight(s)
	if err != nil {
		return Inspection{}, err
	}
	return o.Inspect(ctx, ref)
}

// Escalate shows the open ask of session s (q nil), or sets q as its open question.
func (r *Registry) Escalate(ctx context.Context, s session.DaemonSession, q *session.RunnerQuestion) error {
	o, ref, err := r.oversight(s)
	if err != nil {
		return err
	}
	return o.Escalate(ctx, ref, q)
}

func (r *Registry) oversight(s session.DaemonSession) (Oversight, session.SessionRef, error) {
	rt, ok := r.byID[s.Runtime]
	if !ok {
		return nil, session.SessionRef{}, fmt.Errorf("%w: %s", ErrNoRuntime, s.Runtime)
	}
	o, ok := rt.(Oversight)
	if !ok {
		return nil, session.SessionRef{}, ErrUnsupported
	}
	ref := s.Ref()
	return o, ref, nil
}

// Retry connects the live view of runtime id again, when it can, and gives its new state.
func (r *Registry) Retry(ctx context.Context, id string) (session.DaemonRuntime, error) {
	rt, ok := r.byID[id]
	if !ok {
		return session.DaemonRuntime{}, ErrNoRuntime
	}
	if sr, ok := rt.(StreamRetrier); ok {
		sr.RetryStream(ctx)
	}
	return probe(ctx, rt), nil
}

// ErrPair is a link that did not pair.
type ErrPair struct{ Err error }

func (e ErrPair) Error() string { return e.Err.Error() }

// Pair keeps the pairing link of runtime id, when it takes one, and gives its new state.
func (r *Registry) Pair(ctx context.Context, id, link string) (session.DaemonRuntime, error) {
	sp, err := r.pairer(id)
	if err != nil {
		return session.DaemonRuntime{}, err
	}
	if err := sp.PairStream(ctx, link); err != nil {
		return session.DaemonRuntime{}, ErrPair{err}
	}
	return probe(ctx, r.byID[id]), nil
}

// Unpair forgets the pairing of runtime id.
func (r *Registry) Unpair(ctx context.Context, id string) (session.DaemonRuntime, error) {
	sp, err := r.pairer(id)
	if err != nil {
		return session.DaemonRuntime{}, err
	}
	sp.UnpairStream(ctx)
	return probe(ctx, r.byID[id]), nil
}

func (r *Registry) pairer(id string) (StreamPairer, error) {
	rt, ok := r.byID[id]
	if !ok {
		return nil, ErrNoRuntime
	}
	sp, ok := rt.(StreamPairer)
	if !ok {
		return nil, ErrUnsupported
	}
	return sp, nil
}

func probe(ctx context.Context, rt Runtime) session.DaemonRuntime {
	d := session.DaemonRuntime{ID: rt.ID(), Name: rt.ID(), Installed: true, Reachable: true}
	if p, ok := rt.(Prober); ok {
		d = p.Probe(ctx)
		d.ID = rt.ID()
	}
	d.Capabilities = []string{}
	if d.Reachable {
		d.Capabilities = Capabilities(rt)
		if ss, ok := rt.(StreamStater); ok {
			st := ss.StreamState()
			d.Stream = &st
		}
	}
	return d
}

// Repos gives the repos of each Catalog runtime. A runtime that fails gives no repos.
func (r *Registry) Repos(ctx context.Context) session.DaemonReposPage {
	page := session.DaemonReposPage{Repos: []session.DaemonRepo{}}
	var mu sync.Mutex
	r.each(r.IDs(), func(_ int, rt Runtime) {
		c, ok := rt.(Catalog)
		if !ok {
			return
		}
		repos, err := r.cache.Repos(ctx, rt.ID(), c)
		if err != nil {
			return
		}
		mu.Lock()
		page.Repos = append(page.Repos, repos...)
		mu.Unlock()
	})
	return page
}

// Workspaces gives the workspaces of each Catalog runtime. A runtime that fails is in Errors.
func (r *Registry) Workspaces(ctx context.Context) session.DaemonWorkspacesPage {
	ids := r.IDs()
	lists := make([][]session.DaemonWorkspace, len(ids))
	errs := make([]error, len(ids))
	r.each(ids, func(i int, rt Runtime) {
		if c, ok := rt.(Catalog); ok {
			lists[i], errs[i] = r.cache.Workspaces(ctx, rt.ID(), c)
		}
	})
	page := session.DaemonWorkspacesPage{Workspaces: []session.DaemonWorkspace{}}
	for i, id := range ids {
		if errs[i] != nil {
			if page.Errors == nil {
				page.Errors = map[string]string{}
			}
			page.Errors[id] = errs[i].Error()
			continue
		}
		page.Workspaces = append(page.Workspaces, lists[i]...)
	}
	return page
}

// RemoveWorkspace removes the workspace id of the runtime in rm.
func (r *Registry) RemoveWorkspace(ctx context.Context, id string, rm session.WorkspaceRemove) (session.WorkspaceRemoval, error) {
	rt, ok := r.byID[rm.Runtime]
	if !ok {
		return session.WorkspaceRemoval{}, fmt.Errorf("%w: %s", ErrNoRuntime, rm.Runtime)
	}
	wr, ok := rt.(WorkspaceRemover)
	if !ok {
		return session.WorkspaceRemoval{}, ErrUnsupported
	}
	defer r.cache.Changed(rm.Runtime)
	return wr.RemoveWorkspace(ctx, id, rm.Force, rm.RunHooks)
}

// Reveal shows the session in the runtime of its account provider.
func (r *Registry) Reveal(ctx context.Context, s session.SessionRef) error {
	rt, ok := r.byID[s.Workspace.Account.Provider]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNoRuntime, s.Workspace.Account.Provider)
	}
	rv, ok := rt.(Revealer)
	if !ok {
		return ErrUnsupported
	}
	return rv.Reveal(ctx, s)
}

// Agents gives the agent kinds of the runtime id. An empty list has a reason.
func (r *Registry) Agents(ctx context.Context, id string) (session.RuntimeAgentsPage, error) {
	k, err := r.agentKinds(id)
	if err != nil {
		return session.RuntimeAgentsPage{}, err
	}
	agents, err := k.Agents(ctx)
	if err != nil {
		return session.RuntimeAgentsPage{}, err
	}
	page := session.RuntimeAgentsPage{Runtime: id, Agents: agents}
	if len(agents) == 0 {
		page.Agents, page.Reason = []session.RuntimeAgent{}, "The runtime lists no agent."
	}
	return page, nil
}

// AgentModels gives the models of the agent kind on the runtime id. repo limits them to the workspace of that repo.
func (r *Registry) AgentModels(ctx context.Context, id, kind, repo string) (agent.AgentModels, error) {
	k, err := r.agentKinds(id)
	if err != nil {
		return agent.AgentModels{}, err
	}
	return k.AgentModels(ctx, kind, repo)
}

func (r *Registry) agentKinds(id string) (AgentKinds, error) {
	rt, ok := r.byID[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoRuntime, id)
	}
	k, ok := rt.(AgentKinds)
	if !ok {
		return nil, ErrUnsupported
	}
	return k, nil
}

// Get gives the runtime with the id.
func (r *Registry) Get(id string) (Runtime, bool) {
	rt, ok := r.byID[id]
	return rt, ok
}

// each calls f for each runtime of ids at the same time.
func (r *Registry) each(ids []string, f func(i int, rt Runtime)) {
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() { f(i, r.byID[id]) })
	}
	wg.Wait()
}

// The times of CatalogCache. Repos change seldom. Workspaces carry the live terminals.
const (
	reposTTL        = 30 * time.Second
	workspacesTTL   = 2 * time.Second
	catalogLimit    = time.Minute      // of one fetch: Orca workspaces take two CLI calls of up to 20 s
	reposStale      = 10 * time.Minute // a call after the TTL gives a list up to this old, and fetches in the background
	workspacesStale = 30 * time.Second
)

// CatalogCache keeps the repos and workspaces of each runtime for a short time (OVERSIRE-427).
// Many parallel calls make one fetch. A failed fetch gives the last good list. A call after the TTL gives an
// old list at once when it is young enough, and a fetch runs in the background.
type CatalogCache struct {
	repos      *Shared[[]session.DaemonRepo]
	workspaces *Shared[[]session.DaemonWorkspace]
}

func NewCatalogCache(now func() time.Time) *CatalogCache {
	return &CatalogCache{
		repos:      NewShared[[]session.DaemonRepo](reposTTL, catalogLimit, true, now).ServeStale(reposStale),
		workspaces: NewShared[[]session.DaemonWorkspace](workspacesTTL, catalogLimit, true, now).ServeStale(workspacesStale),
	}
}

func (c *CatalogCache) Repos(ctx context.Context, id string, cat Catalog) ([]session.DaemonRepo, error) {
	return c.repos.Get(ctx, id, cat.Repos)
}

func (c *CatalogCache) Workspaces(ctx context.Context, id string, cat Catalog) ([]session.DaemonWorkspace, error) {
	return c.workspaces.Get(ctx, id, cat.Workspaces)
}

// Changed makes the next call read the workspaces of runtime id again: a start, a stop or a remove changed them.
func (c *CatalogCache) Changed(id string) { c.workspaces.Clear(id) }
