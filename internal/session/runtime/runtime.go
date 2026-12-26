// Package runtime holds the agent runtimes that this machine drives, keyed by provider id, and the sources of their live views.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
)

// MaxReadLines caps the lines of one sessionRead.
const MaxReadLines = 200

// The caps of the budget of one sessionHistory. They keep a result far below the read limit of the hub socket.
const (
	MaxHistoryEarlier = 50
	MaxHistoryFull    = 10
	MaxHistoryChars   = 40000 // an Enhance result fits in one last turn
)

// Order names the sessionStart order. A runtime that queues a session fails it at ExpiresAt.
// A zero ExpiresAt has no limit.
type Order struct {
	ID        string
	ExpiresAt time.Time
}

// Runtime drives the sessions of one agent runtime.
type Runtime interface {
	ID() string
	// Launch starts a session and tells how far the prompt got.
	Launch(ctx context.Context, o Order, r session.LaunchRequest) (Started, error)
	Stop(ctx context.Context, s session.SessionRef) error
	Read(ctx context.Context, s session.SessionRef, lines int) ([]string, error)
	// Send gives the text, or the permission answer, of p to the session p.Session.
	Send(ctx context.Context, p session.SendPayload) error
	// History reads the history of the harness session behind s.
	History(ctx context.Context, s session.SessionRef, b session.HistoryBudget) (session.SessionDigest, error)
}

// Started is what a Launch made.
type Started struct {
	Session     session.SessionRef
	PaneKey     string // the DaemonSession id, when the runtime knows it
	TurnStarted bool
	Reused      bool   // the live session of the start key, not a new one
	Note        string // for the user: why the session is not where the start asked for it
}

// The optional parts of a runtime. Registry.Status gives a capability only when the runtime has the part.

// Submitter sends like Send and tells if the agent started a turn. Do uses it in place of Send.
type Submitter interface {
	Submit(ctx context.Context, p session.SendPayload) (bool, error)
}

// ScrollbackReader reads the scrollback with blank lines, not the visible screen.
type ScrollbackReader interface {
	ReadScrollback(ctx context.Context, s session.SessionRef, lines int) ([]string, error)
}

// Prober tells the state of the runtime program. Name, Installed, Reachable, Version and Error count.
type Prober interface {
	Probe(ctx context.Context) session.DaemonRuntime
}

// Catalog lists the repos and workspaces of the runtime. Each workspace has its terminals.
type Catalog interface {
	Repos(ctx context.Context) ([]session.DaemonRepo, error)
	Workspaces(ctx context.Context) ([]session.DaemonWorkspace, error)
}

// WorkspaceRemover removes a workspace and its terminals.
type WorkspaceRemover interface {
	RemoveWorkspace(ctx context.Context, id string, force, runHooks bool) (session.WorkspaceRemoval, error)
}

// AgentKinds lists the agent kinds that the runtime detects, with the models of each kind. A start with
// a LaunchRequest.RuntimeAgent goes only to a runtime with this part.
type AgentKinds interface {
	Agents(ctx context.Context) ([]session.RuntimeAgent, error)
	AgentModels(ctx context.Context, agent, repo string) (agent.AgentModels, error)
}

// Revealer shows the terminal of a session to the user of this machine.
type Revealer interface {
	Reveal(ctx context.Context, s session.SessionRef) error
}

// Handoverer moves a session between the chat and the terminal. It gives ErrNotFound for a session of another runtime.
type Handoverer interface {
	Handover(ctx context.Context, id string, view session.SessionView) error
}

// Inspection is what an overseer reads from a session: the open asks (also the hidden ones), the tokens and the times.
type Inspection struct {
	Session  session.RunnerSession // has the open Permission and Question, also when the runtime hides them
	Tokens   int64
	LastTurn time.Time
	AskedAt  time.Time // the oldest open ask; zero when none is open
}

// Oversight lets the daemon read and escalate the asks of an overseen session.
type Oversight interface {
	Inspect(ctx context.Context, s session.SessionRef) (Inspection, error)
	// Escalate shows the open ask of the session (q nil), or sets q as its open question.
	Escalate(ctx context.Context, s session.SessionRef, q *session.RunnerQuestion) error
}

// ErrNoRuntime is the error of a call for a runtime that the registry does not have.
var ErrNoRuntime = errors.New("no such runtime")

// ErrNotFound is the error of a call for a workspace or session that the runtime does not have.
var ErrNotFound = errors.New("not found")

// ErrConflict is the error of a call that the state of the session does not permit now.
var ErrConflict = errors.New("the session cannot do this now")

// ErrUnsupported is the error of a call that the runtime cannot do.
var ErrUnsupported = errors.New("the runtime cannot do this")

// GroupMaker makes the worktree group of a launch with a workDir (wtgroup.Maker).
type GroupMaker interface {
	Ensure(ctx context.Context, root, dir, branch, base string) (bool, error)
}

type Registry struct {
	byID   map[string]Runtime
	cache  *CatalogCache
	groups GroupMaker
}

func NewRegistry(rs ...Runtime) *Registry {
	r := &Registry{byID: map[string]Runtime{}, cache: NewCatalogCache(time.Now)}
	for _, rt := range rs {
		r.byID[rt.ID()] = rt
	}
	return r
}

