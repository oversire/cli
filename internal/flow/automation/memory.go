package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/core/config"
)

// Memory keeps what each job did, one file for each job.
type Memory struct {
	mu  sync.Mutex // for a file of two jobs
	dir string
}

// NewMemory keeps the files in dir, <data>/automation.
func NewMemory(dir string) *Memory { return &Memory{dir: dir} }

func (m *Memory) path(name string) string { return filepath.Join(m.dir, name+".json") }

// Load reads the memory of a job into v. With no file, v stays. A file that does not decode is an error: the job must
// not start with an empty memory.
func (m *Memory) Load(name string, v any) error {
	data, err := os.ReadFile(m.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = json.Unmarshal(data, v)
	}
	if err != nil {
		return fmt.Errorf("The memory file %s is not valid: %w", m.path(name), err) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// Save writes the memory of a job. A memory with no change makes no write.
func (m *Memory) Save(name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if old, err := os.ReadFile(m.path(name)); err == nil && bytes.Equal(old, data) {
		return nil
	}
	return config.WriteFile(m.path(name), data, 0o600)
}

// Files gives the memory of each job, by job name, for the daemon of a new home.
func (m *Memory) Files() (map[string]json.RawMessage, error) {
	paths, err := filepath.Glob(m.path("*"))
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		if !json.Valid(data) {
			return nil, fmt.Errorf("The memory file %s is not valid.", p) //nolint:staticcheck // a person reads the text
		}
		out[strings.TrimSuffix(filepath.Base(p), ".json")] = data
	}
	return out, nil
}

// Put writes the memory of a job as the old home sent it. A name with a path is refused.
func (m *Memory) Put(name string, data []byte) error {
	if name != filepath.Base(name) {
		return fmt.Errorf("automations: the old home sent the bad name %q", name)
	}
	return config.WriteFile(m.path(name), data, 0o600)
}
