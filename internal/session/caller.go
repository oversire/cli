package session

import "slices"

// MergeCaller names the session of a merge by its env. The merge check skips this session only.
// A pane key with no matching session is a human merge. An artifact link uses the same caller.
type MergeCaller struct {
	Session        string `json:"session,omitempty"`        // OVERSIRE_SESSION
	PaneKey        string `json:"paneKey,omitempty"`        // ORCA_PANE_KEY
	HarnessSession string `json:"harnessSession,omitempty"` // the harness session id
	// Harness is the harness of HarnessSession: claude, opencode, opencode2. The link of an
	// artifact needs it when the book does not know the session yet.
	Harness string `json:"harness,omitempty"`
}

func (c MergeCaller) Empty() bool {
	return c.Session == "" && c.PaneKey == "" && c.HarnessSession == ""
}

// Find gives the book session of the caller. A harness session id comes first: one harness session can show in
// two book entries (an OpenCode service books its hooks on the pane that started it). Then the pane, then
// OVERSIRE_SESSION, as in Runner.Claim. The harness session id also finds a plain terminal session.
// A session with another harness session id is not the caller.
func (c MergeCaller) Find(all []DaemonSession) (DaemonSession, bool) {
	if c.HarnessSession != "" {
		if s, ok := c.byID(all, c.Owns); ok {
			return s, true
		}
		if i := slices.IndexFunc(all, c.Owns); i >= 0 {
			return all[i], true
		}
	}
	return c.byID(all, func(s DaemonSession) bool {
		return c.HarnessSession == "" || s.HarnessSession == "" || s.HarnessSession == c.HarnessSession
	})
}

// byID gives the first session that match accepts with the pane key of the caller, else with its OVERSIRE_SESSION.
func (c MergeCaller) byID(all []DaemonSession, match func(DaemonSession) bool) (DaemonSession, bool) {
	for _, id := range []string{c.PaneKey, c.Session} {
		if id == "" {
			continue
		}
		for _, s := range all {
			if s.ID == id && match(s) {
				return s, true
			}
		}
	}
	return DaemonSession{}, false
}

// Owns tells if s carries the harness session id of the caller. One harness session can show in two book entries:
// an OpenCode service books its hooks on the pane that started it.
func (c MergeCaller) Owns(s DaemonSession) bool {
	return c.HarnessSession != "" && s.HarnessSession == c.HarnessSession
}
