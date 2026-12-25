package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/core/app"
	corestore "github.com/oversire/cli/internal/core/store"
)

// dataFiles are core.db and telemetry.db of the data folder, with the events on them.
type dataFiles struct {
	core, telemetry *corestore.DB
	rows            *events.Store
}

// openDataFiles first moves an old events.db to the two files.
func openDataFiles(ctx context.Context, data string, log *slog.Logger) (_ *dataFiles, err error) {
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
	if f.rows, err = events.New(ctx, f.core, f.telemetry, time.Now); err != nil {
		return nil, err
	}
	return f, nil
}

// prune clears the old private text of both files each day, until ctx ends.
func (f *dataFiles) prune(ctx context.Context) error {
	daily := func(run func(context.Context) error) []app.Job {
		return []app.Job{{Name: "prune", Every: 24 * time.Hour, Run: run}}
	}
	return app.Run(ctx, f.core, f.rows.Log(),
		app.Module{Name: "event", Jobs: daily(func(ctx context.Context) error {
			_, err := f.rows.Log().Prune(ctx, time.Now().Add(-events.Keep))
			return err
		})},
		app.Module{Name: "telemetry", Jobs: daily(func(ctx context.Context) error {
			_, err := f.rows.Prune(ctx, time.Now())
			return err
		})})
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
