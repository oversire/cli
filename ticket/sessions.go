package ticket

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/wire"
)

// ErrNoDaemon: no daemon answers on the loopback port.
var ErrNoDaemon = errors.New("no daemon answers")

// SessionLister reads the sessions of the local daemon.
type SessionLister interface {
	Sessions(ctx context.Context) ([]wire.DaemonSession, error)
}

// GroupOf finds the worktree group <root>/.wt/<name> that holds dir.
func GroupOf(dir string) (root, name string, ok bool) {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		parent := filepath.Dir(d)
		if filepath.Base(parent) == ".wt" {
			return filepath.Dir(parent), filepath.Base(d), true
		}
		if parent == d {
			return "", "", false
		}
	}
}

// StartKeyFor gives the start key that a bind of role gives to the session of the caller. One session holds one key,
// so a batch plan of two or more tickets gives none. The keys are normal (NormalKey).
func StartKeyFor(role string, keys []string) (string, bool) {
	if len(keys) == 0 || role == "plan" && len(keys) != 1 {
		return "", false
	}
	return "work:" + keys[0], true
}

// Caller names the session of the caller by its env values: Orca pane and terminal, OverSire session and harness session.
type Caller struct {
	PaneKey        string // ORCA_PANE_KEY
	Terminal       string // ORCA_TERMINAL_HANDLE
	Session        string // OVERSIRE_SESSION
	HarnessSession string // --session: the harness session id
}

// Is tells if ref names the session of the caller.
func (c Caller) Is(ref string) bool {
	if ref == "" {
		return false
	}
	return ref == c.PaneKey || ref == c.Terminal || ref == c.Session || ref == c.HarnessSession
}

// Self tells if ds is the session of the caller.
func (c Caller) Self(ds wire.DaemonSession) bool {
	return c.PaneKey != "" && ds.ID == c.PaneKey ||
		c.Session != "" && ds.ID == c.Session ||
		c.Terminal != "" && ds.Terminal == c.Terminal ||
		c.HarnessSession != "" && (ds.HarnessSession == c.HarnessSession || ds.ID == "cli:"+c.HarnessSession)
}

// itemPrefixes are the start keys that name an item.
var itemPrefixes = []string{"work:", "plan:", "refine:", "enhance:"}

// ItemOf gives the item of a session: from its start key, else from its worktree group.
// An enhance: intake id stays as it is. A plan: key of many items (plan:<KEY>+<KEY>) gives the first key.
func ItemOf(s wire.DaemonSession) (string, bool) {
	if s.Key != "" {
		for _, p := range itemPrefixes {
			rest, ok := strings.CutPrefix(s.Key, p)
			if !ok || rest == "" {
				continue
			}
			if k, err := NormalKey(rest); err == nil {
				return k, true
			}
			if p == "plan:" {
				if items := PlanItems(s); len(items) > 0 {
					return items[0], true
				}
			}
			if p == "enhance:" {
				return rest, true
			}
		}
		return "", false
	}
	for _, dir := range []string{s.Cwd, s.Repo} {
		if dir == "" {
			continue
		}
		if _, name, ok := GroupOf(dir); ok {
			return strings.ToUpper(name), true
		}
	}
	return "", false
}

// PlanItems gives the item keys of a plan: start key of many items (plan:<KEY>+<KEY>), normal (NormalKey).
// A part that is not a key drops out. Any other key gives none.
func PlanItems(s wire.DaemonSession) []string {
	rest, ok := strings.CutPrefix(s.Key, "plan:")
	if !ok {
		return nil
	}
	var out []string
	for _, part := range strings.Split(rest, "+") {
		if k, err := NormalKey(part); err == nil {
			out = append(out, k)
		}
	}
	return out
}

// HasItem tells if the session is a session of key. key is normal (NormalKey). A plan: key of many items holds each of its keys.
func HasItem(s wire.DaemonSession, key string) bool {
	if k, ok := ItemOf(s); ok && k == key {
		return true
	}
	return slices.Contains(PlanItems(s), key)
}

// Live is true for a session that works or waits. An ended cli session stays in the list for
// sessions.CLIEndTTL, so it counts as live for that time. A done orca or oversire session does not.
func Live(s wire.DaemonSession) bool {
	switch s.State {
	case wire.PhaseStarting, wire.PhaseWorking, wire.PhaseWaiting, wire.PhaseLimited:
		return true
	case wire.PhaseDone:
		return s.Runtime == wire.RuntimeCLI
	}
	return false
}
