// Package oversiretest gives tests the adapter of the ticket store on a new store.
package oversiretest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/oversire"
	"github.com/oversire/cli/wire"
)

// Account is the account of the built-in tracker.
var Account = wire.AccountID{Provider: provider.BuiltinID, ID: provider.BuiltinAccount}

type Tracker interface {
	provider.Tracker
	provider.ProjectMaker
}

// Open gives the adapter with one new project for each key, the registry, the database and the event log of the store.
// Its web address is https://mac.test.
func Open(t testing.TB, keys ...string) (Tracker, *provider.Registry, *store.DB, *event.Log) {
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
	registry := provider.NewRegistry(oversire.Descriptor(s, func() string { return "https://mac.test" }))
	p, err := registry.Make(provider.Account{ID: Account}, provider.Env{})
	must(err)
	b := p.(Tracker)
	for _, key := range keys {
		_, err := b.CreateProject(t.Context(), provider.ProjectDraft{Key: key, Name: key})
		must(err)
	}
	return b, registry, db, log
}
