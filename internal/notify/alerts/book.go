// Package alerts reports the open waits of the group to the cloud hub (cloud alerts, alerts.json).
// The home daemon keeps the open waits from its events table, checks that their sessions still run,
// and sends a full snapshot on each change and at each interval. The hub keeps the timers.
package alerts

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// maxEnded is the most ends that wait for the next report. The older ones drop.
const maxEnded = 500

// The app has the same limits and rule (stuckQueues in verify_book.swift).
const (
	queueStuck = 15 * time.Minute
	queueClear = 5 * time.Minute
)

// Wait is one open wait. Text stays on the home unless the settings ask for it.
type Wait struct {
	Report ReportedWait
	Text   string
}

// Rows reads the rows of the events table (events.Store).
type Rows interface {
	Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]event.Record, error)
}

// Book holds the open waits of all machines, by wait id, and the ends since the last report.
type Book struct {
	clock func() time.Time

	mu    sync.Mutex
	open  map[string]Wait
	ended []EndedWait
}

func NewBook(clock func() time.Time) *Book {
	return &Book{clock: clock, open: map[string]Wait{}}
}

// Load builds the open set from the rows since since. The ends of these rows do not go to the end list.
func (b *Book) Load(ctx context.Context, rows Rows, since time.Time) error {
	kinds := []string{session.KindWaitStarted, session.KindWaitEnded, session.KindSessionEnded}
	got, err := rows.Between(ctx, kinds, since, b.clock().Add(time.Minute), 100_000)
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
func (b *Book) Apply(rows []event.Record) (changed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range rows {
		switch e.Kind {
		case session.KindWaitStarted:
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
			b.open[e.ID] = Wait{Text: p.Question, Report: ReportedWait{ID: e.ID, Session: e.Session, Machine: e.Machine, Request: req,
				StartedAt: e.At, Repo: e.Repo, Project: e.Project, Item: e.Item}}
			changed = true
		case session.KindWaitEnded:
			var p struct {
				Cause session.WaitEnd `json:"cause"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			if p.Cause == "" {
				p.Cause = session.EndAnswer
			}
			changed = b.end(e.Corr, p.Cause, e.At) || changed
		case session.KindSessionEnded:
			for id, w := range b.open {
				if w.Report.Machine == e.Machine && w.Report.Session == e.Session {
					changed = b.end(id, session.EndSessionEnd, e.At) || changed
				}
			}
		}
	}
	return changed
}

// end removes one wait and adds it to the end list. The caller holds the lock.
func (b *Book) end(id string, how session.WaitEnd, at time.Time) bool {
	if _, ok := b.open[id]; !ok {
		return false
	}
	delete(b.open, id)
	b.ended = append(b.ended, EndedWait{ID: id, End: how, At: at})
	if n := len(b.ended) - maxEnded; n > 0 {
		b.ended = slices.Delete(b.ended, 0, n)
	}
	return true
}

// RequestOf gives the alert request of a wait.started payload. An input or a review wait gives false.
func RequestOf(payload json.RawMessage) (AlertRequest, bool) {
	var p struct {
		Reason    string `json:"reason"`
		AtTurnEnd bool   `json:"atTurnEnd"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return "", false
	}
	switch p.Reason {
	case "permission":
		return AlertPermission, true
	case "plan":
		return AlertPlan, true
	case "question":
		if p.AtTurnEnd {
			return AlertTurnQuestion, true
		}
		return AlertQuestion, true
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
func (b *Book) TakeEnded() []EndedWait {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.ended
	b.ended = nil
	if out == nil {
		out = []EndedWait{}
	}
	return out
}

// Requeue puts back the ends of a failed report, before the newer ends.
func (b *Book) Requeue(ended []EndedWait) {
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
		// A queue wait has no real session.
		if w.Report.Request != AlertVerifyQueue && w.Report.Machine == machine && !alive(w.Report.Session) {
			changed = b.end(id, session.EndGone, now) || changed
		}
	}
	return changed
}

// verifyQueue is the Verify queue of one machine.
type verifyQueue struct {
	oldest          time.Time
	waiting, active int
	stalled         bool
}

func (q verifyQueue) text(now time.Time) string {
	waits, cause := "runs wait", fmt.Sprintf("%d runs are active.", q.active)
	if q.waiting == 1 {
		waits = "run waits"
	}
	switch {
	case q.stalled:
		cause = "A run has no output and no CPU."
	case q.active == 0:
		cause = "No run is active."
	case q.active == 1:
		cause = "1 run is active."
	}
	return fmt.Sprintf("%d %s. The oldest waits %d min. %s", q.waiting, waits, int(now.Sub(q.oldest)/time.Minute), cause)
}

// verifyQueues gives the Verify queue of each machine of runs.
func verifyQueues(runs []checks.VerifyRun) map[string]verifyQueue {
	queues := map[string]verifyQueue{}
	for _, r := range runs {
		q := queues[r.Machine]
		switch {
		case r.State == checks.VerifyRunning:
			q.active++
			q.stalled = q.stalled || r.Stalled()
		// A placed run never waits in the queue of the member that takes it.
		case r.State == checks.VerifyQueued && (r.Requester == "" || r.Requester == r.Machine):
			q.waiting++
			if q.oldest.IsZero() || r.QueuedAt.Before(q.oldest) {
				q.oldest = r.QueuedAt
			}
		}
		queues[r.Machine] = q
	}
	return queues
}

// SetQueues opens one wait for each stuck Verify queue and ends it when the queue is clear.
func (b *Book) SetQueues(runs []checks.VerifyRun, now time.Time) {
	queues := verifyQueues(runs)
	b.mu.Lock()
	defer b.mu.Unlock()
	open := map[string]string{} // machine to wait id
	for id, w := range b.open {
		if w.Report.Request != AlertVerifyQueue {
			continue
		}
		if q := queues[w.Report.Machine]; q.waiting == 0 || now.Sub(q.oldest) < queueClear {
			b.end(id, session.EndGone, now)
		} else {
			open[w.Report.Machine] = id
		}
	}
	for m, q := range queues {
		id, ok := open[m]
		if !ok {
			if q.waiting == 0 || now.Sub(q.oldest) < queueStuck {
				continue
			}
			session := "verify-queue:" + m
			id = fmt.Sprintf("%s:%d", session, q.oldest.UnixMilli())
			b.open[id] = Wait{Report: ReportedWait{ID: id, Session: session, Machine: m, Request: AlertVerifyQueue, StartedAt: q.oldest.UTC()}}
		}
		w := b.open[id]
		w.Text = q.text(now)
		b.open[id] = w
	}
}

// Queues gives the open queue waits, the oldest first, without their text.
func (b *Book) Queues() []ReportedWait {
	var out []ReportedWait
	for _, w := range b.Open() {
		if w.Report.Request == AlertVerifyQueue {
			out = append(out, w.Report)
		}
	}
	return out
}

// RestoreQueues puts back the queue waits of Queues after a restart.
func (b *Book) RestoreQueues(ws []ReportedWait) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, w := range ws {
		b.open[w.ID] = Wait{Report: w}
	}
}
