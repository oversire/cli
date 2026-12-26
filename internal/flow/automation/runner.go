// Package automation is the automatic work of the home daemon (OVERSIRE-1292).
package automation

import (
	"context"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/settings"
)

// Job is one automation. A job never runs two times at the same time.
type Job struct {
	Name  string
	Every time.Duration                   // 0 is one minute
	Look  func(ctx context.Context) error // compares the state and acts; an error goes to the log
}

// Runner runs each job at the start, after Wake and at its interval.
type Runner struct {
	log   *slog.Logger
	jobs  []Job
	bells []chan struct{}
	since atomic.Pointer[time.Time]
}

func NewRunner(log *slog.Logger, jobs ...Job) *Runner {
	r := &Runner{log: log, jobs: jobs}
	for range jobs {
		r.bells = append(r.bells, make(chan struct{}, 1))
	}
	return r
}

// Wake makes each job look again. It never blocks. A nil runner has no job.
func (r *Runner) Wake() {
	if r == nil {
		return
	}
	for _, bell := range r.bells {
		select {
		case bell <- struct{}{}:
		default:
		}
	}
}

// Module wakes the jobs on the event rows. machine is the name of this daemon.
func (r *Runner) Module(machine string) app.Module {
	return app.Module{Name: "automation", React: []event.Consumer{{
		Name:   "flow.automation",
		Kinds:  []string{settings.KindSettingsChanged, settings.KindProjectSettingsChanged, "review.*", "runbook.*"},
		MaxAge: 10 * time.Minute,
		Handle: func(_ context.Context, _ *store.Tx, row event.Row) error {
			// This daemon calls Wake for its own reviews and runs, because some of their changes write no row.
			own := row.Machine == machine && (strings.HasPrefix(row.Kind, "review.") || strings.HasPrefix(row.Kind, "runbook."))
			if !own {
				r.Wake()
			}
			return nil
		},
	}}}
}

// Since is the start of the last Run.
func (r *Runner) Since() time.Time {
	if t := r.since.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

// Run is for lease.NewKeeper. It returns when each job ended.
func (r *Runner) Run(ctx context.Context) error {
	start := time.Now()
	r.since.Store(&start)
	var wg sync.WaitGroup
	for n, job := range r.jobs {
		wg.Go(func() { r.run(ctx, job, r.bells[n]) })
	}
	wg.Wait()
	return nil
}

func (r *Runner) run(ctx context.Context, job Job, bell <-chan struct{}) {
	every := job.Every
	if every == 0 {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	logged := map[string]time.Time{} // the text of an error → its last log line
	for ctx.Err() == nil {
		look, line := obs.Unit(obs.WithLogger(ctx, r.log), "job", job.Name)
		line.Read()
		err := job.Look(look)
		if ctx.Err() != nil {
			err = nil // the runner stops
		}
		if err != nil {
			maps.DeleteFunc(logged, func(_ string, at time.Time) bool { return time.Since(at) >= time.Hour })
			if _, ok := logged[err.Error()]; ok {
				line.Level(slog.LevelDebug) // the same failure as in the last hour
			} else {
				logged[err.Error()] = time.Now()
			}
		}
		line.End(err)
		select {
		case <-ctx.Done():
		case <-t.C:
		case <-bell:
		}
	}
}
