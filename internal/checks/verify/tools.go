package verify

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

// RunIn starts a tool in a folder with an env and gives its stdout. A nil env is the env of the daemon.
type RunIn func(ctx context.Context, dir string, env []string, exe string, args ...string) (string, error)

// pinsTTL is how long the daemon keeps the answer of mise.
const pinsTTL = 30 * time.Second

// Toolchains reads the tool versions that a folder needs. It keeps each answer by the binary path and its mtime.
// A file of the repo can pin a version: mise.toml or .tool-versions (mise), go.mod or go.work (the toolchain line) and .xcode-version.
type Toolchains struct {
	// Log gets one warning for each repo and cause of a pin that the daemon cannot use. nil is slog.Default.
	Log *slog.Logger

	run   func(ctx context.Context, exe string, args ...string) (string, error)
	runIn RunIn
	long  RunIn // for an install: the limit comes from ctx
	stat  func(exe string) (path string, mtime time.Time, ok bool)
	mise  func() (Mise, bool)
	apps  func() []XcodeApp
	now   func() time.Time

	mu     sync.Mutex
	cache  map[string]string
	pins   map[string]cachedTools
	inst   cachedTools
	mgrs   cachedNames
	warned map[string]bool
}

// cachedTools is the answer of mise, with the time that the daemon got it.
type cachedTools struct {
	at    time.Time
	tools []checks.VerifyToolchain
}

// cachedNames is the list of installer names, with the time that the daemon got it.
type cachedNames struct {
	at    time.Time
	names []string
}

// NewToolchains makes a reader. run starts a tool and gives its stdout.
func NewToolchains(run func(ctx context.Context, exe string, args ...string) (string, error)) *Toolchains {
	return &Toolchains{run: run, runIn: ExecRunIn, long: proc.Output, stat: statExe, mise: FindMise, apps: FindXcodeApps, now: time.Now,
		cache: map[string]string{}, pins: map[string]cachedTools{}, warned: map[string]bool{}}
}

// ExecRun is the run function for NewToolchains. A tool gets 10 s.
func ExecRun(ctx context.Context, exe string, args ...string) (string, error) {
	return ExecRunIn(ctx, "", nil, exe, args...)
}

// ExecRunIn is ExecRun with a folder and an env. A failed tool gives its stderr in the error.
func ExecRunIn(ctx context.Context, dir string, env []string, exe string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return proc.Output(ctx, dir, env, exe, args...)
}

func statExe(exe string) (string, time.Time, bool) {
	p, err := proc.LookPath(exe)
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
	toolSwift      = tool{"swift", "swift", []string{"--version"}}                    //nolint:gochecknoglobals // a fixed table that no code changes
	toolXcodebuild = tool{"xcodebuild", "xcodebuild", []string{"-version"}}           //nolint:gochecknoglobals // a fixed table that no code changes
	toolGo         = tool{"go", "go", []string{"env", "GOVERSION", "GOOS", "GOARCH"}} //nolint:gochecknoglobals // a fixed table that no code changes
	toolNode       = tool{"node", "node", []string{"--version"}}                      //nolint:gochecknoglobals // a fixed table that no code changes
	toolRust       = tool{"rust", "rustc", []string{"-vV"}}                           //nolint:gochecknoglobals // a fixed table that no code changes
)

// All gives the versions of each tool that a key can cover, on this machine, sorted. A machine with no marker folder gives the same list as For,
// so a peer can tell if it has the toolchains of a key. It also lists each installed mise version, with the source "mise".
func (t *Toolchains) All(ctx context.Context) []checks.VerifyToolchain {
	out := []checks.VerifyToolchain{{Name: "daemon", Version: runtime.GOOS + "/" + runtime.GOARCH}}
	for _, a := range []tool{toolSwift, toolXcodebuild, toolGo, toolNode, toolRust} {
		out = append(out, checks.VerifyToolchain{Name: a.name, Version: t.version(ctx, a)})
	}
	return sorted(append(out, t.miseInstalled(ctx)...))
}

