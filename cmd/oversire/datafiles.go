package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/artifact"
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
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/transcript"
	"github.com/oversire/cli/internal/vendors"
)

// dataFiles are core.db and telemetry.db of the data folder, with the events and the tickets on them.
type dataFiles struct {
	core, telemetry *corestore.DB
	rows            *events.Store
	tickets         *tracker.Store
}

// openDataFiles first moves an old events.db to the two files. config is the config folder of the daemon.
func openDataFiles(ctx context.Context, data, config string, log *slog.Logger) (_ *dataFiles, err error) {
	f := &dataFiles{}
	defer func() {
		if err != nil {
			err = errors.Join(err, f.close())
		}
	}()
	if f.core, err = corestore.Open(ctx, filepath.Join(data, "core.db")); err != nil {
		return nil, err
	}
	if err = events.Move(ctx, data, f.core, log); err != nil {
		return nil, err
	}
	if f.telemetry, err = corestore.Open(ctx, filepath.Join(data, "telemetry.db")); err != nil {
		return nil, err
	}
	// The docs are a copy of vendor data: the daemon reads them again, so it starts also when the copy fails.
	if err := poll.MoveState(ctx, data, f.telemetry); err != nil {
		log.Warn("docs: copy of the old feed", "err", err)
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
	if f.rows, err = events.New(ctx, f.core, f.telemetry, time.Now); err != nil {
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

// run does the jobs of the modules until ctx ends. Each day they clear the old private text of both files.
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
		})})...)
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
