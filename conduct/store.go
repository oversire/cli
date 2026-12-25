package conduct

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

// Store keeps one JSON file for each run in its folder: <dir>/<run>.json.
type Store struct{ dir string }

func NewStore(dir string) *Store { return &Store{dir: dir} }

// Save writes the run.
func (s *Store) Save(r wire.ConductRun) error {
	return config.WriteJSON(filepath.Join(s.dir, r.ID+".json"), r)
}

// Load reads each run file. A bad file is in the error, and the other runs load.
func (s *Store) Load() ([]wire.ConductRun, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []wire.ConductRun
	var errs []error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		var r wire.ConductRun
		if err == nil {
			err = json.Unmarshal(data, &r)
		}
		if err == nil && r.ID == "" {
			err = errors.New("no run id")
		}
		if err != nil {
			errs = append(errs, errors.New(e.Name()+": "+err.Error()))
			continue
		}
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}
