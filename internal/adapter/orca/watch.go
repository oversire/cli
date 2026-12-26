package orca

import (
	"context"
	"sync"
	"time"

	vorca "github.com/trebi-ai/agent-visor/backend/orca"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
)

const (
	// watchMinGap is the shortest time between two polls.
	watchMinGap = time.Second
	// watchBusy is the baseline interval while an Orca session works or waits. watchIdle is the interval else.
	watchBusy = 20 * time.Second
	watchIdle = 120 * time.Second
	// watchRetry is the wait when Orca is not reachable.
	watchRetry = 60 * time.Second
	// watchBeat is the interval of the wake check. A wall clock jump of more than wakeJump over watchBeat is a wake.
	watchBeat = 5 * time.Second
	wakeJump  = 30 * time.Second
	// watchTimeout limits each poll.
	watchTimeout = 15 * time.Second
)

// Health values.
const (
	healthOK          = "ok"
	healthUnavailable = "unavailable"
)

// lister reads the local Orca (Orca).
type lister interface {
	worktreeCards(ctx context.Context) ([]vorca.Worktree, error) // worktree ps
	terminals(ctx context.Context) ([]vorca.Terminal, error)     // terminal list
	reachable(ctx context.Context) bool                          // status
}

// watchClock gives the time and the timers. Now must give the wall clock, so that a sleep of the Mac shows as a jump.
type watchClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now().Round(0) }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Watcher keeps the session book in line with the local Orca. It polls `orca worktree ps` and
// `orca terminal list`, on a hint from a hook, on a baseline interval and after the Mac wakes.
// It runs no terminal read and no terminal wait: each wait holds one of the long-poll slots of Orca.
type Watcher struct {
	list  lister
	book  *session.Book
	clock watchClock
	hint  chan struct{}
	known map[string]bool // panes that Orca gave, to end them when they go

	mu     sync.Mutex
	health string
	busy   bool
}

// NewWatcher uses the real clock when clock is nil.
func NewWatcher(list lister, book *session.Book, clock watchClock) *Watcher {
	if clock == nil {
		clock = realClock{}
	}
	return &Watcher{list: list, book: book, clock: clock, hint: make(chan struct{}, 1), known: map[string]bool{}, health: healthUnavailable}
}

// Hint asks for a poll. It does not block. Hints in a row give one queued poll.
func (w *Watcher) Hint() {
	select {
	case w.hint <- struct{}{}:
	default:
	}
}

// Health gives "ok", "unavailable" or "error: <reason>".
func (w *Watcher) Health() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.health
}

// Run polls at the start, then on hints, on the baseline interval and after a wake, until ctx ends.
func (w *Watcher) Run(ctx context.Context) error {
	for _, s := range w.book.All() {
		if s.Runtime == agentdef.RuntimeOrca {
			w.known[s.ID] = true
		}
	}
	var last time.Time
	beat := w.clock.Now()
	due := true
	for {
		if due {
			if !w.pause(ctx, last) {
				return nil
			}
			// This poll also serves the hints that came before it.
			select {
			case <-w.hint:
			default:
			}
			w.poll(ctx)
			last, due = w.clock.Now(), false
		}
		wait := w.interval() - w.clock.Now().Sub(last)
		if wait < 0 {
			wait = 0
		}
		select {
		case <-ctx.Done():
			return nil
		case <-w.hint:
			due = true
		case <-w.clock.After(wait):
			due = true
		case <-w.clock.After(watchBeat):
			now := w.clock.Now()
			if now.Sub(beat) > watchBeat+wakeJump {
				due = true
			}
			beat = now
		}
	}
}

// pause waits until watchMinGap is over after the poll at last. It is false when ctx ends first.
func (w *Watcher) pause(ctx context.Context, last time.Time) bool {
	if last.IsZero() {
		return true
	}
	gap := watchMinGap - w.clock.Now().Sub(last)
	if gap <= 0 {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-w.clock.After(gap):
		return true
	}
}

func (w *Watcher) interval() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.health == healthUnavailable:
		return watchRetry
	case w.busy:
		return watchBusy
	}
	return watchIdle
}

func (w *Watcher) setHealth(h string, busy bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.health, w.busy = h, busy
}

// poll reads Orca once and applies a patch for each agent. After a failure it checks whether Orca runs at all.
func (w *Watcher) poll(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, watchTimeout)
	defer cancel()
	if w.Health() == healthUnavailable && !w.list.reachable(ctx) {
		return
	}
	cards, err := w.list.worktreeCards(ctx)
	var terms []vorca.Terminal
	if err == nil {
		terms, err = w.list.terminals(ctx)
	}
	if err != nil {
		if ctx.Err() == nil && !w.list.reachable(ctx) {
			w.setHealth(healthUnavailable, false)
		} else {
			w.setHealth("error: "+err.Error(), false)
		}
		return
	}
	w.setHealth(healthOK, w.apply(cards, terms))
}

