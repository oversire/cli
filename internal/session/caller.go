package session

import "slices"

// The agent session that asks for the merge, or that an artifact links to. The merge check skips this session
// only. Only a loopback call can send it to the merge. An older daemon refuses the field with HTTP 400.
//
//contract:review
type MergeCaller struct {
	// The value of OVERSIRE_SESSION.
	Session string `json:"session,omitempty" contract:"minLength=1"`
	// The value of ORCA_PANE_KEY.
	PaneKey string `json:"paneKey,omitempty" contract:"minLength=1"`
	// The session id of the harness.
	HarnessSession string `json:"harnessSession,omitempty" contract:"minLength=1"` // the harness session id
	// The harness of harnessSession: claude, opencode, opencode2.
	Harness string `json:"harness,omitempty" contract:"minLength=1"`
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
