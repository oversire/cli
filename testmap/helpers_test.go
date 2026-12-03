package testmap

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/wire"
)

// execGit runs the real git.
type execGit struct{}

func (execGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return "", &gitErr{strings.TrimSpace(string(ee.Stderr))}
		}
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

type gitErr struct{ text string }

func (e *gitErr) Error() string { return e.text }

// repo makes a git repo with the files committed. It gives the folder.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	writeFiles(t, dir, files)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "one"}} {
		if _, err := (execGit{}).Run(context.Background(), dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	return dir
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, s := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// fakeMaps is the map store of the selector tests.
type fakeMaps struct {
	mu       sync.Mutex
	m        *wire.TestMap
	creates  int
	graphs   []wire.TestGraph
	suspects []wire.TestSuspect
	unmapped *wire.TestUnmapped
}

func (f *fakeMaps) Map(context.Context, string) (wire.TestMap, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		return wire.TestMap{}, false, nil
	}
	return *f.m, true, nil
}

func (f *fakeMaps) Create(_ context.Context, m wire.TestMap) (wire.TestMap, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	m.Revision = 1
	f.m = &m
	return m, nil
}

func (f *fakeMaps) PutGraph(_ context.Context, g wire.TestGraph) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.graphs = append(f.graphs, g)
	return nil
}

func (f *fakeMaps) AddSuspect(_ context.Context, _ string, s wire.TestSuspect) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.suspects = append(f.suspects, s)
	return nil
}

func (f *fakeMaps) PutUnmapped(_ context.Context, _ string, u wire.TestUnmapped) error {
	f.unmapped = &u
	return nil
}

// fakeLedger keeps unit passes in memory.
type fakeLedger struct {
	mu     sync.Mutex
	passes map[string]wire.UnitPass
}

func (f *fakeLedger) UnitPasses(_ context.Context, keys []string) (map[string]wire.UnitPass, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]wire.UnitPass{}
	for _, k := range keys {
		if p, ok := f.passes[k]; ok {
			out[k] = p
		}
	}
	return out, nil
}

func (f *fakeLedger) AddUnitPasses(_ context.Context, ps []wire.UnitPass) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.passes == nil {
		f.passes = map[string]wire.UnitPass{}
	}
	for _, p := range ps {
		f.passes[p.Key] = p
	}
	return nil
}

// fakeGo is the Go adapter with a fixed graph. It counts the builds.
type fakeGo struct {
	goList
	graph  wire.TestGraph
	builds *int
}

func (f fakeGo) Build(context.Context, string) (wire.TestGraph, error) {
	*f.builds++
	return f.graph, nil
}

func (fakeGo) Stale(context.Context, string, wire.TestGraph, []string) (bool, error) {
	return false, nil
}
