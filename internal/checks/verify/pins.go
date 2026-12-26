package verify

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
)

const (
	miseSource  = "mise"
	xcodeSource = ".xcode-version"
)

var (
	miseFiles      = []string{"mise.toml", ".mise.toml", ".tool-versions"} //nolint:gochecknoglobals // a fixed table that no code changes
	goPinPattern   = regexp.MustCompile(`^go[0-9]\S*$`)
	goInstallable  = regexp.MustCompile(`^go1\.(\d+)`)
	minGoToolchain = 21 //nolint:gochecknoglobals // a fixed table that no code changes the first Go that downloads a toolchain
)

// misePins gives the tools that a mise config file inside the repo pins. A version that is not installed is a pin when the request is exact:
// the machine that runs the command installs it (see Install).
// It ignores the global config and the configs above the root. When mise cannot give the pins, the PATH probe works as before.
func (t *Toolchains) misePins(ctx context.Context, root, dir string) []checks.VerifyToolchain {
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
	pins := t.usablePins(root, tools)
	t.mu.Lock()
	t.pins[key] = cachedTools{at: t.now(), tools: pins}
	t.mu.Unlock()
	return pins
}

// usablePins gives the pins of the tools that a config file inside root asks for and that a run can have.
func (t *Toolchains) usablePins(root string, tools []MiseTool) []checks.VerifyToolchain {
	var pins []checks.VerifyToolchain
	for _, x := range tools {
		switch {
		case !inside(root, x.Source):
		case !x.Installed && checks.IsExactVersion(x.Requested):
			pins = append(pins, checks.VerifyToolchain{Name: x.Name, Version: x.Requested, Source: miseSource})
		case !x.Installed:
			t.warn(root+"\x00"+x.Name+"\x00"+x.Version, "not installed", "A pinned tool is not installed. Run `mise install` in the repo.",
				"root", root, "tool", x.Name, "version", x.Version)
		default:
			pins = append(pins, checks.VerifyToolchain{Name: x.Name, Version: x.Version, Source: miseSource})
		}
	}
	return pins
}

// withSettings adds the pins of the repo settings to the pins of the mise config. A mise pin of the same tool wins.
// It never calls mise.
func (t *Toolchains) withSettings(root string, mise, settings []checks.VerifyToolchain) []checks.VerifyToolchain {
	out := slices.Clone(mise)
	for _, s := range settings {
		if slices.ContainsFunc(mise, func(p checks.VerifyToolchain) bool { return p.Name == s.Name }) {
			t.warn(root+"\x00"+s.Name, "settings pin",
				"The mise config of the repo pins "+s.Name+". Verify ignores the pin of the repo settings.", "root", root, "tool", s.Name)
			continue
		}
		out = append(out, s)
	}
	return out
}

// isMisePin is true for a pin that mise installs: from the mise config of the repo, or from the repo settings.
func isMisePin(p checks.VerifyToolchain) bool {
	return p.Source == miseSource || p.Source == checks.PinSourceSettings
}

// miseInstalled lists each installed mise version. The answer stays for 30 s: a load call has a limit of 1 s.
func (t *Toolchains) miseInstalled(ctx context.Context) []checks.VerifyToolchain {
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
	var list []checks.VerifyToolchain
	for _, x := range tools {
		list = append(list, checks.VerifyToolchain{Name: x.Name, Version: x.Version, Source: miseSource})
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
func (t *Toolchains) goToolchain(ctx context.Context, root, dir string, env map[string]string) checks.VerifyToolchain {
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
			return checks.VerifyToolchain{Name: "go", Version: tc + " " + goEnv(env, "GOOS", runtime.GOOS) + " " + goEnv(env, "GOARCH", runtime.GOARCH), Source: filepath.Base(f)}
		}
	}
	var pairs []string
	if env != nil {
		pairs = envPairs(env)
	}
	return checks.VerifyToolchain{Name: "go", Version: t.probe(ctx, toolGo, dir, pairs, salt.String())}
}

// crossEnv are the env vars that pick the target of a Go build. A run on another machine gets them too.
var crossEnv = []string{"GOOS", "GOARCH"} //nolint:gochecknoglobals // a fixed table that no code changes

// goEnv gives name from the request env, else from the env of the daemon when the request has none, else def.
func goEnv(env map[string]string, name, def string) string {
	v := os.Getenv(name)
	if env != nil {
		v = env[name]
	}
	return cmp.Or(v, def)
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

// Env puts the pins of a key in env: the bin folders of the mise and settings pins come first in PATH, a Go pin sets GOTOOLCHAIN
// (an env that sets it to a value keeps that value), and an Xcode pin sets DEVELOPER_DIR.
// It fails when a pinned version is not installed.
func (t *Toolchains) Env(ctx context.Context, pins []checks.VerifyToolchain, env []string) ([]string, error) {
	out := slices.Clone(env)
	var bins []string
	for _, p := range pins {
		switch {
		case isMisePin(p):
			m, ok := t.mise()
			if !ok {
				return nil, fmt.Errorf("%s %s (%s) needs mise, which is not found.", p.Name, p.Version, p.Source) //nolint:staticcheck // a person reads the text
			}
			paths, err := m.BinPaths(ctx, p.Name, p.Version)
			if err != nil || len(paths) == 0 {
				return nil, fmt.Errorf("%s %s (%s) is not installed.", p.Name, p.Version, p.Source) //nolint:staticcheck // a person reads the text
			}
			bins = append(bins, paths...)
		case p.Name == "go" && (p.Source == "go.mod" || p.Source == "go.work"):
			v, _, _ := strings.Cut(p.Version, " ")
			switch i := slices.IndexFunc(out, func(e string) bool { return strings.HasPrefix(e, "GOTOOLCHAIN=") }); {
			case i < 0:
				out = append(out, "GOTOOLCHAIN="+v)
			case out[i] == "GOTOOLCHAIN=":
				out[i] = "GOTOOLCHAIN=" + v
			}
		case p.Name == "xcodebuild" && p.Source == xcodeSource:
			apps := t.apps()
			i := slices.IndexFunc(apps, func(a XcodeApp) bool { return a.Probe() == p.Version })
			if i < 0 {
				return nil, fmt.Errorf("%s (%s) is not installed.", p.Version, xcodeSource) //nolint:staticcheck // a person reads the text
			}
			out = append(out, "DEVELOPER_DIR="+apps[i].DeveloperDir())
		}
	}
	return prependPath(out, bins), nil
}

// prependPath puts bins first in the PATH of env. It changes env.
func prependPath(env, bins []string) []string {
	if len(bins) == 0 {
		return env
	}
	path := strings.Join(bins, string(os.PathListSeparator))
	last := -1 // the last PATH entry wins in exec
	for i, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			last = i
		}
	}
	switch {
	case last < 0:
		env = append(env, "PATH="+path)
	case env[last] == "PATH=":
		env[last] = "PATH=" + path
	default:
		env[last] = "PATH=" + path + string(os.PathListSeparator) + strings.TrimPrefix(env[last], "PATH=")
	}
	return env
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

