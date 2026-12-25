package pace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

var (
	// ErrStale: the revision of a Put is not the current revision.
	ErrStale = errors.New("the settings changed since you read them")
	// ErrInvalid: a value is not allowed.
	ErrInvalid = errors.New("the settings are not valid")
)

// StaleError is ErrStale with the current settings.
type StaleError struct{ Current wire.PaceSettings }

func (e *StaleError) Error() string { return ErrStale.Error() }
func (e *StaleError) Unwrap() error { return ErrStale }

// Load reads the settings file. A missing file gives the defaults and no error.
// A bad file gives the defaults and the error. It takes no lock and uses no network, so the hook can call it.
func Load(path string) (wire.PaceSettings, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return wire.DefaultPaceSettings(), nil
	}
	if err != nil {
		return wire.DefaultPaceSettings(), err
	}
	var s wire.PaceSettings
	if err := json.Unmarshal(b, &s); err != nil {
		return wire.DefaultPaceSettings(), fmt.Errorf("%s: %w", path, err)
	}
	if err := s.Validate(); err != nil {
		return wire.DefaultPaceSettings(), fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// Store keeps the settings file of this daemon.
type Store struct {
	path  string
	clock func() time.Time
	// OnChange runs after a Put wrote the file.
	OnChange func()
	mu       sync.Mutex
}

func NewStore(path string, clock func() time.Time) *Store {
	if clock == nil {
		clock = time.Now
	}
	return &Store{path: path, clock: clock}
}

// Get gives the settings. A missing or bad file gives the defaults.
func (s *Store) Get() wire.PaceSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, _ := Load(s.path)
	return cur
}

// Put is for the home daemon. It checks the revision, raises it, and writes the file. Via stays in the body.
func (s *Store) Put(next wire.PaceSettings, by string) (wire.PaceSettings, error) {
	if err := next.Validate(); err != nil {
		return wire.PaceSettings{}, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	s.mu.Lock()
	cur, _ := Load(s.path)
	if next.Revision != cur.Revision {
		s.mu.Unlock()
		return wire.PaceSettings{}, &StaleError{Current: cur}
	}
	now := s.clock().UTC()
	next.Revision, next.UpdatedAt, next.UpdatedBy, next.Via = cur.Revision+1, &now, by, ""
	err := config.WriteJSON(s.path, next)
	s.mu.Unlock()
	if err != nil {
		return wire.PaceSettings{}, err
	}
	if s.OnChange != nil {
		s.OnChange()
	}
	return next, nil
}
