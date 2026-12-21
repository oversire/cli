package artifact

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Sessions is the session book, as the link of an artifact reads it (*sessions.Book).
type Sessions interface {
	Get(id string) (wire.DaemonSession, bool)
	ByHarness(harnessSession string) (wire.DaemonSession, bool)
	All() []wire.DaemonSession
	Ended(id string) bool
	Watch() (<-chan string, func())
}

// Sender tells if the daemon can type into a session (*ask.Asker).
type Sender interface {
	CanSend(s wire.DaemonSession) bool
}

const (
	// maxCandidates is the number of running sessions that the page lists.
	maxCandidates = 30
	// linkTick is the period of the check of the links: the watch channel of the book drops ids.
	linkTick = 30 * time.Second
)

var errHarness = server.Refuse(server.Invalid, "OverSire links only Claude Code and OpenCode sessions to an artifact.")

// sessionLinks reads the link of an artifact against the session book. The state of a link comes
// from the book at each read, never from the record. No book makes each link broken.
type sessionLinks struct {
	sessions Sessions
	sender   Sender
	machine  string
}

// linkable tells if a harness links to an artifact: Claude Code, and OpenCode in both its names.
func linkable(harness string) bool {
	return harness == "claude" || harness == "opencode" || harness == "opencode2"
}

// find gives the session of a link in the book: by its book id, else by its harness session id.
func (l *sessionLinks) find(link SessionLink) (wire.DaemonSession, bool) {
	if l.sessions == nil {
		return wire.DaemonSession{}, false
	}
	if s, ok := l.sessions.Get(link.Session); ok {
		return s, true
	}
	return l.sessions.ByHarness(link.HarnessSession)
}

// view gives the link as the daemon reads it now. A link to a session that the book sees takes its
// name from the book; a broken link keeps the name of the record.
func (l *sessionLinks) view(link *SessionLink) wire.ArtifactSessionLink {
	if link == nil {
		return wire.ArtifactSessionLink{State: wire.ArtifactSessionNone}
	}
	s, ok := l.find(*link)
	kept := l.kept(*link)
	v := wire.ArtifactSessionLink{Session: &kept, LinkedAt: &link.At, By: link.By, Cause: link.Cause}
	if ok {
		info := l.info(s)
		v.Session = &info
	}
	v.State, v.Reason = l.state(s, ok)
	return v
}

// kept gives the session of a stored link, as the record keeps its name. The id is the book id,
// else the harness session id.
func (l *sessionLinks) kept(link SessionLink) wire.ArtifactSession {
	return wire.ArtifactSession{ID: cmp.Or(link.Session, link.HarnessSession), Machine: l.machine, Harness: link.Harness,
		Runtime: link.Runtime, HarnessSession: link.HarnessSession, Title: link.Title, Folder: link.Folder}
}

// state gives the state of the linked session s, and a line for people when it is not live.
// found is false when the book does not see the session. The first rule that holds wins: a
// session that the book does not see, that ended or that failed breaks the link; a session at
// rest that the daemon can type into is live; each other session is queued.
func (l *sessionLinks) state(s wire.DaemonSession, found bool) (wire.ArtifactSessionState, string) {
	switch {
	case l.sessions == nil:
		return wire.ArtifactSessionBroken, "This daemon has no session book."
	case !found:
		return wire.ArtifactSessionBroken, "OverSire does not see the session."
	case l.sessions.Ended(s.ID), s.Runtime == wire.RuntimeOversire && s.State == wire.PhaseDone:
		return wire.ArtifactSessionBroken, "The session ended."
	case s.State == wire.PhaseFailed:
		return wire.ArtifactSessionBroken, "The session failed."
	case !atRest(s):
		return wire.ArtifactSessionQueued, busyReason(s)
	case l.sender != nil && l.sender.CanSend(s):
		return wire.ArtifactSessionLive, ""
	}
	return wire.ArtifactSessionQueued, "OverSire cannot type into a terminal session. The batch goes in at the next prompt."
}

// atRest tells if a session is between two turns. For the oversire runtime, done means ended.
func atRest(s wire.DaemonSession) bool {
	if s.Runtime == wire.RuntimeOversire {
		return s.State == wire.PhaseWaiting && s.Reason == wire.ReasonTurnEnd
	}
	return s.State == wire.PhaseDone && (s.Reason == "" || s.Reason == wire.ReasonTurnEnd || s.Reason == wire.ReasonInterrupted)
}

// busyReason says why a session that is not at rest is queued.
func busyReason(s wire.DaemonSession) string {
	switch s.State {
	case wire.PhaseLimited:
		return "The session is limited."
	case wire.PhaseWaiting:
		return "The session waits for an answer or a permission."
	}
	return "The agent works."
}