func sorted(ts []checks.VerifyToolchain) []checks.VerifyToolchain {
	slices.SortFunc(ts, func(a, b checks.VerifyToolchain) int {
		return strings.Compare(a.Name+"\x00"+a.Version, b.Name+"\x00"+b.Version)
	})
	return slices.Compact(ts)
}

// markers gives the tools that the files in dir and root ask for, each one time, and the pins of package.json.
func markers(root, dir string) (asks []tool, extra []checks.VerifyToolchain) {
	want := func(x tool) {
		if !slices.ContainsFunc(asks, func(a tool) bool { return a.name == x.name }) {
			asks = append(asks, x)
		}
	}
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
				extra = append(extra, checks.VerifyToolchain{Name: "packageManager", Version: pm})
			}
		}
		if exists("Cargo.toml") {
			want(toolRust)
		}
	}
	return asks, extra
}

// For gives the toolchains of the markers in dir and root, sorted by name.
// The daemon GOOS and GOARCH are always in the list. env is the env of the request; nil is the env of the daemon.
// A pinned version (see Toolchains) takes the place of the version that the PATH gives. settings are the pins of the repo settings.
// A mise pin of the same tool wins over a settings pin.
func (t *Toolchains) For(ctx context.Context, root, dir string, env map[string]string, settings ...checks.VerifyToolchain) []checks.VerifyToolchain {
	asks, extra := markers(root, dir)
	asked := func(name string) bool { return slices.ContainsFunc(asks, func(a tool) bool { return a.name == name }) }
	out := append([]checks.VerifyToolchain{{Name: "daemon", Version: runtime.GOOS + "/" + runtime.GOARCH}}, extra...)
	pinned := t.withSettings(root, t.misePins(ctx, root, dir), settings)
	out = append(out, pinned...)
	var xcode *XcodeApp
	if asked("swift") || asked("xcodebuild") {
		xcode = t.xcodePin(root)
	}
	for _, a := range asks {
		switch {
		case slices.ContainsFunc(pinned, func(p checks.VerifyToolchain) bool { return p.Name == a.name }):
		case a.name == "go":
			out = append(out, t.goToolchain(ctx, root, dir, env))
		case a.name == "xcodebuild" && xcode != nil:
			out = append(out, checks.VerifyToolchain{Name: a.name, Version: xcode.Probe(), Source: xcodeSource})
		case a.name == "swift" && xcode != nil:
			dev := "DEVELOPER_DIR=" + xcode.DeveloperDir()
			out = append(out, checks.VerifyToolchain{Name: a.name, Version: t.probe(ctx, a, "", append(os.Environ(), dev), dev)})
		default:
			out = append(out, checks.VerifyToolchain{Name: a.name, Version: t.version(ctx, a)})
		}
	}
	return sorted(out)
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
func (t *Toolchains) version(ctx context.Context, a tool) string { return t.probe(ctx, a, "", nil, "") }

// probe is version in a folder, with an env. salt holds what else changes the answer, for the cache key.
func (t *Toolchains) probe(ctx context.Context, a tool, dir string, env []string, salt string) string {
	path, mtime, ok := t.stat(a.exe)
	if !ok {
		return "missing"
	}
	k := path + "\x00" + mtime.UTC().Format(time.RFC3339Nano) + "\x00" + strings.Join(a.args, " ") + "\x00" + salt
	t.mu.Lock()
	v, hit := t.cache[k]
	t.mu.Unlock()
	if hit {
		return v
	}
	var out string
	var err error
	if dir == "" && env == nil {
		out, err = t.run(ctx, a.exe, a.args...)
	} else {
		out, err = t.runIn(ctx, dir, env, a.exe, a.args...)
	}
	if err != nil {
		return "unknown" // not kept: ask again next time
	}
	v = strings.Join(strings.Fields(out), " ")
	t.mu.Lock()
	t.cache[k] = v
	t.mu.Unlock()
	return v
}
