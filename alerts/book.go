// Package alerts reports the open waits of the group to the cloud hub (cloud alerts, alerts.json).
// The home daemon keeps the open waits from its events table, checks that their sessions still run,
// and sends a full snapshot on each change and at each interval. The hub keeps the timers.
package alerts

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/wire"
)

// maxEnded is the most ends that wait for the next report. The older ones drop.
const maxEnded = 500

// Wait is one open wait. Text stays on the home unless the settings ask for it.
type Wait struct {
	Report wire.ReportedWait
	Text   string
}

// Rows reads the rows of the events table (events.Store).
type Rows interface {
	Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]wire.Event, error)
}

// Book holds the open waits of all machines, by wait id, and the ends since the last report.
type Book struct {
	clock func() time.Time

	mu    sync.Mutex
	open  map[string]Wait
	ended []wire.EndedWait
}

func NewBook(clock func() time.Time) *Book {
	return &Book{clock: clock, open: map[string]Wait{}}
}

var waitKinds = []string{wire.KindWaitStarted, wire.KindWaitEnded, wire.KindSessionEnded}

// Load builds the open set from the rows since since. The ends of these rows do not go to the end list.
func (b *Book) Load(ctx context.Context, rows Rows, since time.Time) error {
	got, err := rows.Between(ctx, waitKinds, since, b.clock().Add(time.Minute), 100_000)
	if err != nil {
		return err
	}
	b.Apply(got)
	b.mu.Lock()
	b.ended = nil
	b.mu.Unlock()
	return nil
}

// Apply takes new rows. It tells if the open set changed.
func (b *Book) Apply(rows []wire.Event) (changed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range rows {
		switch e.Kind {
		case wire.KindWaitStarted:
			req, ok := RequestOf(e.Payload)
			if !ok || e.Session == "" || e.Machine == "" {
				continue
			}
			if _, dup := b.open[e.ID]; dup {
				continue
			}
			var p struct {
				Question string `json:"question"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			b.open[e.ID] = Wait{Text: p.Question, Report: wire.ReportedWait{ID: e.ID, Session: e.Session, Machine: e.Machine, Request: req,
				StartedAt: e.At, Repo: e.Repo, Project: e.Project, Item: e.Item}}
			changed = true
		case wire.KindWaitEnded:
			var p struct {
				Cause wire.WaitEnd `json:"cause"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			if p.Cause == "" {
				p.Cause = wire.EndAnswer
			}
			changed = b.end(e.Corr, p.Cause, e.At) || changed
		case wire.KindSessionEnded:
			for id, w := range b.open {
				if w.Report.Machine == e.Machine && w.Report.Session == e.Session {
					changed = b.end(id, wire.EndSessionEnd, e.At) || changed
				}
			}
		}
	}
	return changed
}

// end removes one wait and adds it to the end list. The caller holds the lock.
func (b *Book) end(id string, how wire.WaitEnd, at time.Time) bool {
	if _, ok := b.open[id]; !ok {
		return false
	}
	delete(b.open, id)
	b.ended = append(b.ended, wire.EndedWait{ID: id, End: how, At: at})
	if n := len(b.ended) - maxEnded; n > 0 {
		b.ended = slices.Delete(b.ended, 0, n)
	}
	return true
}

// RequestOf gives the alert request of a wait.started payload. An input or a review wait gives false.
func RequestOf(payload json.RawMessage) (wire.AlertRequest, bool) {
	var p struct {
		Reason    string `json:"reason"`
		AtTurnEnd bool   `json:"atTurnEnd"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return "", false
	}
	switch p.Reason {
	case "permission":
		return wire.AlertPermission, true
	case "plan":
		return wire.AlertPlan, true
	case "question":
		if p.AtTurnEnd {
			return wire.AlertTurnQuestion, true
		}
		return wire.AlertQuestion, true
	}
	return "", false
}

// Open gives the open waits, the oldest first.
func (b *Book) Open() []Wait {
	b.mu.Lock()
	out := make([]Wait, 0, len(b.open))
	for _, w := range b.open {
		out = append(out, w)
	}
	b.mu.Unlock()
	slices.SortFunc(out, func(x, y Wait) int {
		if c := x.Report.StartedAt.Compare(y.Report.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(x.Report.ID, y.Report.ID)
	})
	return out
}

// Machines gives the machines that have open waits.
func (b *Book) Machines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, w := range b.open {
		if !slices.Contains(out, w.Report.Machine) {
			out = append(out, w.Report.Machine)
		}
	}
	slices.Sort(out)
	return out
}

// TakeEnded gives the ends since the last call and empties the list.
func (b *Book) TakeEnded() []wire.EndedWait {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.ended
	b.ended = nil
	if out == nil {
		out = []wire.EndedWait{}
	}
	return out
}

// Requeue puts back the ends of a failed report, before the newer ends.
func (b *Book) Requeue(ended []wire.EndedWait) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ended = append(slices.Clone(ended), b.ended...)
	if n := len(b.ended) - maxEnded; n > 0 {
		b.ended = slices.Delete(b.ended, 0, n)
	}
}

// Gone removes the waits of machine whose session is not alive. It tells if the open set changed.
func (b *Book) Gone(machine string, alive func(session string) bool) (changed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	for id, w := range b.open {
		if w.Report.Machine == machine && !alive(w.Report.Session) {
			changed = b.end(id, wire.EndGone, now) || changed
		}
	}
	return changed
}
