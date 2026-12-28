package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/checks/testmap"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/snap"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/notify/alerts"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/enhance"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/transcript"
	"github.com/oversire/cli/internal/vendors"
)

// dataFiles are core.db and telemetry.db of the data folder, with the events and the tickets on them.
type dataFiles struct {
	core, telemetry *corestore.DB
	rows            *usage.Events
	tickets         *tracker.Store
	old             *corestore.OldFiles
	log             *slog.Logger
}

// openDataFiles first moves an old events.db to the two files. config is the config folder of the daemon.
func openDataFiles(ctx context.Context, data, config string, log *slog.Logger) (_ *dataFiles, err error) {
	f := &dataFiles{log: log}
	defer func() {
		if err != nil {
			err = errors.Join(err, f.close())
		}
	}()
	if f.core, err = corestore.Open(ctx, filepath.Join(data, "core.db")); err != nil {
		return nil, err
	}
	if err = usage.MoveEvents(ctx, data, f.core, log); err != nil {
		return nil, err
	}
	if f.telemetry, err = corestore.Open(ctx, filepath.Join(data, "telemetry.db")); err != nil {
		return nil, err
	}
	// The docs are a copy of vendor data: the daemon reads them again, so it starts also when the copy fails.
	if err := poll.MoveState(ctx, data, f.telemetry); err != nil {
		log.Warn("docs: copy of the old feed", "err", err)
	}
	// The relations are a cache of vendor data too.
	if err := work.MoveState(ctx, data, f.telemetry); err != nil {
		log.Warn("work: copy of the old relations", "err", err)
	}
	// A lost offset or tie state costs one more read or pass, and the row ids drop the repeats. So the daemon starts
	// also when a copy fails.
	for _, move := range []func(context.Context, string, *corestore.DB) error{transcript.MoveState, usage.MoveState} {
		if err := move(ctx, data, f.telemetry); err != nil {
			log.Warn("usage: copy of the old state", "err", err)
		}
	}
	if err = ci.MoveBook(ctx, data, f.telemetry, log); err != nil {
		return nil, err
	}
	if f.rows, err = usage.NewEvents(ctx, f.core, f.telemetry, time.Now); err != nil {
		return nil, err
	}
	f.tickets = tracker.New(f.core, f.rows.Log(), filepath.Join(data, "tickets", "files"), time.Now)
	// The store serves the first request before run starts.
	m := f.tickets.Module()
	if err = f.core.Migrate(ctx, m.Name, m.Schema); err != nil {
		return nil, fmt.Errorf("the ticket store: %w", err)
	}
	// The settings of the pace were in the config folder.
	paceState := func(ctx context.Context, data string, db *corestore.DB) error {
		return pace.MoveState(ctx, data, config, db)
	}
	f.old = &corestore.OldFiles{
		Data: data, DBs: []*corestore.DB{f.core, f.telemetry}, Unused: backup.Unused,
		Folder: map[string]string{"pace.json": config},
		Empty:  []string{"automation", "ci", "conduct", "groom", "reviews", "runbooks", "sessions", "worker-sessions"},
	}
	// Each module makes its tables and copies its old state before the daemon builds anything.
	for _, move := range []func(context.Context, string, *corestore.DB) error{
		fleet.MoveState, vendors.MoveState, agentaccount.MoveState, agentsecret.MoveState, ai.MoveState,
		verify.MoveState, finding.MoveState, testmap.MoveState, binding.MoveState, gitwatch.MoveState, review.MoveState,
		artifact.MoveState, session.MoveState, worker.MoveState, paceState, enhance.MoveState, groom.MoveState,
		automation.MoveState, conduct.MoveState, alerts.MoveState, runbook.MoveState, snap.MoveState, ci.MoveState,
	} {
		if err = move(ctx, data, f.core); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// moveOld moves the copied old files to <data>/old. The last backup must have their content.
func (f *dataFiles) moveOld(ctx context.Context, b backup.Status, now time.Time) {
	moved, unsaved, err := f.old.Move(ctx, now, b.LastGood)
	if moved.Files > 0 {
		f.log.Info("old files: moved to the folder old", "files", moved.Files, "bytes", moved.Bytes)
	}
	if unsaved > 0 {
		reason := "no good backup after the copy"
		if b.Folder == "" {
			reason = "no backup folder is set"
		}
		f.log.Info("old files: not moved", "files", unsaved, "reason", reason)
	}
	if err != nil {
		f.log.Warn("old files: move", "err", err)
	}
}

// deleteOld removes the files that are in <data>/old for 14 days.
func (f *dataFiles) deleteOld(ctx context.Context, now time.Time) error {
	gone, err := f.old.Delete(ctx, now)
	if gone.Files > 0 {
		f.log.Info("old files: deleted", "files", gone.Files, "bytes", gone.Bytes)
	}
	return err
}

// run does the jobs of the modules until ctx ends. Each day they clear the old private text of both databases, and
// delete the files of <data>/old.
func (f *dataFiles) run(ctx context.Context, modules ...app.Module) error {
	daily := func(run func(context.Context) error) []app.Job {
		return []app.Job{{Name: "prune", Every: 24 * time.Hour, Run: run}}
	}
	return app.Run(ctx, f.core, f.rows.Log(), append(modules, f.tickets.Module(),
		app.Module{Name: "event", Jobs: daily(func(ctx context.Context) error {
			_, err := f.rows.Log().Prune(ctx, time.Now().Add(-usage.Keep))
			return err
		})},
		app.Module{Name: "telemetry", Jobs: daily(func(ctx context.Context) error {
			_, err := f.rows.Usage().Prune(ctx, time.Now())
			return err
		})},
		app.Module{Name: "old", Jobs: daily(func(ctx context.Context) error { return f.deleteOld(ctx, time.Now()) })})...)
}

func (f *dataFiles) close() error {
	var errs []error
	for _, db := range []*corestore.DB{f.telemetry, f.core} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	return errors.Join(errs...)
}

// buildTickets builds the tickets of the home.
func (dm *daemon) buildTickets(ctx context.Context, p *parts) error {
	dbs := p.dbs
	tickets := webserver.NewTicketHome(dbs.tickets)
	p.tickets = tickets
	return nil
}
