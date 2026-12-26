package conduct

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// maxConductRepos is the most repos in the payload of conduct.started and conduct.merged (event-kinds.json).
const maxConductRepos = 20

// RowWriter writes the rows of the runs (session.Writer).
type RowWriter interface {
	Add(ctx context.Context, d event.Draft)
}

// Rows writes the conduct.* rows from the changes of the conductor runs (conduct.Engine notify).
// The id has the time of the log line, so a line that a change shows again, or that comes again after a
// restart, has the same id and the store drops it.
type Rows struct {
	w    RowWriter
	mu   sync.Mutex
	seen map[string]bool
}

func NewRows(w RowWriter) *Rows {
	return &Rows{w: w, seen: map[string]bool{}}
}

// OnChange writes one row for each log line with an event kind that it did not see. The item is the ticket
// of the line, else the scope of the run. The summary is a fixed text and the payload comes from the run
// and from the ticket of the line. The text of the line stays in the record.
func (r *Rows) OnChange(run ConductRun) {
	for _, l := range run.Log {
		if l.Kind == "" {
			continue
		}
		id := session.ID("conduct", run.ID, l.Kind, cmp.Or(l.Key, "-"), strconv.FormatInt(l.At.UnixNano(), 10))
		r.mu.Lock()
		again := r.seen[id]
		r.seen[id] = true
		r.mu.Unlock()
		if again {
			continue
		}
		t := ticket(&run, l.Key)
		if l.Key != "" && t == nil {
			continue
		}
		summary, p := conductLine(run, l, t)
		d := event.Draft{ID: id, At: l.At, Kind: l.Kind, Item: cmp.Or(l.Key, run.Scope.Item), Machine: run.Machine,
			ActorType: l.ActorType, Actor: l.Actor, Via: "cli", Summary: summary, Payload: payload(p)}
		if t != nil {
			d.ParentItem = t.Parent
		}
		r.w.Add(context.Background(), d)
	}
}

// conductLine gives the summary and the payload of a line with a kind. t is the ticket of the line, or nil
// for a line about the run. A report or a merge that is not there gives the kind as the summary.
func conductLine(run ConductRun, l ConductLogLine, t *ConductWorker) (string, map[string]any) {
	p := map[string]any{"run": run.ID}
	switch l.Kind {
	case KindConductStarted:
		p["scope"], p["tickets"], p["slots"], p["workers"] = run.Scope.Kind, len(run.Tickets), run.Slots, run.Workers
		p["repos"] = run.Repos[:min(len(run.Repos), maxConductRepos)]
		return fmt.Sprintf("Run started: %d tickets on %s %s", len(run.Tickets), run.Scope.Kind,
			cmp.Or(run.Scope.ShortID, run.Scope.Epic, run.Scope.Key)), p
	case KindConductWorkerStarted:
		p["kind"], p["harness"], p["model"] = t.Kind, t.Harness, t.Model
		return fmt.Sprintf("Worker started: %s (%s)", l.Key, t.Kind), p
	case KindConductWorkerReported:
		if rep := t.Report; rep != nil {
			return rep.line(l.Key, p), p
		}
	case KindConductMerged:
		if m := t.Merge; m != nil {
			repos := slices.Sorted(maps.Keys(m.Commits))[:min(len(m.Commits), maxConductRepos)]
			gate := "skipped"
			if m.Gate != nil {
				gate = m.Gate.State
			}
			p["repos"], p["gate"] = repos, gate
			return fmt.Sprintf("Ticket merged: %s (%s), gate 2 %s", l.Key, strings.Join(repos, ", "), gate), p
		}
	case KindConductPaused:
		p["reason"] = run.Reason
		return "Run paused", p
	case KindConductResumed:
		return "Run resumed", p
	case KindConductFinished:
		outcome, merged := finishOutcome(run), 0
		for _, w := range run.Tickets {
			if w.State == WorkerMerged {
				merged++
			}
		}
		p["outcome"], p["merged"], p["tickets"] = outcome, merged, len(run.Tickets)
		if outcome == "merged" {
			outcome = "merged to main"
		}
		return fmt.Sprintf("Run finished: %s, %d of %d tickets merged", outcome, merged, len(run.Tickets)), p
	}
	return l.Kind, p
}

// line gives the summary of a report of the ticket key, and puts its counts in the payload.
func (rep *ConductReport) line(key string, p map[string]any) string {
	var passed, failed int
	for _, c := range rep.Tests {
		passed, failed = passed+c.Passed, failed+c.Failed
	}
	p["verdict"], p["commits"], p["passed"], p["failed"], p["differs"], p["open"] =
		rep.Verdict, len(rep.Commits), passed, failed, len(rep.Differs), len(rep.Open)
	s := fmt.Sprintf("Worker reported %s: %s, %d passed", key, rep.Verdict, passed)
	if failed > 0 {
		s += fmt.Sprintf(", %d failed", failed)
	}
	return s
}

// finishOutcome names how the run ended: merged to main, a wait for the user, a failed gate 3, or a stop.
func finishOutcome(r ConductRun) string {
	if f := r.Finish; f != nil {
		if f.Gate != nil && f.Gate.State == "failed" {
			return "failed"
		}
		if f.Stopped {
			return "waiting"
		}
	}
	switch r.State {
	case ConductWaiting:
		return "waiting"
	case ConductStopped:
		return "stopped"
	}
	return "merged"
}

func payload(m map[string]any) json.RawMessage {
	b, _ := json.Marshal(m)
	return b
}