// info gives the session as a person reads it. The title is the start key with a space in place
// of its colon (plan:KEY gives "plan KEY"), else the first line of the prompt (60 characters at
// most), else the profile. LastTurn is the last change of the session.
func (l *sessionLinks) info(s wire.DaemonSession) wire.ArtifactSession {
	at := s.UpdatedAt.UTC()
	title := s.Profile
	switch {
	case s.Key != "":
		title = strings.Replace(s.Key, ":", " ", 1)
	case strings.TrimSpace(s.Prompt) != "":
		line, _, _ := strings.Cut(s.Prompt, "\n")
		title = wire.Clip(strings.TrimSpace(line), 60)
	}
	return wire.ArtifactSession{ID: s.ID, Machine: l.machine, Harness: s.Harness, Runtime: s.Runtime, HarnessSession: s.HarnessSession,
		Title: title, Folder: s.Cwd, LastTurn: &at}
}

// candidates gives the sessions that a person can pick: the running sessions of the book (live or
// queued) of a harness that links, the newest first, maxCandidates at most.
func (l *sessionLinks) candidates() []wire.ArtifactSession {
	out := []wire.ArtifactSession{}
	if l.sessions == nil {
		return out
	}
	for _, s := range l.sessions.All() {
		if state, _ := l.state(s, true); !linkable(s.Harness) || state == wire.ArtifactSessionBroken {
			continue
		}
		if out = append(out, l.info(s)); len(out) == maxCandidates {
			break
		}
	}
	return out
}

// resolve gives the session that in names. A clear names none. Errors: Invalid when in names
// none or two targets, or a harness that does not link; NotFound when the book does not have
// the session; Conflict when the session is broken.
func (l *sessionLinks) resolve(in wire.ArtifactSessionSet) (wire.DaemonSession, error) {
	targets := 0
	for _, set := range []bool{in.Session != "", in.Here != nil, in.Clear} {
		if set {
			targets++
		}
	}
	if targets != 1 {
		return wire.DaemonSession{}, server.Refuse(server.Invalid, "Give one of session, here or clear.")
	}
	if in.Clear {
		return wire.DaemonSession{}, nil
	}
	name := in.Session
	if in.Here != nil {
		name = cmp.Or(in.Here.HarnessSession, in.Here.PaneKey, in.Here.Session)
	}
	var s wire.DaemonSession
	var ok bool
	if l.sessions != nil {
		switch {
		case in.Here != nil:
			s, ok = in.Here.Find(l.sessions.All())
		case in.Session != "":
			if s, ok = l.sessions.Get(in.Session); !ok {
				s, ok = l.sessions.ByHarness(in.Session)
			}
		}
	}
	// The harness comes from the book entry, else from the caller.
	callerHarness := ""
	if in.Here != nil {
		callerHarness = in.Here.Harness
	}
	if harness := cmp.Or(s.Harness, callerHarness); harness != "" && !linkable(harness) {
		return wire.DaemonSession{}, errHarness
	}
	if !ok {
		return wire.DaemonSession{}, server.Refuse(server.NotFound, "OverSire does not see the session %s on this daemon.", name)
	}
	if state, _ := l.state(s, true); state == wire.ArtifactSessionBroken {
		return wire.DaemonSession{}, server.Refuse(server.Conflict, "The session %s ended. Link a running session.", name)
	}
	return s, nil
}

