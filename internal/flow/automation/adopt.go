package automation

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
)

// Adopter gives the memory files of the app to the jobs of the daemon (OVERSIRE-1256).
type Adopter struct {
	dir  string // the config folder of the app; empty: Take does nothing
	path string // the change time of each file at its last take
	mu   sync.Mutex
}

// NewAdopter makes an Adopter. path is the file <data>/adopted.json.
func NewAdopter(configDir, path string) *Adopter { return &Adopter{dir: configDir, path: path} }

// Take calls take with the file of the app when it changed after the last take. The time counts, not "one time":
// after a roll back the old app writes the file again. An error of take saves nothing. Take never writes the file.
// The taker must join the entries to its memory and never replace it: a newer file can hold less.
func (a *Adopter) Take(file string, take func(data []byte) error) error {
	if a.dir == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := filepath.Join(a.dir, file)
	st, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	times := map[string]time.Time{}
	saved, err := os.ReadFile(a.path)
	if err == nil {
		err = json.Unmarshal(saved, &times)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !st.ModTime().After(times[file]) {
		return nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if err := take(data); err != nil {
		return err
	}
	times[file] = st.ModTime()
	return config.WriteJSON(a.path, times)
}
