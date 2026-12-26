// Package approve keeps the approval settings: the home daemon owns them, each other daemon keeps a copy.
// Contract: approvals.json.
package approve

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/session"
)

var (
	// ErrStale: the revision of a Put is not the current revision.
	ErrStale = errors.New("the settings changed since you read them")
	// ErrInvalid: a value is not allowed.
	ErrInvalid = errors.New("the settings are not valid")
)

// StaleError is ErrStale with the current settings.
type StaleError struct{ Current session.ApprovalSettings }

func (e *StaleError) Error() string { return ErrStale.Error() }
func (e *StaleError) Unwrap() error { return ErrStale }

// Load reads the settings file. A missing file gives the defaults and no error.
// A bad file gives the defaults and the error. It takes no lock and uses no network, so the hook can call it.
func Load(path string) (session.ApprovalSettings, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return session.DefaultApprovalSettings(), nil
	}
	if err != nil {
		return session.DefaultApprovalSettings(), err
	}
	var s session.ApprovalSettings
	if err := json.Unmarshal(b, &s); err != nil {
		return session.DefaultApprovalSettings(), fmt.Errorf("%s: %w", path, err)
	}
	if err := s.Validate(); err != nil {
		return session.DefaultApprovalSettings(), fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// Store keeps the settings file of this daemon.
type Store struct {
	path  string
	clock func() time.Time
	mu    sync.Mutex
}

func NewStore(path string, clock func() time.Time) *Store {
	if clock == nil {
		clock = time.Now
	}
	return &Store{path: path, clock: clock}
}

// Get gives the settings. A missing or bad file gives the defaults.
func (s *Store) Get() session.ApprovalSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, _ := Load(s.path)
	return cur
}

// Put is for the home daemon. It checks the revision, raises it, and writes the file.
func (s *Store) Put(next session.ApprovalSettings, by string) (session.ApprovalSettings, error) {
	if err := next.Validate(); err != nil {
		return session.ApprovalSettings{}, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, _ := Load(s.path)
	if next.Revision != cur.Revision {
		return session.ApprovalSettings{}, &StaleError{Current: cur}
	}
	now := s.clock().UTC()
	next.Revision, next.UpdatedAt, next.UpdatedBy = cur.Revision+1, &now, by
	if err := config.WriteJSON(s.path, next); err != nil {
		return session.ApprovalSettings{}, err
	}
	return next, nil
}

// Copy is for a member daemon. It writes the value of home as it is when its revision or updatedAt differs.
func (s *Store) Copy(home session.ApprovalSettings) (changed bool, err error) {
	if err := home.Validate(); err != nil {
		return false, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, _ := Load(s.path)
	if cur.Revision == home.Revision && sameTime(cur.UpdatedAt, home.UpdatedAt) {
		return false, nil
	}
	if err := config.WriteJSON(s.path, home); err != nil {
		return false, err
	}
	return true, nil
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
