// Package app runs the modules of the daemon: their tables, their consumers and their jobs.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
)

// Job is work of a module.
type Job struct {
	Name  string
	Every time.Duration // 0: long work that runs until ctx ends
	Run   func(ctx context.Context) error
}

// Module is one part of the daemon.
type Module struct {
	Name   string // also the owner of the schema steps
	Schema []store.Step
	React  []event.Consumer
	Jobs   []Job
}

// Run migrates each module in order, then runs the consumers and the jobs until ctx ends. A consumer or a long job
// that ends with an error stops all others, and Run gives the error.
func Run(ctx context.Context, db *store.DB, log *event.Log, modules ...Module) error {
	for _, m := range modules {
		if len(m.Schema) == 0 {
			continue // an owner can have the steps of its own package
		}
		if err := db.Migrate(ctx, m.Name, m.Schema); err != nil {
			return fmt.Errorf("app: %s: %w", m.Name, err)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg     sync.WaitGroup
		once   sync.Once
		failed error
	)
	start := func(module, name string, work func(context.Context) error) {
		wg.Go(func() {
			if err := work(ctx); err != nil && ctx.Err() == nil {
				once.Do(func() {
					failed = fmt.Errorf("app: %s %s: %w", module, name, err)
					cancel()
				})
			}
		})
	}
	for _, m := range modules {
		for _, c := range m.React {
			start(m.Name, c.Name, func(ctx context.Context) error { return log.Consume(ctx, c) })
		}
		for _, j := range m.Jobs {
			if j.Every == 0 {
				start(m.Name, j.Name, j.guarded)
				continue
			}
			start(m.Name, j.Name, func(ctx context.Context) error {
				j.timed(ctx, m.Name)
				return nil
			})
		}
	}
	wg.Wait()
	return failed
}

// timed runs the job now and then at its interval, each run as one unit of work.
func (j Job) timed(ctx context.Context, module string) {
	t := time.NewTicker(j.Every)
	defer t.Stop()
	for ctx.Err() == nil {
		unit, work := obs.Unit(obs.WithTrace(ctx, ""), "job", j.Name)
		work.Add(slog.String("module", module))
		work.End(j.guarded(unit))
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

// guarded runs the job. A panic is an error of the job.
func (j Job) guarded(ctx context.Context) (err error) {
	defer func() {
		if p := recover(); p != nil {
			slog.ErrorContext(ctx, "app: a job panicked", "name", j.Name, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return j.Run(ctx)
}

// Newer tells if latest is a higher version than current. A version that does not parse is never newer.
func Newer(latest, current string) bool {
	l, lpre, ok1 := parse(latest)
	c, cpre, ok2 := parse(current)
	if !ok1 || !ok2 {
		return false
	}
	for i := range 3 {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return cpre != "" && (lpre == "" || lpre > cpre)
}

func parse(v string) ([3]int, string, bool) {
	var n [3]int
	v = strings.TrimPrefix(v, "v")
	v, pre, _ := strings.Cut(v, "-")
	v, _, _ = strings.Cut(v, "+")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return n, "", false
	}
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 {
			return n, "", false
		}
		n[i] = x
	}
	return n, pre, true
}
