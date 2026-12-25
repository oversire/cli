package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/actions"
	"github.com/oversire/cli/provider/bigtimer"
	"github.com/oversire/cli/provider/github"
	"github.com/oversire/cli/provider/oversire"
	"github.com/oversire/cli/provider/plane"
)

// providers is the registry of the vendors: one line for each adapter.
func providers(tickets *tracker.Store, web func() string) *provider.Registry {
	return provider.NewRegistry(
		oversire.Descriptor(tickets, web),
		plane.Descriptor(),
		bigtimer.Descriptor(),
		github.Descriptor(),
		actions.Descriptor(),
	)
}

// openTickets opens core.db and the ticket store in it. run does the jobs of the store until ctx ends.
func openTickets(ctx context.Context, data string) (tickets *tracker.Store, run func(context.Context) error, err error) {
	db, err := store.Open(ctx, filepath.Join(data, "core.db"))
	if err != nil {
		return nil, nil, err
	}
	events, err := event.New(ctx, db)
	if err == nil {
		tickets = tracker.New(db, events, filepath.Join(data, "tickets", "files"), time.Now)
		// The store serves the first request before run starts.
		err = db.Migrate(ctx, tickets.Module().Name, tickets.Module().Schema)
	}
	if err != nil {
		_ = db.Close() // the first error tells the cause
		return nil, nil, fmt.Errorf("the ticket store: %w", err)
	}
	return tickets, func(ctx context.Context) error {
		defer db.Close()
		return app.Run(ctx, db, events, tickets.Module())
	}, nil
}
