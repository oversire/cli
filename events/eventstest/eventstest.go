// Package eventstest opens an event store for a test.
package eventstest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/core/store"
)

// Open gives a store on two new files in a temporary folder. A nil clock is time.Now.
func Open(t testing.TB, clock func() time.Time) *events.Store {
	t.Helper()
	dir := t.TempDir()
	open := func(name string) *store.DB {
		db, err := store.Open(t.Context(), filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	s, err := events.New(t.Context(), open("core.db"), open("telemetry.db"), clock)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
