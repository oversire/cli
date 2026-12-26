package runbook

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/session"
)

// RowWriter queues event rows and completes each from the session of the book with that id (capture.Writer).
type RowWriter interface {
	Add(ctx context.Context, d event.Draft)
	AddSession(ctx context.Context, id string, d event.Draft)
}

// RunRows writes plan.started and the runbook.step_* rows from the changes of the runs (Engine notify).
// The ids are fixed, so the store drops a row that comes again after a restart.
type RunRows struct {
	w    RowWriter
	mu   sync.Mutex
	seen map[string]bool // run, run/step/round/started, run/step/round/ended
}

func NewRunRows(w RowWriter) *RunRows {
	return &RunRows{w: w, seen: map[string]bool{}}
}

// OnChange writes a row for each new run, step start and step end.
func (r *RunRows) OnChange(ctx context.Context, run RunbookRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	book := cmp.Or(run.Runbook.Name, run.Runbook.ID)
	base := event.Draft{Item: run.Item.Key, Repo: run.Repo, Machine: run.Machine,
		ActorType: event.ActorSystem, Actor: "oversire", Via: "runbook"}
	if r.once(run.ID) {
		d := base
		d.ID, d.Kind, d.At = session.ID("runbook", run.ID, "started"), launch.KindPlanStarted, run.Started
		d.Summary = "Runbook " + book
		d.Payload = payload(map[string]any{"runbook": book, "run": run.ID})
		r.w.Add(ctx, d)
	}
	for _, s := range run.Steps {
		name := s.Step
		if st := run.Runbook.Step(s.Step); st != nil && st.Name != "" {
			name = st.Name
		}
		round := fmt.Sprint(s.Round)
		p := map[string]any{"run": run.ID, "runbook": book, "step": s.Step, "index": max(run.Runbook.Index(s.Step), 0)}
		d := base
		d.Session = s.DaemonSession
		if (s.Started != nil || s.State.Live()) && r.once(session.ID(run.ID, s.Step, round, "started")) {
			d.ID, d.Kind, d.At = session.ID("runbook", run.ID, s.Step, round, "started"), KindRunbookStepStarted, timeOr(s.Started, run.Updated)
			d.Summary = "Step " + name
			d.Payload = payload(p)
			r.w.AddSession(ctx, s.DaemonSession, d)
		}
		if (s.Ended != nil || (!s.State.Live() && s.State != StepWaits)) && r.once(session.ID(run.ID, s.Step, round, "ended")) {
			d.ID, d.Kind, d.At = session.ID("runbook", run.ID, s.Step, round, "ended"), KindRunbookStepEnded, timeOr(s.Ended, run.Updated)
			d.Summary = fmt.Sprintf("Step %s: %s", name, s.State)
			if s.Note != "" {
				d.Summary += ". " + s.Note
			}
			p["state"] = string(s.State)
			if s.Started != nil && s.Ended != nil {
				p["durationSec"] = int(s.Ended.Sub(*s.Started).Seconds())
			}
			d.Payload = payload(p)
			r.w.AddSession(ctx, s.DaemonSession, d)
		}
	}
}

// once is true the first time it sees key.
func (r *RunRows) once(key string) bool {
	if r.seen[key] {
		return false
	}
	r.seen[key] = true
	return true
}

func timeOr(t *time.Time, or time.Time) time.Time {
	if t != nil {
		return *t
	}
	return or
}

func payload(m map[string]any) json.RawMessage {
	b, _ := json.Marshal(m)
	return b
}
