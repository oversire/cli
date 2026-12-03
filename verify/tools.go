package verify

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/wire"
)

// Toolchains reads the tool versions that a folder needs. It keeps each answer by the binary path and its mtime.
type Toolchains struct {
	run  func(ctx context.Context, exe string, args ...string) (string, error)
	stat func(exe string) (path string, mtime time.Time, ok bool)

	mu    sync.Mutex
	cache map[string]string
}

// NewToolchains makes a reader. run starts a tool and gives its stdout.
func NewToolchains(run func(ctx context.Context, exe string, args ...string) (string, error)) *Toolchains {
	return &Toolchains{run: run, stat: statExe, cache: map[string]string{}}
}

// ExecRun is the run function for NewToolchains. A tool gets 10 s.
func ExecRun(ctx context.Context, exe string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, args...).Output()
	return strings.TrimSpace(string(out)), err
}

func statExe(exe string) (string, time.Time, bool) {
	p, err := exec.LookPath(exe)
	if err != nil {
		return "", time.Time{}, false
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", time.Time{}, false
	}
	return p, st.ModTime(), true
}

// tool is one version question: the name of the toolchain, the program and its arguments.
type tool struct {
	name, exe string
	args      []string
}

var (
	toolSwift      = tool{"swift", "swift", []string{"--version"}}
	toolXcodebuild = tool{"xcodebuild", "xcodebuild", []string{"-version"}}
	toolGo         = tool{"go", "go", []string{"env", "GOVERSION", "GOOS", "GOARCH"}}
	toolNode       = tool{"node", "node", []string{"--version"}}
	toolRust       = tool{"rust", "rustc", []string{"-vV"}}
)

// All gives the versions of each tool that a key can cover, on this machine, sorted. A machine with no marker folder gives the same list as For,
// so a peer can tell if it has the toolchains of a key.
func (t *Toolchains) All(ctx context.Context) []wire.VerifyToolchain {
	out := []wire.VerifyToolchain{{Name: "daemon", Version: runtime.GOOS + "/" + runtime.GOARCH}}
	for _, a := range []tool{toolSwift, toolXcodebuild, toolGo, toolNode, toolRust} {
		out = append(out, wire.VerifyToolchain{Name: a.name, Version: t.version(ctx, a)})
	}
	slices.SortFunc(out, func(a, b wire.VerifyToolchain) int {
		return strings.Compare(a.Name+"\x00"+a.Version, b.Name+"\x00"+b.Version)
	})
	return out
}

// For gives the toolchains of the markers in dir and root, sorted by name.
// The daemon GOOS and GOARCH are always in the list.
func (t *Toolchains) For(ctx context.Context, root, dir string) []wire.VerifyToolchain {
	var asks []tool
	have := map[string]bool{}
	want := func(x tool) {
		if !have[x.name] {
			have[x.name] = true
			asks = append(asks, x)
		}
	}
	var extra []wire.VerifyToolchain
	for _, d := range uniq(dir, root) {
		exists := func(names ...string) bool {
			return slices.ContainsFunc(names, func(n string) bool { _, err := os.Stat(filepath.Join(d, n)); return err == nil })
		}
		if exists("Package.swift") || globAny(d, "*.xcodeproj", "*.xcworkspace") {
			want(toolSwift)
			want(toolXcodebuild)
		}
		if exists("go.mod", "go.work") {
			want(toolGo)
		}
		if exists("package.json") {
			want(toolNode)
			if pm := packageManager(filepath.Join(d, "package.json")); pm != "" {
				extra = append(extra, wire.VerifyToolchain{Name: "packageManager", Version: pm})
			}
		}
		if exists("Cargo.toml") {
			want(toolRust)
		}
	}
	out := append([]wire.VerifyToolchain{{Name: "daemon", Version: runtime.GOOS + "/" + runtime.GOARCH}}, extra...)
	for _, a := range asks {
		out = append(out, wire.VerifyToolchain{Name: a.name, Version: t.version(ctx, a)})
	}
	slices.SortFunc(out, func(a, b wire.VerifyToolchain) int {
		return strings.Compare(a.Name+"\x00"+a.Version, b.Name+"\x00"+b.Version)
	})
	return slices.Compact(out)
}

func uniq(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

func globAny(dir string, patterns ...string) bool {
	for _, p := range patterns {
		if m, _ := filepath.Glob(filepath.Join(dir, p)); len(m) > 0 {
			return true
		}
	}
	return false
}

func packageManager(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var p struct {
		PackageManager string `json:"packageManager"`
	}
	_ = json.Unmarshal(b, &p)
	return p.PackageManager
}

// version asks the tool, or reads the answer that it kept for this binary and mtime.
// A tool that is not on the PATH gives "missing", so that a new install changes the key.
func (t *Toolchains) version(ctx context.Context, a tool) string {
	path, mtime, ok := t.stat(a.exe)
	if !ok {
		return "missing"
	}
	k := path + "\x00" + mtime.UTC().Format(time.RFC3339Nano) + "\x00" + strings.Join(a.args, " ")
	t.mu.Lock()
	v, hit := t.cache[k]
	t.mu.Unlock()
	if hit {
		return v
	}
	out, err := t.run(ctx, a.exe, a.args...)
	if err != nil {
		return "unknown" // not kept: ask again next time
	}
	v = strings.Join(strings.Fields(out), " ")
	t.mu.Lock()
	t.cache[k] = v
	t.mu.Unlock()
	return v
}