// IDs are sorted.
func (r *Registry) IDs() []string {
	ids := make([]string, 0, len(r.byID))
	for id := range r.byID {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (r *Registry) Has(id string) bool {
	_, ok := r.byID[id]
	return ok
}

// WithGroups sets the maker of the worktree groups of the launches with a workDir.
func (r *Registry) WithGroups(g GroupMaker) *Registry {
	r.groups = g
	return r
}

// checkTab refuses tab fields that do not go together.
func checkTab(r session.LaunchRequest) error {
	switch {
	case r.Tab != nil && r.InPlace:
		return errors.New("tab and inPlace do not go together.") //nolint:staticcheck // a person reads the text
	case r.Tab == nil && r.WorkDir != "":
		return errors.New("workDir needs a tab.") //nolint:staticcheck // a person reads the text
	case r.Tab != nil && (r.Tab.Key == "" || r.Tab.Title == ""):
		return errors.New("tab needs a key and a title.") //nolint:staticcheck // a person reads the text
	}
	if r.WorkDir != "" && !absClean(r.WorkDir) {
		return fmt.Errorf("workDir %q is not an absolute clean path.", r.WorkDir) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// absClean tells if p is an absolute clean path of this OS or of a Unix system. The app runs on macOS and sends Unix paths.
func absClean(p string) bool {
	if strings.HasPrefix(p, "/") {
		return path.Clean(p) == p && !strings.Contains(p, "\\")
	}
	return filepath.IsAbs(p) && filepath.Clean(p) == p
}

// Do runs the op of p in the runtime. A launch with a workDir gets its worktree group before the start.
func (r *Registry) Do(ctx context.Context, runtime string, o Order, p session.Payload) (*session.WorkOrderResult, error) {
	rt, ok := r.byID[runtime]
	if !ok {
		return nil, fmt.Errorf("This runner has no runtime %s.", runtime) //nolint:staticcheck // a person reads the text
	}
	switch p := p.(type) {
	case session.LaunchRequest:
		return r.launch(ctx, rt, o, p)
	case session.StopPayload:
		defer r.cache.Changed(runtime)
		return &session.WorkOrderResult{}, rt.Stop(ctx, p.Session)
	case session.ReadPayload:
		return read(ctx, rt, p)
	case session.SendPayload:
		return send(ctx, rt, p)
	case session.HistoryPayload:
		return history(ctx, rt, p)
	}
	return nil, fmt.Errorf("This runner does not know the op of order %s.", o.ID) //nolint:staticcheck // a person reads the text
}

func (r *Registry) launch(ctx context.Context, rt Runtime, o Order, p session.LaunchRequest) (*session.WorkOrderResult, error) {
	if p.RuntimeAgent != "" {
		if _, ok := rt.(AgentKinds); !ok {
			return nil, fmt.Errorf("%w: the runtime %s cannot start the agent kind %s.", ErrUnsupported, rt.ID(), p.RuntimeAgent) //nolint:staticcheck // a person reads the text
		}
	}
	defer r.cache.Changed(rt.ID())
	if err := r.makeGroup(ctx, p); err != nil {
		return nil, err
	}
	st, err := rt.Launch(ctx, o, p)
	if err != nil {
		return nil, err
	}
	return &session.WorkOrderResult{Session: &st.Session, PaneKey: st.PaneKey, TurnStarted: st.TurnStarted, Note: st.Note}, nil
}

// makeGroup checks the tab fields and makes the worktree group of a launch with a workDir.
func (r *Registry) makeGroup(ctx context.Context, p session.LaunchRequest) error {
	if p.Tab == nil && p.WorkDir == "" {
		return nil
	}
	if err := checkTab(p); err != nil {
		return err
	}
	if p.WorkDir == "" {
		return nil
	}
	if r.groups == nil {
		return fmt.Errorf("%w: make the group %s.", ErrUnsupported, p.WorkDir) //nolint:staticcheck // a person reads the text
	}
	_, err := r.groups.Ensure(ctx, p.Repo, p.WorkDir, p.Branch, p.BaseBranch)
	return err
}

func read(ctx context.Context, rt Runtime, p session.ReadPayload) (*session.WorkOrderResult, error) {
	n := min(max(p.Lines, 1), MaxReadLines)
	var lines []string
	var err error
	if sr, ok := rt.(ScrollbackReader); ok && p.Scrollback {
		lines, err = sr.ReadScrollback(ctx, p.Session, n)
	} else {
		lines, err = rt.Read(ctx, p.Session, n)
	}
	if err != nil {
		return nil, err
	}
	if lines == nil {
		lines = []string{}
	}
	return &session.WorkOrderResult{Lines: lines}, nil
}

func send(ctx context.Context, rt Runtime, p session.SendPayload) (*session.WorkOrderResult, error) {
	sub, ok := rt.(Submitter)
	if !ok {
		return &session.WorkOrderResult{}, rt.Send(ctx, p)
	}
	started, err := sub.Submit(ctx, p)
	if err != nil {
		return nil, err
	}
	return &session.WorkOrderResult{TurnStarted: started}, nil
}

func history(ctx context.Context, rt Runtime, p session.HistoryPayload) (*session.WorkOrderResult, error) {
	earlier, full, chars := p.Budget.Values()
	b := session.NewHistoryBudget(min(max(earlier, 0), MaxHistoryEarlier), min(max(full, 0), MaxHistoryFull), min(max(chars, 1), MaxHistoryChars))
	d, err := rt.History(ctx, p.Session, b)
	if err != nil {
		return nil, err
	}
	return &session.WorkOrderResult{Digest: &d}, nil
}
