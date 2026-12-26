package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// RowWriter writes the rows of the workers (session.Writer).
type RowWriter interface {
	AddSession(ctx context.Context, id string, d event.Draft)
}

// Rows writes the worker.* rows from the changes of the worker engine (the notify of NewEngine).
// The id has the time of the change, so a change that comes again does not write a second row.
type Rows struct {
	w    RowWriter
	mu   sync.Mutex
	seen map[string]bool
}

func NewRows(w RowWriter) *Rows {
	return &Rows{w: w, seen: map[string]bool{}}
}

// OnChange writes one row for the change.
func (r *Rows) OnChange(c Change) {
	payload, _ := json.Marshal(c.Payload) // strings and bools only: no error
	d := event.Draft{
		ID:   session.ID("worker", c.Record.Session, c.Kind, fmt.Sprint(c.At.UnixNano())),
		Kind: c.Kind, Item: c.Record.Item(), Session: c.Session, At: c.At, Via: "cli",
		Summary: c.summary(), Payload: payload,
	}
	switch c.Actor {
	case ActorSystem:
		d.ActorType, d.Actor = event.ActorSystem, "oversire"
	case ActorWorker:
		d.ActorType, d.Actor = event.ActorAgent, session.AgentActor(c.Record.Harness, c.Record.Model)
	default:
		d.ActorType, d.Actor = event.ActorAgent, session.AgentActor("claude", "")
	}
	r.mu.Lock()
	again := r.seen[d.ID]
	r.seen[d.ID] = true
	r.mu.Unlock()
	if !again {
		r.w.AddSession(context.Background(), c.Session, d)
	}
}

// summary is a fixed text. The question and the note go only in the payload.
func (c Change) summary() string {
	switch c.Kind {
	case KindWorkerStarted:
		return "Worker started: " + c.Record.Harness
	case KindWorkerAnswered:
		return fmt.Sprintf("Worker %v answered", c.Payload["request"])
	case KindWorkerNudged:
		if c.Payload["how"] == "interrupt" {
			return "Worker interrupted"
		}
		return "Worker sent a message"
	case KindWorkerEscalated:
		switch c.Payload["reason"] {
		case string(ReasonFallback):
			return "Worker escalated to you: no action in 10 min"
		case string(ReasonBudget):
			return "Worker escalated to you: time budget"
		case string(ReasonPace):
			return "Needs you: no work after the continues of the pace"
		}
		return "Worker escalated to you"
	case KindWorkerDone:
		if c.Payload["verdict"] == "blocked" {
			return "Worker blocked"
		}
		return "Worker done"
	}
	return c.Kind
}
