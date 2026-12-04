package verify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
)

const (
	miseSource  = "mise"
	xcodeSource = ".xcode-version"
)

var (
	miseFiles    = []string{"mise.toml", ".mise.toml", ".tool-versions"}
	goPinPattern = regexp.MustCompile(`^go[0-9]\S*$`)
)

// misePins gives the tools that a mise config file inside the repo pins to an installed version.
// It ignores the global config and the configs above the root. When mise cannot give the pins, the PATH probe works as before.
func (t *Toolchains) misePins(ctx context.Context, root, dir string) []wire.VerifyToolchain {
	var files []string
	for _, d := range uniq(dir, root) {
		for _, n := range miseFiles {
			if _, err := os.Stat(filepath.Join(d, n)); err == nil {
				files = append(files, filepath.Join(d, n))
			}
		}
	}
	if len(files) == 0 {
		return nil
	}
	m, ok := t.mise()
	if !ok {
		t.warn(root, "no mise", "Verify cannot read the mise pins: mise is not on the PATH or in a known folder.", "root", root)
		return nil
	}
	key := root + "\x00" + dir
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			key += "\x00" + f + "\x00" + st.ModTime().UTC().Format(time.RFC3339Nano)
		}
	}
	t.mu.Lock()
	c, hit := t.pins[key]
	t.mu.Unlock()
	if hit && t.now().Sub(c.at) < pinsTTL {
		return c.tools
	}
	tools, err := m.Current(ctx, root, dir)
	switch {
	case errors.Is(err, ErrMiseUntrusted):
		t.warn(root, "untrusted", "Run `mise trust` in "+root+", or add the folder to `trusted_config_paths`.", "root", root)
		return nil
	case err != nil:
		t.warn(root, "mise failed", "Cannot read the mise pins.", "root", root, "err", err)
		return nil
	}
	var pins []wire.VerifyToolchain
	for _, x := range tools {
		switch {
		case !inside(root, x.Source):
		case !x.Installed:
			t.warn(root+"\x00"+x.Name+"\x00"+x.Version, "not installed", "A pinned tool is not installed. Run `mise install` in the repo.",
				"root", root, "tool", x.Name, "version", x.Version)
		default:
			pins = append(pins, wire.VerifyToolchain{Name: x.Name, Version: x.Version, Source: miseSource})
		}
	}
	t.mu.Lock()
	t.pins[key] = cachedTools{at: t.now(), tools: pins}
	t.mu.Unlock()
	return pins
}

// miseInstalled lists each installed mise version. The answer stays for 30 s: a load call has a limit of 1 s.
func (t *Toolchains) miseInstalled(ctx context.Context) []wire.VerifyToolchain {
	t.mu.Lock()
	c := t.inst
	t.mu.Unlock()
	if !c.at.IsZero() && t.now().Sub(c.at) < pinsTTL {
		return c.tools
	}
	m, ok := t.mise()
	if !ok {
		return nil
	}
	tools, err := m.Installed(ctx)
	if err != nil {
		t.warn("", "installed", "Cannot list the installed mise versions.", "err", err)
		return nil
	}
	var list []wire.VerifyToolchain
	for _, x := range tools {
		list = append(list, wire.VerifyToolchain{Name: x.Name, Version: x.Version, Source: miseSource})
	}
	t.mu.Lock()
	t.inst = cachedTools{at: t.now(), tools: list}
	t.mu.Unlock()
	return list
}

