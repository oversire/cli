package artifact

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/wire"
)

// Sessions is the session book, as the link of an artifact reads it (*session.Book).
type Sessions interface {
	Get(id string) (wire.DaemonSession, bool)
	ByHarness(harnessSession string) (wire.DaemonSession, bool)
	All() []wire.DaemonSession
	Ended(id string) bool
	Watch() (<-chan string, func())
}

// Sender types into a session (*ask.Asker): Deliver sends the text as a user turn.
type Sender interface {
	CanSend(s wire.DaemonSession) bool
	Deliver(ctx context.Context, s wire.DaemonSession, text string) error
}

const (
	// maxCandidates is the number of running sessions that the page lists.
	maxCandidates = 30
)

var errHarness = app.Refuse(app.Invalid, "OverSire links only Claude Code and OpenCode sessions to an artifact.")

// sessionLinks reads the link of an artifact against the session book. The state of a link comes
// from the book at each read, never from the record. No book makes each link broken.
type sessionLinks struct {
	sessions Sessions
	sender   Sender
	machine  string
	// waits tells if a feedback wait of the artifact is present. NewService sets it: a present waiter makes a link live.
	waits func(artifact string) bool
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

// view gives the link of the artifact as the daemon reads it now. A link to a session that the book sees takes its
// name from the book; a broken link keeps the name of the record. A present feedback wait makes a link that is not
// broken live: the waiter gets the next batch at once.
func (l *sessionLinks) view(artifact string, link *SessionLink) wire.ArtifactSessionLink {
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
	if v.State != wire.ArtifactSessionBroken && l.waits != nil && l.waits(artifact) {
		v.State, v.Reason = wire.ArtifactSessionLive, "An agent waits for feedback."
	}
	return v
}

// kept gives the session of a stored link, as the record keeps its name. The id is the book id,
// else the harness session id.
func (l *sessionLinks) kept(link SessionLink) wire.ArtifactSession {
	return wire.ArtifactSession{ID: cmp.Or(link.Session, link.HarnessSession), Machine: l.machine, Harness: link.Harness,
		Runtime: link.Runtime, HarnessSession: link.HarnessSession, Title: link.Title, Folder: link.Folder}
}

// typed gives the linked session that the daemon can type into now: the book sees it, it is not broken, and the
// sender takes it. A turn of the session does not stop the send: the runtime keeps the text for its next turn.
func (l *sessionLinks) typed(link *SessionLink) (wire.DaemonSession, bool) {
	if link == nil {
		return wire.DaemonSession{}, false
	}
	s, ok := l.find(*link)
	state, _ := l.state(s, true)
	if !ok || state == wire.ArtifactSessionBroken || l.sender == nil || !l.sender.CanSend(s) {
		return wire.DaemonSession{}, false
	}
	return s, true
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
		return wire.DaemonSession{}, app.Refuse(app.Invalid, "Give one of session, here or clear.")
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
		return wire.DaemonSession{}, app.Refuse(app.NotFound, "OverSire does not see the session %s on this daemon.", name)
	}
	if state, _ := l.state(s, true); state == wire.ArtifactSessionBroken {
		return wire.DaemonSession{}, app.Refuse(app.Conflict, "The session %s ended. Link a running session.", name)
	}
	return s, nil
}

// SessionPage gives the link of an artifact, the links before it and the sessions that a person
// can pick. ref is an id or a unique name. Errors: NotFound for an unknown artifact.
func (s *Service) SessionPage(ref string) (wire.ArtifactSessionPage, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactSessionPage{}, app.Refuse(app.NotFound, "No artifact %s.", ref)
	}
	return s.pageFor(rec), nil
}

// pageFor gives the session page of rec.
func (s *Service) pageFor(rec Record) wire.ArtifactSessionPage {
	page := wire.ArtifactSessionPage{Artifact: rec.ID, Link: s.links.view(rec.ID, rec.Session), History: []wire.ArtifactSessionLinkEntry{}, Sessions: s.links.candidates()}
	for _, l := range rec.Links {
		page.History = append(page.History, wire.ArtifactSessionLinkEntry{Session: s.links.kept(l), LinkedAt: l.At, Until: l.Until, By: l.By, Cause: l.Cause, Version: l.Version})
	}
	return page
}

