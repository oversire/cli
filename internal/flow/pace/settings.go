package pace

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

var (
	// ErrStale: the revision of a Put is not the current revision.
	ErrStale = errors.New("the settings changed since you read them")
	// ErrInvalid: a value is not allowed.
	ErrInvalid = errors.New("the settings are not valid")
)

// StaleError is ErrStale with the current settings.
type StaleError struct{ Current PaceSettings }

func (e *StaleError) Error() string { return ErrStale.Error() }
func (e *StaleError) Unwrap() error { return ErrStale }

// Store keeps the settings of this daemon.
type Store struct {
	docs  *store.Docs
	clock func() time.Time
	// OnChange runs after a Put saved the settings.
	OnChange func()
	mu       sync.Mutex
}

func NewStore(db *store.DB, clock func() time.Time) *Store {
	if clock == nil {
		clock = time.Now
	}
	return &Store{docs: db.Docs(stateKind), clock: clock}
}

// Get gives the settings. A missing or bad document gives the defaults.
func (s *Store) Get() PaceSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current()
}

// current reads the settings. The caller holds s.mu.
func (s *Store) current() PaceSettings {
	var out PaceSettings
	if found, err := s.docs.Get(context.Background(), settingsID, &out); !found || err != nil || out.Validate() != nil {
		return DefaultPaceSettings()
	}
	return out
}

// Put is for the home daemon. It checks the revision, raises it, and saves the settings. Via stays in the body.
func (s *Store) Put(next PaceSettings, by string) (PaceSettings, error) {
	if err := next.Validate(); err != nil {
		return PaceSettings{}, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	s.mu.Lock()
	cur := s.current()
	if next.Revision != cur.Revision {
		s.mu.Unlock()
		return PaceSettings{}, &StaleError{Current: cur}
	}
	now := s.clock().UTC()
	next.Revision, next.UpdatedAt, next.UpdatedBy, next.Via = cur.Revision+1, &now, by, ""
	err := s.docs.Put(context.Background(), settingsID, next)
	s.mu.Unlock()
	if err != nil {
		return PaceSettings{}, err
	}
	if s.OnChange != nil {
		s.OnChange()
	}
	return next, nil
}
