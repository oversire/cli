// Package fleettest opens the home store for a test.
package fleettest

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
)

// DB gives core.db of the folder dir with the state of the fleet.
func DB(t testing.TB, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := fleet.MoveState(t.Context(), dir, db); err != nil {
		t.Fatal(err)
	}
	return db
}

// Records gives the home store in the folder dir.
func Records(t testing.TB, dir string, shapes fleet.Shapes, clock func() time.Time) *fleet.Records {
	t.Helper()
	return fleet.NewRecords(DB(t, dir), shapes, clock)
}

// Secrets is the secret store of a test machine, in memory. Its zero value is ready.
type Secrets struct{ m sync.Map }

func (s *Secrets) Set(_ context.Context, account, value string) error {
	s.m.Store(account, value)
	return nil
}

func (s *Secrets) Get(_ context.Context, account string) (string, error) {
	v, _ := s.m.Load(account)
	out, _ := v.(string)
	return out, nil
}

func (s *Secrets) Delete(_ context.Context, account string) { s.m.Delete(account) }
