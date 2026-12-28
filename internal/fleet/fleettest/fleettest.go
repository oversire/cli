// Package fleettest opens the home store for a test.
package fleettest

import (
	"context"
	"errors"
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

// Secrets keeps the credentials of a test in memory.
type Secrets struct {
	mu sync.Mutex
	m  map[string]string
}

// NewSecrets gives an empty store.
func NewSecrets() *Secrets { return &Secrets{m: map[string]string{}} }

// Set keeps the value of the account.
func (s *Secrets) Set(_ context.Context, account, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[account] = value
	return nil
}

// Get gives the value of the account.
func (s *Secrets) Get(_ context.Context, account string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.m[account]; ok {
		return v, nil
	}
	return "", errors.New("none")
}

// Delete drops the value of the account.
func (s *Secrets) Delete(_ context.Context, account string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, account)
}
