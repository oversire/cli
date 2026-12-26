package aijobs

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/settings"
)

const (
	jobTick  = time.Minute
	jobRetry = time.Hour // the wait after a job that failed
)

// Options are what the jobs of the daemon need.
type Options struct {
	AI       *ai.Client
	Out      *ai.Outputs
	Settings *settings.Book
	Owns     func() bool // (*lease.Keeper).Owns
	Now      func() time.Time
	Log      *slog.Logger
}

// Runner starts the jobs of the daemon (OVERSIRE-1187). Each job asks Owns again before each paid call and each write.
type Runner struct {
	o        Options
	explain  func(ctx context.Context, repo string, run checks.CIRun) error
	digest   *Digest
	findings *Findings
	start    time.Time

	mu    sync.Mutex
	tried map[string]bool // the failed runs that had their call
}

func NewRunner(o Options, explain func(ctx context.Context, repo string, run checks.CIRun) error, digest *Digest, findings *Findings) *Runner {
	return &Runner{o: o, explain: explain, digest: digest, findings: findings, start: o.Now(), tried: map[string]bool{}}
}

// Run looks at the jobs of a day and of a week each minute, until ctx ends.
func (r *Runner) Run(ctx context.Context) error {
	t := time.NewTicker(jobTick)
	defer t.Stop()
	var digestAfter, findingsAfter time.Time
	for {
		r.look(ctx, "digest", &digestAfter, r.digest.Due, r.digest.Make)
		r.look(ctx, "findings", &findingsAfter, r.findings.Due, func(ctx context.Context, _ time.Time) error {
			_, err := r.findings.rank(ctx, true)
			return err
		})
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (r *Runner) look(ctx context.Context, name string, after *time.Time, due func(time.Time) bool, job func(context.Context, time.Time) error) {
	now := r.o.Now()
	if ctx.Err() != nil || !r.o.Owns() || now.Before(*after) || !due(now) {
		return
	}
	run, line := obs.Unit(obs.WithLogger(ctx, r.o.Log), "job", "ai."+name)
	err := job(run, now)
	if ctx.Err() != nil {
		err = nil // the runner stops
	}
	if err != nil {
		*after = now.Add(jobRetry)
	}
	line.End(err)
}

// Failed takes the runs of one read of the poller and returns at once. It asks for the reason of each new failure
// that no session watches and that has none. A run has one call: a person asks for the next one.
func (r *Runner) Failed(repo string, runs []checks.CIRun, watched func(checks.CIRun) bool) {
	if !r.o.Settings.Now().AIJobs.CIExplain || !r.o.Owns() {
		return
	}
	for _, run := range runs {
		if run.Status != "completed" || run.Conclusion != "failure" {
			continue
		}
		if at, err := time.Parse(time.RFC3339, run.UpdatedAt); err != nil || at.Before(r.start) {
			continue
		}
		key := run.URL + "#" + strconv.Itoa(max(run.Attempt, 1))
		if _, ok := r.o.Out.Body(causeKind, key, &struct{}{}); ok || watched(run) || !r.o.AI.Ready() || !r.first(key) {
			continue
		}
		go func() {
			ctx, line := obs.Unit(obs.WithLogger(context.Background(), r.o.Log), "job", "ai.failedRun")
			line.Add(slog.String("run", run.URL))
			line.End(r.explain(ctx, repo, run))
		}()
	}
}

func (r *Runner) first(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	first := !r.tried[key]
	r.tried[key] = true
	return first
}