// apply gives one patch for each agent, and End for each pane that is gone. It tells whether an agent works or waits.
func (w *Watcher) apply(cards []vorca.Worktree, terms []vorca.Terminal) (busy bool) {
	at := w.clock.Now()
	handles := map[string]vorca.Terminal{}
	for _, t := range terms {
		if old, ok := handles[t.PaneKey()]; !ok || old.Orphaned && !t.Orphaned {
			handles[t.PaneKey()] = t
		}
	}
	seen := map[string]bool{}
	for _, c := range cards {
		if c.IsArchived {
			continue
		}
		for _, a := range c.Agents {
			a = a.Effective()
			p, ok := w.patch(c, a, handles[a.PaneKey].Handle, at)
			if !ok {
				continue
			}
			seen[a.PaneKey] = true
			w.known[a.PaneKey] = true
			busy = busy || a.State == "working" || a.State == "waiting" || a.State == "blocked"
			w.book.Apply(p)
		}
	}
	for id := range w.known {
		if !seen[id] {
			w.book.Apply(session.Patch{ID: id, Source: session.FromOrca, At: at, End: true})
			delete(w.known, id)
		}
	}
	return busy
}

// agentPhase gives the session state and the reason of an Orca agent. ok is false for an unknown state.
func agentPhase(a vorca.Agent) (session.SessionPhase, *session.SessionReason, bool) {
	var state session.SessionPhase
	var reason *session.SessionReason
	switch a.State {
	case "working":
		state = session.PhaseWorking
		r := session.SessionReason("")
		if a.WorkingMode == "monitoring" {
			r = session.ReasonMonitoring
		}
		reason = &r
	case "waiting":
		state = session.PhaseWaiting
	case "blocked":
		state = session.PhaseWaiting
		r := session.ReasonPermission
		reason = &r
	case "done":
		state = session.PhaseDone
		if a.Interrupted {
			r := session.ReasonInterrupted
			reason = &r
		}
	default:
		return "", nil, false
	}
	return state, reason, true
}

func (w *Watcher) patch(c vorca.Worktree, a vorca.Agent, terminal string, at time.Time) (session.Patch, bool) {
	if a.PaneKey == "" {
		return session.Patch{}, false
	}
	state, reason, ok := agentPhase(a)
	if !ok {
		return session.Patch{}, false
	}
	str := func(s string) *string { return &s }
	p := session.Patch{
		ID: a.PaneKey, Source: session.FromOrca, At: at,
		Runtime: str(agentdef.RuntimeOrca), Workspace: str(c.ID), Cwd: str(c.Path), Repo: str(c.Repo), Branch: str(c.BranchName()),
		Tool: str(a.ToolName), ToolInput: str(a.ToolInput),
	}
	if a.StateStartedAt > 0 {
		p.Since = time.UnixMilli(a.StateStartedAt)
	}
	if a.AgentType != "" {
		p.Harness = str(a.AgentType)
	}
	if terminal != "" {
		p.Terminal = &terminal
	}
	if a.Prompt != "" {
		p.Prompt = str(a.Prompt)
	}
	if a.LastAssistantMessage != "" {
		p.LastMessage = str(a.LastAssistantMessage)
	}
	// Orca gives no reason for waiting and done. The same state keeps the reason that a hook gave.
	if cur, ok := w.book.Get(a.PaneKey); ok && cur.State == state && reason == nil {
		return p, true
	}
	p.State, p.Reason = &state, reason
	return p, true
}

// The Orca state types come from the orca backend of agent-visor. The app parses the same JSON in
// OrcaRuntime.cards(from:).

// worktreeCards gives the workspaces of the local Orca: the shared read of the visor backend, else
// `orca worktree ps`.
func (o *Orca) worktreeCards(ctx context.Context) ([]vorca.Worktree, error) {
	if s, ok := o.gate.Last(); ok {
		return s.Worktrees, nil
	}
	return o.cli.Worktrees(ctx)
}

// terminals gives the terminals of the local Orca: the shared read of the visor backend, else
// `orca terminal list`.
func (o *Orca) terminals(ctx context.Context) ([]vorca.Terminal, error) {
	if s, ok := o.gate.Last(); ok {
		return s.Terminals, nil
	}
	return o.cli.Terminals(ctx)
}

// reachable tells whether `orca status` reaches the local Orca runtime.
func (o *Orca) reachable(ctx context.Context) bool { return o.cli.Reachable(ctx) }