// inside is true when the file path is in the folder root.
func inside(root, path string) bool {
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	if r, err := filepath.EvalSymlinks(path); err == nil {
		path = r
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// xcodePin gives the installed Xcode that .xcode-version in root names. nil is no pin, or no such app.
func (t *Toolchains) xcodePin(root string) *XcodeApp {
	b, err := os.ReadFile(filepath.Join(root, xcodeSource))
	if err != nil {
		return nil
	}
	want := strings.TrimSpace(string(b))
	for _, a := range t.apps() {
		if a.Version == want {
			return &a
		}
	}
	t.warn(root, "no xcode", "No installed Xcode has the version of .xcode-version.", "root", root, "version", want)
	return nil
}

// goToolchain gives the Go of a folder. The toolchain line of go.work or go.mod pins it, when the env does not ask for another Go.
// With no pin it asks the go command in dir: GOTOOLCHAIN=auto can select a newer Go than the one on the PATH.
func (t *Toolchains) goToolchain(ctx context.Context, root, dir string, env map[string]string) wire.VerifyToolchain {
	cur := os.Getenv("GOTOOLCHAIN")
	if env != nil {
		cur = env["GOTOOLCHAIN"]
	}
	files := goFiles(root, dir)
	var salt strings.Builder
	salt.WriteString("GOTOOLCHAIN=" + cur)
	for _, f := range files {
		goLine, tc := goDirectives(f)
		fmt.Fprintf(&salt, "\x00%s go=%s toolchain=%s", f, goLine, tc)
		if goPinPattern.MatchString(tc) && (cur == "" || cur == tc) {
			return wire.VerifyToolchain{Name: "go", Version: tc + " " + runtime.GOOS + " " + runtime.GOARCH, Source: filepath.Base(f)}
		}
	}
	var pairs []string
	if env != nil {
		pairs = envPairs(env)
	}
	return wire.VerifyToolchain{Name: "go", Version: t.probe(ctx, toolGo, dir, pairs, salt.String())}
}

// goFiles are the files that can pin Go, in order: go.work in root, go.mod in dir, go.mod in root.
func goFiles(root, dir string) []string {
	files := []string{filepath.Join(root, "go.work")}
	for _, d := range uniq(dir, root) {
		files = append(files, filepath.Join(d, "go.mod"))
	}
	return slices.DeleteFunc(files, func(f string) bool { _, err := os.Stat(f); return err != nil })
}

// goDirectives reads the go and toolchain lines of a go.mod or go.work file.
func goDirectives(path string) (goLine, toolchain string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "go":
			goLine = f[1]
		case "toolchain":
			toolchain = f[1]
		}
	}
	return goLine, toolchain
}

func envPairs(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

// Env puts the pins of a key in env: the bin folders of the mise pins come first in PATH, a Go pin sets GOTOOLCHAIN
// (an env that sets it keeps its value), and an Xcode pin sets DEVELOPER_DIR.
// It fails when a pinned version is not installed.
func (t *Toolchains) Env(ctx context.Context, pins []wire.VerifyToolchain, env []string) ([]string, error) {
	out := slices.Clone(env)
	var bins []string
	for _, p := range pins {
		switch {
		case p.Source == miseSource:
			m, ok := t.mise()
			if !ok {
				return nil, fmt.Errorf("%s %s (mise) needs mise, which is not found.", p.Name, p.Version)
			}
			paths, err := m.BinPaths(ctx, p.Name, p.Version)
			if err != nil || len(paths) == 0 {
				return nil, fmt.Errorf("%s %s (mise) is not installed.", p.Name, p.Version)
			}
			bins = append(bins, paths...)
		case p.Name == "go" && (p.Source == "go.mod" || p.Source == "go.work"):
			if !slices.ContainsFunc(out, func(e string) bool { return strings.HasPrefix(e, "GOTOOLCHAIN=") }) {
				v, _, _ := strings.Cut(p.Version, " ")
				out = append(out, "GOTOOLCHAIN="+v)
			}
		case p.Name == "xcodebuild" && p.Source == xcodeSource:
			apps := t.apps()
			i := slices.IndexFunc(apps, func(a XcodeApp) bool { return a.Probe() == p.Version })
			if i < 0 {
				return nil, fmt.Errorf("%s (%s) is not installed.", p.Version, xcodeSource)
			}
			out = append(out, "DEVELOPER_DIR="+apps[i].DeveloperDir())
		}
	}
	if len(bins) == 0 {
		return out, nil
	}
	path := strings.Join(bins, string(os.PathListSeparator))
	last := -1 // the last PATH entry wins in exec
	for i, e := range out {
		if strings.HasPrefix(e, "PATH=") {
			last = i
		}
	}
	switch {
	case last < 0:
		out = append(out, "PATH="+path)
	case out[last] == "PATH=":
		out[last] = "PATH=" + path
	default:
		out[last] = "PATH=" + path + string(os.PathListSeparator) + strings.TrimPrefix(out[last], "PATH=")
	}
	return out, nil
}

// warn writes a warning one time for each key and cause.
func (t *Toolchains) warn(key, cause, msg string, args ...any) {
	k := key + "\x00" + cause
	t.mu.Lock()
	seen := t.warned[k]
	t.warned[k] = true
	t.mu.Unlock()
	if seen {
		return
	}
	log := t.Log
	if log == nil {
		log = slog.Default()
	}
	log.Warn("verify: "+msg, args...)
}
