package vendors

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"sync"

	"github.com/oversire/cli/internal/core/config"
)

// Cursors keeps the cursor of each feed. The key is <provider>/<repo>, or <provider>/<account> for a tracker.
type Cursors struct {
	path string
	mu   sync.Mutex
	m    map[string]Cursor
}

// OpenCursors reads the book at path. A missing or bad file gives an empty book.
func OpenCursors(path string) *Cursors {
	c := &Cursors{path: path}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &c.m) != nil || c.m == nil {
		c.m = map[string]Cursor{}
	}
	return c
}

func (c *Cursors) Get(key string) Cursor {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[key]
}

func (c *Cursors) Set(key string, cur Cursor) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.m[key]; ok && old == cur {
		return nil
	}
	next := maps.Clone(c.m)
	next[key] = cur
	return c.save(next)
}

// Keep drops the cursors of the feeds that are not in keys.
func (c *Cursors) Keep(keys []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := maps.Clone(c.m)
	maps.DeleteFunc(next, func(k string, _ Cursor) bool { return !slices.Contains(keys, k) })
	if len(next) == len(c.m) {
		return nil
	}
	return c.save(next)
}

func (c *Cursors) save(next map[string]Cursor) error {
	if err := config.WriteJSON(c.path, next); err != nil {
		return err
	}
	c.m = next
	return nil
}
