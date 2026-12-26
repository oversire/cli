package hooks

import (
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/session"
)

// StaleAfter is the period with no hook call, while sessions without hooks end turns, that makes a gate stale.
const StaleAfter = 15 * time.Minute

// Watch finds a dead hook gate: the sessions of a harness end turns, but no hook call comes.
// It keeps the last hook call and the last turn end without hooks of each harness. A nil Watch does nothing.
type Watch struct {
	mu       sync.Mutex
	calls    map[string]time.Time
	unhooked map[string]time.Time
	names    map[string]bool
	now      func() time.Time
}

// NewWatch takes all harnesses when hs is empty.
func NewWatch(now func() time.Time, hs ...Harness) *Watch {
	if len(hs) == 0 {
		hs = append(Harnesses(), Aliases()...)
	}
	w := &Watch{calls: map[string]time.Time{}, unhooked: map[string]time.Time{}, names: map[string]bool{}, now: now}
	for _, h := range hs {
		w.names[h.Name()] = true
	}
	return w
}

// Call keeps the latest hook call of the harness.
func (w *Watch) Call(harness string, at time.Time) {
	if w == nil || !w.names[harness] {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if at.After(w.calls[harness]) {
		w.calls[harness] = at
	}
}

// OnSession keeps the turn end of a session that no hook and no agent-wire reports.
// It runs under the lock of the book (session.Book.OnSend), so it must not call the book.
func (w *Watch) OnSession(s session.DaemonSession, action string, at time.Time) {
	if w == nil || !w.names[s.Harness] || slices.Contains(s.Sources, session.SessionSourceHook) || slices.Contains(s.Sources, session.SessionSourceWire) {
		return
	}
	if action != string(session.PhaseDone) && action != string(session.PhaseFailed) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if at.After(w.unhooked[s.Harness]) {
		w.unhooked[s.Harness] = at
	}
}

// Annotate sets LastCall, and sets the stale problem on an installed harness with no other problem.
func (w *Watch) Annotate(st []session.HarnessHooks) []session.HarnessHooks {
	if w == nil {
		return st
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	for i := range st {
		h := &st[i]
		call, called := w.calls[h.Name]
		if called {
			h.LastCall = &call
		}
		turn, ok := w.unhooked[h.Name]
		if h.Hooks == session.HooksInstalled && h.Problem == "" && ok && now.Sub(turn) < StaleAfter && (!called || now.Sub(call) >= StaleAfter) {
			h.Problem = session.HookStale
		}
	}
	return st
}
