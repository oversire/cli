package main

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/queue"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// queueTick is the longest time between two looks of the queue at what runs.
const queueTick = time.Minute

// openQueue makes the work queue (OVERSIRE-1273).
func openQueue(o queue.Options) *queue.Queue {
	o.Runs = runbook.NewStarter(runbook.StartOptions{Desk: o.Desk, Board: o.Board, Books: o.Books})
	o.Now = time.Now
	return queue.New(o)
}

// openAutopilot makes the Autopilot switch over the parts of the queue (OVERSIRE-1273). parts gives what the status
// reads from the engine of the automations.
func openAutopilot(q *queue.Queue, o queue.Options, table *events.Store, machine string, parts queue.AutopilotOptions) *queue.Autopilot {
	return queue.NewAutopilot(queue.AutopilotOptions{Queue: q, Board: o.Board, Settings: o.Settings, Books: o.Books, Machine: machine,
		Holds: parts.Holds, Limits: parts.Limits, Runs: parts.Runs,
		Records: store.NewCollection[wire.QueueAutopilot](o.Store, "queue-autopilot", o.Device),
		Items:   store.NewCollection[wire.QueueAutopilotItem](o.Store, "queue-autopilot-items", o.Device),
		Global:  store.NewCollection[wire.QueueAutopilotGlobal](o.Store, "queue-autopilot-global", o.Device),
		Rows: func(ctx context.Context, project string) ([]wire.Event, error) {
			// An item record stays 7 days after its end.
			now := time.Now()
			list, err := table.Between(ctx, []string{wire.KindAutopilotItemStarted}, now.Add(-7*24*time.Hour), now.Add(time.Minute), events.MaxLimit)
			return slices.DeleteFunc(list, func(e wire.Event) bool { return !strings.EqualFold(e.Project, project) }), err
		},
		Ready: func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var page wire.DaemonRuntimesPage
			err := o.Desk.Call(ctx, o.Desk.Machine(), http.MethodGet, "/v1/runtimes", nil, &page)
			return err == nil && slices.ContainsFunc(page.Runtimes, func(r wire.DaemonRuntime) bool { return r.Reachable })
		},
		Now: time.Now})
}

// queueJob lets the queue of the home follow the work: after each Kick and each minute.
type queueJob struct {
	queue func() *queue.Queue // nil until the start of serve ends
	home  func() bool
	log   *slog.Logger
	kick  chan struct{}
}

func newQueueJob(q func() *queue.Queue, home func() bool, log *slog.Logger) *queueJob {
	return &queueJob{queue: q, home: home, log: log, kick: make(chan struct{}, 1)}
}

// Kick tells that the loaded work changed.
func (j *queueJob) Kick() {
	select {
	case j.kick <- struct{}{}:
	default:
	}
}

func (j *queueJob) Run(ctx context.Context) error {
	t := time.NewTicker(queueTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-j.kick:
		case <-t.C:
		}
		if !j.home() {
			continue
		}
		// The sessions machine can be asleep: the next round reads it again.
		if err := j.queue().Absorb(ctx); err != nil && ctx.Err() == nil {
			j.log.Debug("queue: follow the work", "err", err)
		}
	}
}

// ciPassed tells that the CI of each open pull request of an item passed, with at least one request.
func ciPassed(plan func() poll.Plan, feed *docs.Book) func(string) bool {
	itemOf := reviewItems(plan, feed.Changes)
	return func(key string) bool {
		found := false
		for _, r := range plan().Repos {
			open, _ := feed.Changes(r.Path)
			runs, _ := feed.Runs(r.Path)
			for _, c := range open {
				if !strings.EqualFold(itemOf(r.Path, c), key) {
					continue
				}
				// The last run of each workflow on the head of the request.
				last := map[string]wire.CIRun{}
				for _, run := range runs {
					if (run.HeadSha == c.HeadSHA || c.HeadSHA == "" && run.HeadBranch == c.HeadRefName) && run.CreatedAt >= last[run.WorkflowName].CreatedAt {
						last[run.WorkflowName] = run
					}
				}
				for _, run := range last {
					if run.Status != "completed" || !slices.Contains([]string{"success", "skipped", "neutral"}, run.Conclusion) {
						return false
					}
				}
				if len(last) == 0 {
					return false
				}
				found = true
			}
		}
		return found
	}
}