// SetLink links the artifact to the session that in names, or clears its link with a clear.
// It closes the entry of the old link, writes the book and artifact.session.linked, and sends the
// frame. The same session again changes nothing and writes no event. cause says how the link
// came. Errors: the errors of resolve; NotFound for an unknown artifact; the error of Book.Put.
func (s *Service) SetLink(ctx context.Context, ref string, in wire.ArtifactSessionSet, a Actor, cause string) (wire.ArtifactSessionPage, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactSessionPage{}, app.Refuse(app.NotFound, "No artifact %s.", ref)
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
		keep = rec.Session != nil && rec.Session.names(target) && s.links.view(rec.ID, rec.Session).State != wire.ArtifactSessionBroken
	}
	if keep {
		return s.pageFor(rec), nil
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
	return s.pageFor(rec), nil
}

// linkWait moves the link of the artifact to the session of a feedback wait, with the cause wait. The old link goes
// to the history. A session that the book does not know keeps its harness session id. Any harness links: the wait
// shows that the session runs. The same session again changes nothing and writes no event.
func (s *Service) linkWait(ctx context.Context, rec Record, ses wire.DaemonSession, harnessSession, harness string) error {
	if ses.ID == "" {
		ses = wire.DaemonSession{HarnessSession: harnessSession, Harness: harness}
	}
	if cur := rec.Session; cur != nil && cur.names(ses) {
		return nil
	}
	by := Actor{Type: wire.ActorAgent, Name: cmp.Or(ses.Harness, harness), Via: "cli"}
	info := s.links.info(ses)
	prev := rec.setSession(&info, by.Name, "wait", s.now().UTC())
	if err := s.book.Put(rec); err != nil {
		return err
	}
	s.linkEvent(ctx, rec, prev, by)
	s.changed(rec)
	return nil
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
		case cur != nil && s.links.view(rec.ID, cur).State != wire.ArtifactSessionBroken:
			result = wire.ArtifactLinkOther
		default:
			info := s.links.info(target)
			prev, result = rec.setSession(&info, by, cause, s.now().UTC()), wire.ArtifactLinkLinked
		}
	}
	return prev, &wire.ArtifactLinkNote{Result: result, Link: s.links.view(rec.ID, rec.Session)}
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
		if link.Cause == "wait" {
			summary = fmt.Sprintf("Moved the link of %s to the %s session %s that waits for feedback", rec.Name, link.Harness, wire.Clip(cmp.Or(link.HarnessSession, link.Session), 8))
		}
	}
	if prev != nil {
		payload["previous"] = cmp.Or(prev.Session, prev.HarnessSession)
	}
	s.event(ctx, rec, in, wire.KindArtifactSessionLinked, a.Type, a.Name, a.Via, summary, payload)
}

// checkLinks sends a frame for each artifact whose link is not in the state of its last frame. A link with no
// frame yet is kept without a frame. Feedback.Run calls it on each change of the session book and on each tick: the
// watch channel of the book drops ids.
func (s *Service) checkLinks() {
	for _, rec := range s.book.List(Filter{}) {
		if rec.Session == nil {
			continue
		}
		state := s.links.view(rec.ID, rec.Session).State
		s.mu.Lock()
		last := s.sent[rec.ID]
		s.sent[rec.ID] = state
		s.mu.Unlock()
		if last != "" && last != state {
			s.changed(rec)
		}
	}
}

// LinkView gives the link of the artifact of rec to its session.
func (s *Service) LinkView(rec Record) wire.ArtifactSessionLink {
	return s.links.view(rec.ID, rec.Session)
}

// SessionCandidates gives the sessions that a person can pick for a link.
func (s *Service) SessionCandidates() []wire.ArtifactSession { return s.links.candidates() }