// Installs gives the managers that can install a pinned toolchain here: "mise" when mise runs, "go" when the go command is 1.21 or later.
// The answer stays for 30 s.
func (t *Toolchains) Installs(ctx context.Context) []string {
	t.mu.Lock()
	c := t.mgrs
	t.mu.Unlock()
	if !c.at.IsZero() && t.now().Sub(c.at) < pinsTTL {
		return c.names
	}
	var names []string
	if m, ok := t.mise(); ok {
		if _, err := m.Version(ctx); err == nil {
			names = append(names, "mise")
		}
	}
	if g := goInstallable.FindStringSubmatch(t.version(ctx, toolGo)); g != nil {
		if n, _ := strconv.Atoi(g[1]); n >= minGoToolchain {
			names = append(names, "go")
		}
	}
	t.mu.Lock()
	t.mgrs = cachedNames{at: t.now(), names: names}
	t.mu.Unlock()
	return names
}

// Install makes one pinned toolchain available here. installed is false when it was there already.
// A mise pin or a settings pin runs `mise install`. A Go pin runs the go command with GOTOOLCHAIN=<pin>, which downloads the toolchain.
// The limit comes from ctx.
func (t *Toolchains) Install(ctx context.Context, pin checks.VerifyToolchain) (installed bool, err error) {
	switch {
	case isMisePin(pin):
		return t.miseInstall(ctx, pin)
	case pin.Name == "go" && (pin.Source == "go.mod" || pin.Source == "go.work"):
		v, _, _ := strings.Cut(pin.Version, " ")
		return t.goDownload(ctx, v)
	case pin.Source == xcodeSource:
		return false, errors.New("Verify does not install Xcode.") //nolint:staticcheck // a person reads the text
	}
	return false, nil
}

func (t *Toolchains) miseInstall(ctx context.Context, pin checks.VerifyToolchain) (bool, error) {
	fail := func(why string) (bool, error) {
		return false, fmt.Errorf("Cannot install %s %s with mise: %s", pin.Name, pin.Version, why) //nolint:staticcheck // a person reads the text
	}
	m, ok := t.mise()
	if !ok {
		return fail("mise is not found.")
	}
	if paths, err := m.BinPaths(ctx, pin.Name, pin.Version); err == nil && len(paths) > 0 {
		return false, nil
	}
	if _, err := m.Install(ctx, pin.Name, pin.Version); err != nil {
		return fail(lastLine(err.Error()))
	}
	if paths, err := m.BinPaths(ctx, pin.Name, pin.Version); err != nil || len(paths) == 0 {
		return fail("the version is not there after the install.")
	}
	t.mu.Lock()
	t.inst = cachedTools{}
	t.mu.Unlock()
	return true, nil
}

// goDownload makes the go command fetch the toolchain v. It does nothing when the go command runs v already or has v in its module cache.
func (t *Toolchains) goDownload(ctx context.Context, v string) (bool, error) {
	fail := func(why string) (bool, error) { return false, fmt.Errorf("Cannot download %s: %s", v, why) } //nolint:staticcheck // a person reads the text
	dir := os.TempDir()
	version := func(env string) (string, error) {
		return t.runIn(ctx, dir, append(os.Environ(), "GOTOOLCHAIN="+env), toolGo.exe, "version")
	}
	if out, err := version("local"); err == nil && strings.HasPrefix(out, "go version "+v+" ") {
		return false, nil
	}
	if mod, err := t.runIn(ctx, dir, append(os.Environ(), "GOTOOLCHAIN=local"), toolGo.exe, "env", "GOMODCACHE"); err == nil && mod != "" {
		cached := filepath.Join(mod, "golang.org", "toolchain@v0.0.1-"+v+"."+runtime.GOOS+"-"+runtime.GOARCH)
		if _, err := os.Stat(cached); err == nil {
			return false, nil
		}
	}
	out, err := t.long(ctx, dir, append(os.Environ(), "GOTOOLCHAIN="+v), toolGo.exe, "version")
	if err != nil {
		return fail(lastLine(err.Error()))
	}
	if !strings.HasPrefix(out, "go version "+v+" ") {
		return fail("go version gave " + lastLine(out))
	}
	return true, nil
}

// lastLine is the last non-empty line of s.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
