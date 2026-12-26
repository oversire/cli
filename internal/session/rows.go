package session

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

// RowWriter writes the rows of a session (capture.Writer).
type RowWriter interface {
	AddFor(ctx context.Context, s DaemonSession, d event.Draft)
}

// SessionRows makes the rows of the sessions that have no hooks (the Orca screen, the oversire runtime) from the changes of
// the session book: session.started and ended, turn.started and ended, wait.started and ended. A session with hooks gets
// its rows from the hook calls.
type SessionRows struct {
	w  RowWriter
	mu sync.Mutex
	by map[string]*track
}

type track struct {
	state          SessionPhase
	turns          int
	turnID, waitID string
	waitReason     string
	turnAt, waitAt time.Time
}

func NewSessionRows(w RowWriter) *SessionRows {
	return &SessionRows{w: w, by: map[string]*track{}}
}

// OnSend takes a change of the book (Book.OnSend). It runs under the lock of the book.
func (r *SessionRows) OnSend(s DaemonSession, action string, at time.Time) {
	if slices.Contains(s.Sources, string(SessionSourceHook)) || action == "question" || action == ActionAuto || action == ActionLimit {
		return
	}
	r.mu.Lock()
	rows := r.rows(s, action, at)
	r.mu.Unlock()
	for _, d := range rows {
		r.w.AddFor(context.Background(), s, d)
	}
}

func (r *SessionRows) rows(s DaemonSession, action string, at time.Time) []event.Draft {
	c := &change{s: s, at: at, t: r.by[s.ID]}
	if c.t == nil {
		if action == "removed" {
			return nil
		}
		c.t = &track{}
		r.by[s.ID] = c.t
		c.sessionStarted()
	}
	switch SessionPhase(action) {
	case PhaseWorking:
		c.endWait(event.ActorHuman, EndAnswer)
		c.startTurn()
	case PhaseWaiting:
		switch s.Reason {
		case ReasonQuestion:
			c.startWait("question", false)
		case ReasonPermission:
			c.startWait("permission", false)
		default:
			c.startWait("input", false)
		}
	case PhaseDone, PhaseFailed, PhaseLimited:
		c.endWait(event.ActorAgent, EndAgent)
		c.endTurn(s.Reason == ReasonInterrupted)
		if s.Reason == ReasonQuestion {
			c.startWait("question", true)
		}
	}
	if action == "removed" {
		c.endWait(event.ActorSystem, EndSessionEnd)
		c.endTurn(false)
		c.out = append(c.out, c.row(KindSessionEnded, event.ActorSystem, "Session ended", map[string]any{"turns": c.t.turns}))
		delete(r.by, s.ID)
	}
	c.t.state = s.State
	return c.out
}

// change makes the rows of one change of a session.
type change struct {
	s   DaemonSession
	at  time.Time
	t   *track
	out []event.Draft
}

func (c *change) row(kind string, actor event.ActorType, summary string, payload map[string]any) event.Draft {
	d := event.Draft{ID: ID("session", c.s.ID, strconv.FormatInt(c.s.StateSince.UnixMilli(), 10), kind), At: c.at, Kind: kind,
		ActorType: actor, Via: "daemon", Summary: summary}
	if actor == event.ActorAgent {
		d.Actor = AgentActor(c.s.Harness, c.s.Model)
	}
	if payload != nil {
		d.Payload, _ = json.Marshal(payload) // the values are strings, numbers and booleans
	}
	return d
}

func (c *change) sessionStarted() {
	s := c.s
	started := c.at
	if s.StartedAt != nil {
		started = *s.StartedAt
	}
	pl := map[string]any{"harness": cmp.Or(s.Harness, "agent"), "runtime": s.Runtime}
	if s.Model != "" {
		pl["model"] = s.Model
	}
	if s.Cwd != "" {
		pl["cwd"] = s.Cwd
	}
	if s.Profile != "" {
		pl["profile"], pl["agent"] = s.Profile, s.Profile
	}
	if s.DefinedAccount != "" {
		pl["definedAccount"] = s.DefinedAccount
	}
	if len(s.EnvKeys) > 0 {
		pl["envKeys"] = s.EnvKeys
	}
	d := c.row(KindSessionStarted, event.ActorAgent, "Session started", pl)
	d.ID, d.At = ID("session", s.ID, strconv.FormatInt(started.UnixMilli(), 10), "started"), started
	c.out = append(c.out, d)
}

func (c *change) endWait(actor event.ActorType, cause WaitEnd) {
	t := c.t
	if t.waitID == "" {
		return
	}
	d := c.row(KindWaitEnded, actor, "Wait ended: "+t.waitReason, map[string]any{"reason": t.waitReason, "waitedSec": secs(c.at.Sub(t.waitAt)), "cause": cause})
	d.Corr, t.waitID = t.waitID, ""
	c.out = append(c.out, d)
}

func (c *change) startWait(reason string, atTurnEnd bool) {
	t := c.t
	if t.waitID != "" {
		return
	}
	pl := map[string]any{"reason": reason}
	if atTurnEnd {
		pl["atTurnEnd"] = true
	}
	d := c.row(KindWaitStarted, event.ActorAgent, "Waits for "+reason, pl)
	d.Corr = d.ID
	t.waitID, t.waitReason, t.waitAt = d.ID, reason, c.at
	c.out = append(c.out, d)
}

func (c *change) startTurn() {
	t := c.t
	if t.turnID != "" {
		return
	}
	t.turns++
	d := c.row(KindTurnStarted, event.ActorAgent, "Turn "+strconv.Itoa(t.turns)+" started", map[string]any{"turn": t.turns, "steer": t.turns > 1})
	d.Corr = d.ID
	t.turnID, t.turnAt = d.ID, c.at
	c.out = append(c.out, d)
}

func (c *change) endTurn(interrupted bool) {
	t := c.t
	if t.turnID == "" {
		return
	}
	pl := map[string]any{"turn": t.turns, "tools": 0, "durationSec": secs(c.at.Sub(t.turnAt))}
	if interrupted {
		pl["interrupted"] = true
	}
	if c.s.Runtime != "" {
		pl["runtime"] = c.s.Runtime
	}
	d := c.row(KindTurnEnded, event.ActorAgent, "Turn "+strconv.Itoa(t.turns)+" ended", pl)
	d.Corr, t.turnID = t.turnID, ""
	c.out = append(c.out, d)
}

func secs(d time.Duration) int {
	if d < 0 {
		return 0
	}
	return int(d.Round(time.Second) / time.Second)
}
