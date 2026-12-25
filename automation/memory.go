package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
)

// Memory keeps what each job did, one file for each job.
type Memory struct {
	mu  sync.Mutex // for a file of two jobs
	dir string
	old *store.Adopter // the files of the app
}

// NewMemory keeps the files in dir, <data>/automation.
func NewMemory(dir string, old *store.Adopter) *Memory { return &Memory{dir: dir, old: old} }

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
		return fmt.Errorf("The memory file %s is not valid: %w", m.path(name), err)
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

// adopt calls add when the app changed its file, and then saves v. add joins the old marks to v.
func (m *Memory) adopt(name, file string, v any, add func(data []byte) error) error {
	return m.old.Take(file, func(data []byte) error {
		if err := add(data); err != nil {
			return fmt.Errorf("The memory file %s of the app is not valid: %w", file, err)
		}
		return m.Save(name, v)
	})
}

// Routes gives the memory to the daemon of a new home.
func (m *Memory) Routes() []server.Route {
	return []server.Route{{Pattern: "GET /v1/automations/memory", Access: server.Member, Handle: func(w http.ResponseWriter, req *http.Request) {
		if c, ok := server.CallerFrom(req.Context()); !ok || !c.IsDaemon() {
			server.WriteError(w, http.StatusForbidden, "Only a daemon of the group reads the memory of the automations.")
			return
		}
		files, err := m.files()
		if err != nil {
			server.Fail(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, files)
	}}}
}

func (m *Memory) files() (map[string]json.RawMessage, error) {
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
			return nil, fmt.Errorf("The memory file %s is not valid.", p)
		}
		out[strings.TrimSuffix(filepath.Base(p), ".json")] = data
	}
	return out, nil
}

// TakeHome copies the memory of the old home (group.HomeTaker). An old daemon has no route.
func (m *Memory) TakeHome(ctx context.Context, base, token string) (int, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/automations/memory", nil)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, true, nil
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return 0, false, nil
	default:
		return 0, false, fmt.Errorf("automations: the old home answered %s", resp.Status)
	}
	var files map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<24)).Decode(&files); err != nil {
		return 0, false, fmt.Errorf("automations: the answer of the old home: %w", err)
	}
	for name, data := range files {
		if name != filepath.Base(name) {
			return 0, false, fmt.Errorf("automations: the old home sent the bad name %q", name)
		}
		if err := config.WriteFile(m.path(name), data, 0o600); err != nil {
			return 0, false, err
		}
	}
	return len(files), false, nil
}

// appleTime is a date of the JSON files of the app: the seconds since 2001.
type appleTime float64

func (t appleTime) Time() time.Time {
	return time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(float64(t) * float64(time.Second)))
}
