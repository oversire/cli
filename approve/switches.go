package approve

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync"

	"github.com/oversire/cli/internal/core/config"
)

type switchFile struct {
	Off []string `json:"off"`
}

// LoadSwitches gives the session ids with Keep going off. A missing file gives an empty set.
func LoadSwitches(path string) (off map[string]bool, err error) {
	off = map[string]bool{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return off, nil
	}
	if err != nil {
		return off, err
	}
	var f switchFile
	if err := json.Unmarshal(b, &f); err != nil {
		return off, err
	}
	for _, id := range f.Off {
		off[id] = true
	}
	return off, nil
}

// Switches keeps the session switches in a file. The hook reads the file with LoadSwitches.
type Switches struct {
	path string
	mu   sync.Mutex
}

func NewSwitches(path string) *Switches { return &Switches{path: path} }

// Set turns the switch of a session on (removes the id) or off (adds it).
func (s *Switches) Set(session string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	off, err := LoadSwitches(s.path)
	if err != nil {
		off = map[string]bool{}
	}
	if off[session] == !on {
		return nil
	}
	if on {
		delete(off, session)
	} else {
		off[session] = true
	}
	return s.write(off)
}

// Off tells if the switch of the session is off.
func (s *Switches) Off(session string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	off, _ := LoadSwitches(s.path)
	return off[session]
}

// Forget removes the session at its end.
func (s *Switches) Forget(session string) error { return s.Set(session, true) }

func (s *Switches) write(off map[string]bool) error {
	ids := make([]string, 0, len(off))
	for id := range off {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return config.WriteJSON(s.path, switchFile{Off: ids})
}