// SessionPage gives the link of an artifact, the links before it and the sessions that a person
// can pick. ref is an id or a unique name. Errors: NotFound for an unknown artifact.
func (s *Service) SessionPage(ref string) (wire.ArtifactSessionPage, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactSessionPage{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	return s.sessionPage(rec), nil
}

func (s *Service) sessionPage(rec Record) wire.ArtifactSessionPage {
	page := wire.ArtifactSessionPage{Artifact: rec.ID, Link: s.links.view(rec.Session), History: []wire.ArtifactSessionLinkEntry{}, Sessions: s.links.candidates()}
	for _, l := range rec.Links {
		page.History = append(page.History, wire.ArtifactSessionLinkEntry{Session: s.links.kept(l), LinkedAt: l.At, Until: l.Until, By: l.By, Cause: l.Cause, Version: l.Version})
	}
	return page
}

// SetSession links the artifact to the session that in names, or clears its link with a clear.
// It closes the entry of the old link, writes the book and artifact.session.linked, and sends the
// frame. The same session again changes nothing and writes no event. cause says how the link
// came. Errors: the errors of resolve; NotFound for an unknown artifact; the error of Book.Put.
func (s *Service) SetSession(ctx context.Context, ref string, in wire.ArtifactSessionSet, a Actor, cause string) (wire.ArtifactSessionPage, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactSessionPage{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	target, err := s.links.resolve(in)
	if err != nil {
		return wire.ArtifactSessionPage{}, err
	}
	keep := rec.Session == nil
	if in.Clear {
		cause = "clear"
	} else {
		// A live or queued link to the same session stays. A broken link to it is made again.
		keep = rec.Session != nil && rec.Session.names(target) && s.links.view(rec.Session).State != wire.ArtifactSessionBroken
	}
	if keep {
		return s.sessionPage(rec), nil
	}
	var v *wire.ArtifactSession
	if !in.Clear {
		info := s.links.info(target)
		v = &info
	}
	prev := rec.setSession(v, a.Name, cause, s.now().UTC())
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactSessionPage{}, err
	}
	s.linkEvent(ctx, rec, prev, a)
	s.changed(rec)
	return s.sessionPage(rec), nil
}

// autoLink applies the first-link rule to a new, a put or a pull from the session of the caller.
// A call with no caller, or from a harness that does not link, gives a nil note. The call links
// an artifact with no link or with a broken link to another session (linked), keeps a link to
// the same session (same), and keeps a live or queued link to another session (other). It
// changes rec in memory: the caller writes the book, then calls linkEvent with the link that
// the new one replaced.
func (s *Service) autoLink(rec *Record, caller *wire.MergeCaller, by, cause string) (*SessionLink, *wire.ArtifactLinkNote) {
	if caller == nil || s.links.sessions == nil {
		return nil, nil
	}
	target, found := caller.Find(s.links.sessions.All())
	harness := caller.Harness
	if found {
		harness = cmp.Or(target.Harness, harness)
	}
	var prev *SessionLink
	result := wire.ArtifactLinkNone
	if linkable(harness) {
		if !found {
			// The book does not know the session yet: the link keeps its harness session id.
			target = wire.DaemonSession{HarnessSession: caller.HarnessSession, Harness: caller.Harness}
		}
		switch cur := rec.Session; {
		case cur != nil && cur.names(target):
			result = wire.ArtifactLinkSame
		case cur != nil && s.links.view(cur).State != wire.ArtifactSessionBroken:
			result = wire.ArtifactLinkOther
		default:
			info := s.links.info(target)
			prev, result = rec.setSession(&info, by, cause, s.now().UTC()), wire.ArtifactLinkLinked
		}
	}
	return prev, &wire.ArtifactLinkNote{Result: result, Link: s.links.view(rec.Session)}
}

// linkEvent writes artifact.session.linked for the link of rec: a nil link is a clear. prev is
// the link that it replaced, or nil. The summary has no prompt text.
func (s *Service) linkEvent(ctx context.Context, rec Record, prev *SessionLink, a Actor) {
	payload := map[string]any{"id": rec.ID, "name": rec.Name, "cause": "clear"}
	in := wire.ArtifactPut{}
	summary := fmt.Sprintf("Unlinked %s from its session", rec.Name)
	if link := rec.Session; link != nil {
		payload["cause"], payload["harness"] = link.Cause, link.Harness
		payload["session"], payload["version"] = cmp.Or(link.Session, link.HarnessSession), link.Version
		in.Session = link.HarnessSession
		summary = fmt.Sprintf("Linked %s to the %s session %s", rec.Name, link.Harness, wire.Clip(cmp.Or(link.HarnessSession, link.Session), 8))
	}
	if prev != nil {
		payload["previous"] = cmp.Or(prev.Session, prev.HarnessSession)
	}
	s.event(ctx, rec, in, wire.KindArtifactSessionLinked, a.Type, a.Name, a.Via, summary, payload)
}

// WatchLinks sends a frame for an artifact when the state of its link changes. It reads the watch
// channel of the book, and it checks each linkTick because that channel drops ids. It checks
// each link once at its start. It ends with ctx.
func (s *Service) WatchLinks(ctx context.Context) error {
	t := time.NewTicker(linkTick)
	defer t.Stop()
	var changes <-chan string
	var cancel func() = func() {}
	if s.links.sessions != nil {
		changes, cancel = s.links.sessions.Watch()
	}
	defer cancel()
	s.checkLinks("")
	for {
		select {
		case <-ctx.Done():
			return nil
		case id := <-changes:
			s.checkLinks(id)
		case <-t.C:
			s.checkLinks("")
		}
	}
}

// checkLinks sends a frame for each artifact whose link is not in the state of its last frame.
// With an id, it checks the artifacts whose link names that session; with no id, each artifact.
// A link with no frame yet is kept without a frame.
func (s *Service) checkLinks(id string) {
	for _, rec := range s.book.List(Filter{}) {
		if rec.Session == nil {
			continue
		}
		if id != "" {
			if s, ok := s.links.find(*rec.Session); !ok || s.ID != id {
				continue
			}
		}
		state := s.links.view(rec.Session).State
		s.mu.Lock()
		last := s.sent[rec.ID]
		s.sent[rec.ID] = state
		s.mu.Unlock()
		if last != "" && last != state {
			s.changed(rec)
		}
	}
}
