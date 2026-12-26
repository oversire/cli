package testmap

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/oversire/cli/internal/checks"
)

// GraphCache keeps the built graphs of this machine, newest first, in one JSON file for each suite.
type GraphCache struct {
	dir  string
	keep int
	mu   sync.Mutex
}

// NewGraphCache makes the cache in dir (<data>/testmaps/graphs). keep is the number of graphs for each suite; 0 is 10.
func NewGraphCache(dir string, keep int) *GraphCache {
	if keep <= 0 {
		keep = 10
	}
	return &GraphCache{dir: dir, keep: keep}
}

func (c *GraphCache) file(repo, suite string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + suite))
	return filepath.Join(c.dir, hex.EncodeToString(sum[:8])+".json")
}

func (c *GraphCache) read(repo, suite string) []checks.TestGraph {
	var gs []checks.TestGraph
	if data, err := os.ReadFile(c.file(repo, suite)); err == nil {
		_ = json.Unmarshal(data, &gs)
	}
	return gs
}

// Get gives the newest graph of the suite that was built from the same manifest hash.
func (c *GraphCache) Get(repo, suite, manifest string) (checks.TestGraph, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range c.read(repo, suite) {
		if g.Repo == repo && g.Suite == suite && g.Manifest == manifest {
			return g, true
		}
	}
	return checks.TestGraph{}, false
}

// Newest gives the newest graph of the suite.
func (c *GraphCache) Newest(repo, suite string) (checks.TestGraph, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range c.read(repo, suite) {
		if g.Repo == repo && g.Suite == suite {
			return g, true
		}
	}
	return checks.TestGraph{}, false
}

// Put adds g as the newest graph of its suite. A graph with the same manifest goes away.
func (c *GraphCache) Put(g checks.TestGraph) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	gs := slices.DeleteFunc(c.read(g.Repo, g.Suite), func(o checks.TestGraph) bool { return o.Manifest == g.Manifest })
	gs = append([]checks.TestGraph{g}, gs...)
	if len(gs) > c.keep {
		gs = gs[:c.keep]
	}
	data, err := json.Marshal(gs)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	tmp := c.file(g.Repo, g.Suite) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.file(g.Repo, g.Suite))
}
