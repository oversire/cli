// Package builtintest gives tests a new ticket store and its adapter.
package builtintest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// Account is the account of the built-in tracker.
var Account = vendors.AccountID{Provider: vendors.BuiltinID, ID: vendors.BuiltinAccount} //nolint:gochecknoglobals // a fixed value that no code changes

type Tracker interface {
	source.Tracker
	source.ProjectMaker
}

// Store gives a new ticket store, its database and its event log.
func Store(t testing.TB) (*tracker.Store, *store.DB, *event.Log) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	must(err)
	t.Cleanup(func() { db.Close() })
	log, err := event.New(t.Context(), db)
	must(err)
	s := tracker.New(db, log, t.TempDir(), time.Now)
	must(db.Migrate(t.Context(), "tracker", s.Module().Schema))
	return s, db, log
}

// Open gives the adapter with one new project for each key, the registry, the database and the event log of the store.
// Its web address is https://mac.test.
func Open(t testing.TB, keys ...string) (Tracker, *vendors.Registry, *store.DB, *event.Log) {
	t.Helper()
	s, db, log := Store(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	registry := vendors.NewRegistry(builtin.Descriptor(s, func() string { return "https://mac.test" }))
	p, err := registry.Make(vendors.Account{ID: Account})
	must(err)
	b := p.(Tracker)
	for _, key := range keys {
		_, err := b.CreateProject(t.Context(), source.ProjectDraft{Key: key, Name: key})
		must(err)
	}
	return b, registry, db, log
}
