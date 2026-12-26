package verify

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

// fakeMise gives the answers of mise from memory. It runs no process.
type fakeMise struct {
	mu         sync.Mutex
	current    []MiseTool
	currentErr error
	installed  []MiseTool
	bins       map[string][]string // "node@22.19.0" -> bin folders; an install adds an entry
	calls      []string
	installErr error
	installing chan struct{} // gets one value at the start of each install
	gate       chan struct{} // an install waits for it to close
	waitCtx    bool          // an install waits for the end of ctx
	inFlight   int
	maxFlight  int
}

func (m *fakeMise) log(c string) { m.mu.Lock(); m.calls = append(m.calls, c); m.mu.Unlock() }

func (m *fakeMise) Current(_ context.Context, root, dir string) ([]MiseTool, error) {
	m.log("current " + root + " " + dir)
	return m.current, m.currentErr
}

func (m *fakeMise) Installed(context.Context) ([]MiseTool, error) {
	m.log("installed")
	return m.installed, nil
}

func (m *fakeMise) BinPaths(_ context.Context, tool, version string) ([]string, error) {
	m.log("bin-paths " + tool + "@" + version)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bins[tool+"@"+version], nil
}

func (m *fakeMise) Version(context.Context) (string, error) { return "2026.1.0", nil }

func (m *fakeMise) Install(ctx context.Context, tool, version string) (string, error) {
	m.log("install " + tool + "@" + version)
	m.mu.Lock()
	m.inFlight++
	m.maxFlight = max(m.maxFlight, m.inFlight)
	installing, gate, wait, err := m.installing, m.gate, m.waitCtx, m.installErr
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.inFlight--; m.mu.Unlock() }()
	if installing != nil {
		installing <- struct{}{}
	}
	if wait {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	if m.bins == nil {
		m.bins = map[string][]string{}
	}
	m.bins[tool+"@"+version] = []string{"/mise/" + tool + "/" + version + "/bin"}
	m.mu.Unlock()
	return "installed", nil
}

func (m *fakeMise) count(call string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Count("\n"+strings.Join(m.calls, "\n")+"\n", "\n"+call+"\n")
}

type runInCall struct {
	dir  string
	env  []string
	exe  string
	args []string
}

// fakeTools makes a Toolchains that starts no process: not a tool, not mise and not an Xcode lookup.
// A nil mise is a machine with no mise.
type fakeTools struct {
	calls []string // the tools that the fake started, by name
	in    []runInCall
	mtime time.Time
	mise  *fakeMise
	apps  []XcodeApp
	logs  bytes.Buffer
}

func (f *fakeTools) toolchains() *Toolchains {
	t := NewToolchains(func(_ context.Context, exe string, args ...string) (string, error) {
		f.calls = append(f.calls, exe)
		return exe + " 1.0\nline2", nil
	})
	t.runIn = func(_ context.Context, dir string, env []string, exe string, args ...string) (string, error) {
		f.calls = append(f.calls, exe)
		f.in = append(f.in, runInCall{dir, env, exe, args})
		if exe == "go" && len(args) > 0 && args[0] == "version" { // the check of a Go pin: the go command runs the pin already
			return "go version go1.26.5 darwin/arm64", nil
		}
		return exe + " 1.0\nline2", nil
	}
	t.long = t.runIn
	t.stat = func(exe string) (string, time.Time, bool) { return "/bin/" + exe, f.mtime, true }
	t.mise = func() (Mise, bool) {
		if f.mise == nil {
			return nil, false
		}
		return f.mise, true
	}
	t.apps = func() []XcodeApp { return f.apps }
	t.Log = slog.New(slog.NewTextHandler(&f.logs, nil))
	return t
}

func (f *fakeTools) warnings() int { return strings.Count(f.logs.String(), "level=WARN") }

func noMise() (Mise, bool) { return nil, false }

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func byName(ts []checks.VerifyToolchain) map[string]checks.VerifyToolchain {
	m := map[string]checks.VerifyToolchain{}
	for _, x := range ts {
		m[x.Name] = x
	}
	return m
}

func TestToolchainsByMarker(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"go.mod": "module x\n", "package.json": `{"packageManager":"pnpm@9.1.0"}`})
	f := &fakeTools{}
	got := f.toolchains().For(context.Background(), root, root, nil)
	have := map[string]string{}
	for _, x := range got {
		have[x.Name] = x.Version
	}
	if have["go"] != "go 1.0 line2" || have["node"] == "" || have["packageManager"] != "pnpm@9.1.0" || have["daemon"] == "" {
		t.Fatalf("got %+v", got)
	}
	if _, ok := have["swift"]; ok {
		t.Fatalf("swift without a marker: %+v", got)
	}
	if _, ok := have["rust"]; ok {
		t.Fatalf("rust without a marker: %+v", got)
	}
	// Swift, Xcode and Cargo markers.
	writeFiles(t, root, map[string]string{"Package.swift": "", "Cargo.toml": ""})
	var all []string
	for _, x := range f.toolchains().For(context.Background(), root, root, nil) {
		all = append(all, x.Name)
	}
	if s := strings.Join(all, ","); !strings.Contains(s, "swift") || !strings.Contains(s, "xcodebuild") || !strings.Contains(s, "rust") {
		t.Fatalf("names %s", s)
	}
}

func TestToolchainsMissingTool(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "go.mod"), nil, 0o644)
	tc := NewToolchains(func(context.Context, string, ...string) (string, error) { return "", nil })
	tc.stat = func(string) (string, time.Time, bool) { return "", time.Time{}, false }
	tc.mise = noMise
	for _, x := range tc.For(context.Background(), root, root, nil) {
		if x.Name == "go" && x.Version != "missing" {
			t.Fatalf("got %+v", x)
		}
	}
}

func TestToolchainsCacheByMtime(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "go.mod"), nil, 0o644)
	f := &fakeTools{mtime: time.Unix(100, 0)}
	tc := f.toolchains()
	tc.For(context.Background(), root, root, nil)
	tc.For(context.Background(), root, root, nil)
	if len(f.calls) != 1 {
		t.Fatalf("calls %v", f.calls)
	}
	f.mtime = time.Unix(200, 0)
	tc.For(context.Background(), root, root, nil)
	if len(f.calls) != 2 {
		t.Fatalf("calls %v", f.calls)
	}
}

func nodeTool(root string) MiseTool {
	return MiseTool{Name: "node", Version: "22.19.0", Requested: "22.19.0", Source: filepath.Join(root, "mise.toml"), Installed: true}
}

func TestToolchainsMisePin(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"mise.toml": "[tools]\nnode = \"22.19.0\"\n", "package.json": "{}"})
	f := &fakeTools{mise: &fakeMise{current: []MiseTool{nodeTool(root)}}}
	got := f.toolchains().For(context.Background(), root, root, nil)
	if n := byName(got)["node"]; n != (checks.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}) {
		t.Fatalf("got %+v", got)
	}
	if slices.Contains(f.calls, "node") {
		t.Fatalf("the PATH node ran: %v", f.calls)
	}
	if want := "current " + root + " " + root; f.mise.calls[0] != want {
		t.Fatalf("mise calls %v, want %q", f.mise.calls, want)
	}
}

func TestToolchainsMisePinWithNoProbe(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{".tool-versions": "pnpm 10.1.0\n"})
	pnpm := MiseTool{Name: "pnpm", Version: "10.1.0", Source: filepath.Join(root, ".tool-versions"), Installed: true}
	f := &fakeTools{mise: &fakeMise{current: []MiseTool{pnpm}}}
	got := f.toolchains().For(context.Background(), root, root, nil)
	if p := byName(got)["pnpm"]; p != (checks.VerifyToolchain{Name: "pnpm", Version: "10.1.0", Source: "mise"}) {
		t.Fatalf("got %+v", got)
	}
}

func TestToolchainsMisePinOutsideTheRepo(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"mise.toml": "", "package.json": "{}"})
	for name, src := range map[string]string{"parent": filepath.Join(filepath.Dir(root), "mise.toml"), "global": "/home/dev/.config/mise/config.toml"} {
		t.Run(name, func(t *testing.T) {
			x := nodeTool(root)
			x.Source = src
			f := &fakeTools{mise: &fakeMise{current: []MiseTool{x}}}
			got := f.toolchains().For(context.Background(), root, root, nil)
			if n := byName(got)["node"]; n.Source != "" || n.Version != "node 1.0 line2" || !slices.Contains(f.calls, "node") {
				t.Fatalf("got %+v, calls %v", got, f.calls)
			}
		})
	}
}

func TestToolchainsMiseMissingOrUntrusted(t *testing.T) {
	gone := nodeTool("/x")
	gone.Installed, gone.Requested = false, "22"
	cases := map[string]*fakeMise{
		"untrusted":     {currentErr: ErrMiseUntrusted},
		"not installed": {current: []MiseTool{gone}},
		"no mise":       nil,
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, map[string]string{"mise.toml": "", "package.json": "{}"})
			if m != nil && len(m.current) > 0 {
				m.current[0].Source = filepath.Join(root, "mise.toml")
			}
			f := &fakeTools{mise: m}
			tc := f.toolchains()
			for range 2 {
				got := tc.For(context.Background(), root, root, nil)
				if n := byName(got)["node"]; n.Source != "" || n.Version != "node 1.0 line2" {
					t.Fatalf("got %+v", got)
				}
			}
			if n := f.warnings(); n != 1 {
				t.Fatalf("%d warnings: %s", n, f.logs.String())
			}
			// The text handler quotes the message, so a path with a backslash shows only in the root attribute.
			if l := f.logs.String(); name == "untrusted" && (!strings.Contains(l, "Run `mise trust` in ") || !strings.Contains(l, "root="+root)) {
				t.Fatalf("log: %s", f.logs.String())
			}
		})
	}
}

func TestToolchainsUninstalledExactMisePin(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"mise.toml": "", "package.json": "{}"})
	x := nodeTool(root)
	x.Installed = false
	f := &fakeTools{mise: &fakeMise{current: []MiseTool{x}}}
	got := f.toolchains().For(context.Background(), root, root, nil)
	if n := byName(got)["node"]; n != (checks.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}) {
		t.Fatalf("an exact request is a pin: %+v", got)
	}
	if f.warnings() != 0 {
		t.Fatalf("log: %s", f.logs.String())
	}
	// A request that is not exact keeps the PATH probe and a warning.
	x.Requested = "22"
	f = &fakeTools{mise: &fakeMise{current: []MiseTool{x}}}
	got = f.toolchains().For(context.Background(), root, root, nil)
	if n := byName(got)["node"]; n.Source != "" || !strings.HasPrefix(n.Version, "node 1.0") {
		t.Fatalf("a range is not a pin: %+v", got)
	}
	if !strings.Contains(f.logs.String(), "mise install") {
		t.Fatalf("log: %s", f.logs.String())
	}
}

func TestToolchainsInstall(t *testing.T) {
	ctx := context.Background()
	pin := checks.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}
	t.Run("installs", func(t *testing.T) {
		f := &fakeTools{mise: &fakeMise{}}
		tc := f.toolchains()
		if ok, err := tc.Install(ctx, pin); !ok || err != nil {
			t.Fatalf("%v %v", ok, err)
		}
		if f.mise.count("install node@22.19.0") != 1 {
			t.Fatalf("calls %v", f.mise.calls)
		}
		// It is there now.
		if ok, err := tc.Install(ctx, pin); ok || err != nil {
			t.Fatalf("again: %v %v", ok, err)
		}
		if f.mise.count("install node@22.19.0") != 1 {
			t.Fatalf("calls %v", f.mise.calls)
		}
	})
	t.Run("fails", func(t *testing.T) {
		f := &fakeTools{mise: &fakeMise{installErr: errors.New("exit status 1: fetching\nmise ERROR no such version")}}
		_, err := f.toolchains().Install(ctx, pin)
		if err == nil || err.Error() != "Cannot install node 22.19.0 with mise: mise ERROR no such version" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("no mise", func(t *testing.T) {
		f := &fakeTools{}
		if _, err := f.toolchains().Install(ctx, pin); err == nil || !strings.HasPrefix(err.Error(), "Cannot install node 22.19.0 with mise:") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("xcode", func(t *testing.T) {
		f := &fakeTools{}
		_, err := f.toolchains().Install(ctx, checks.VerifyToolchain{Name: "xcodebuild", Version: "Xcode 26", Source: ".xcode-version"})
		if err == nil || err.Error() != "Verify does not install Xcode." {
			t.Fatalf("%v", err)
		}
	})
}

func TestToolchainsInstalls(t *testing.T) {
	ctx := context.Background()
	f := &fakeTools{mise: &fakeMise{}}
	tc := f.toolchains()
	if got := tc.Installs(ctx); !slices.Equal(got, []string{"mise"}) {
		t.Fatalf("go 1.0 is no go 1.21: %v", got)
	}
	tc = f.toolchains()
	tc.run = func(context.Context, string, ...string) (string, error) { return "go1.26.5 darwin arm64", nil }
	if got := tc.Installs(ctx); !slices.Equal(got, []string{"mise", "go"}) {
		t.Fatalf("%v", got)
	}
	f.mise = nil
	tc = f.toolchains()
	tc.run = func(context.Context, string, ...string) (string, error) { return "go1.20.14 darwin arm64", nil }
	if got := tc.Installs(ctx); len(got) != 0 {
		t.Fatalf("go 1.20 and no mise: %v", got)
	}
}

func TestGoPinDownload(t *testing.T) {
	ctx := context.Background()
	pin := checks.VerifyToolchain{Name: "go", Version: "go1.26.5 darwin arm64", Source: "go.mod"}
	modCache := t.TempDir()
	setup := func(local, download string, downloadErr error) (*Toolchains, *[]runInCall) {
		f := &fakeTools{}
		tc := f.toolchains()
		var long []runInCall
		tc.runIn = func(_ context.Context, dir string, env []string, exe string, args ...string) (string, error) {
			if args[0] == "env" {
				return modCache, nil
			}
			return local, nil
		}
		tc.long = func(_ context.Context, dir string, env []string, exe string, args ...string) (string, error) {
			long = append(long, runInCall{dir, env, exe, args})
			return download, downloadErr
		}
		return tc, &long
	}
	tc, long := setup("go version go1.25.0 darwin/arm64", "go version go1.26.5 darwin/arm64", nil)
	ok, err := tc.Install(ctx, pin)
	if !ok || err != nil || len(*long) != 1 {
		t.Fatalf("%v %v %v", ok, err, *long)
	}
	if c := (*long)[0]; proc.EnvValue(c.env, "GOTOOLCHAIN") != "go1.26.5" || c.dir != os.TempDir() || !slices.Equal(c.args, []string{"version"}) {
		t.Fatalf("call %+v", c)
	}
	tc, _ = setup("go version go1.25.0 darwin/arm64", "go version go1.25.0 darwin/arm64", nil)
	if _, err = tc.Install(ctx, pin); err == nil || !strings.HasPrefix(err.Error(), "Cannot download go1.26.5: ") {
		t.Fatalf("bad output: %v", err)
	}
	tc, _ = setup("go version go1.25.0 darwin/arm64", "", errors.New("exit status 1: go: downloading go1.26.5\ngo: download go1.26.5: no network"))
	if _, err = tc.Install(ctx, pin); err == nil || err.Error() != "Cannot download go1.26.5: go: download go1.26.5: no network" {
		t.Fatalf("failed download: %v", err)
	}
	// The go command runs the pin already, or has it in the module cache: no download.
	tc, long = setup("go version go1.26.5 darwin/arm64", "", nil)
	if ok, err = tc.Install(ctx, pin); ok || err != nil || len(*long) != 0 {
		t.Fatalf("local: %v %v %v", ok, err, *long)
	}
	tc, long = setup("go version go1.25.0 darwin/arm64", "", nil)
	if err := os.MkdirAll(filepath.Join(modCache, "golang.org", "toolchain@v0.0.1-go1.26.5."+runtime.GOOS+"-"+runtime.GOARCH), 0o755); err != nil {
		t.Fatal(err)
	}
	if ok, err = tc.Install(ctx, pin); ok || err != nil || len(*long) != 0 {
		t.Fatalf("cached: %v %v %v", ok, err, *long)
	}
}

func TestToolchainsMisePinsAreKept(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"mise.toml": ""})
	now := time.Unix(1000, 0)
	f := &fakeTools{mise: &fakeMise{current: []MiseTool{nodeTool(root)}}}
	tc := f.toolchains()
	tc.now = func() time.Time { return now }
	tc.For(context.Background(), root, root, nil)
	tc.For(context.Background(), root, root, nil)
	if len(f.mise.calls) != 1 {
		t.Fatalf("calls %v", f.mise.calls)
	}
	now = now.Add(pinsTTL + time.Second)
	tc.For(context.Background(), root, root, nil)
	if len(f.mise.calls) != 2 {
		t.Fatalf("calls %v", f.mise.calls)
	}
}

func TestToolchainsGoToolchainLine(t *testing.T) {
	goVer := "go1.26.5 " + runtime.GOOS + " " + runtime.GOARCH
	t.Run("go.mod", func(t *testing.T) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{"go.mod": "module x\n\ngo 1.26.0\n\ntoolchain go1.26.5\n"})
		f := &fakeTools{}
		got := f.toolchains().For(context.Background(), root, root, map[string]string{})
		if g := byName(got)["go"]; g != (checks.VerifyToolchain{Name: "go", Version: goVer, Source: "go.mod"}) {
			t.Fatalf("got %+v", got)
		}
		if len(f.calls) != 0 {
			t.Fatalf("the go command ran: %v", f.calls)
		}
	})
	t.Run("go.work wins", func(t *testing.T) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{"go.mod": "module x\ntoolchain go1.25.1\n", "go.work": "go 1.26.0\ntoolchain go1.26.5\n"})
		got := (&fakeTools{}).toolchains().For(context.Background(), root, root, nil)
		if g := byName(got)["go"]; g.Source != "go.work" || !strings.HasPrefix(g.Version, "go1.26.5 ") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("go.mod of the folder wins over the root", func(t *testing.T) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{"go.mod": "module x\ntoolchain go1.25.1\n", "cli/go.mod": "module y\ntoolchain go1.26.5\n"})
		got := (&fakeTools{}).toolchains().For(context.Background(), root, filepath.Join(root, "cli"), nil)
		if g := byName(got)["go"]; g.Source != "go.mod" || !strings.HasPrefix(g.Version, "go1.26.5 ") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("the request env sets the same Go", func(t *testing.T) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{"go.mod": "module x\ntoolchain go1.26.5\n"})
		got := (&fakeTools{}).toolchains().For(context.Background(), root, root, map[string]string{"GOTOOLCHAIN": "go1.26.5"})
		if g := byName(got)["go"]; g.Source != "go.mod" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("the request env sets another Go", func(t *testing.T) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{"go.mod": "module x\ntoolchain go1.26.5\n"})
		f := &fakeTools{}
		got := f.toolchains().For(context.Background(), root, root, map[string]string{"GOTOOLCHAIN": "local"})
		if g := byName(got)["go"]; g.Source != "" || g.Version != "go 1.0 line2" || len(f.calls) != 1 {
			t.Fatalf("got %+v, calls %v", got, f.calls)
		}
	})
	t.Run("the daemon env applies when the request has none", func(t *testing.T) {
		t.Setenv("GOTOOLCHAIN", "local")
		root := t.TempDir()
		writeFiles(t, root, map[string]string{"go.mod": "module x\ntoolchain go1.26.5\n"})
		got := (&fakeTools{}).toolchains().For(context.Background(), root, root, nil)
		if g := byName(got)["go"]; g.Source != "" {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestToolchainsGoProbeRunsInTheFolder(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "cli")
	writeFiles(t, root, map[string]string{"cli/go.mod": "module x\n\ngo 1.26.0\n"})
	f := &fakeTools{}
	tc := f.toolchains()
	env := map[string]string{"PATH": "/usr/bin", "GOFLAGS": "-mod=mod"}
	tc.For(context.Background(), root, sub, env)
	if len(f.in) != 1 || f.in[0].dir != sub || f.in[0].exe != "go" || !slices.Equal(f.in[0].env, []string{"GOFLAGS=-mod=mod", "PATH=/usr/bin"}) {
		t.Fatalf("calls %+v", f.in)
	}
	tc.For(context.Background(), root, sub, env)
	if len(f.in) != 1 {
		t.Fatalf("the same go line missed the cache: %+v", f.in)
	}
	writeFiles(t, root, map[string]string{"cli/go.mod": "module x\n\ngo 1.27.0\n"})
	tc.For(context.Background(), root, sub, env)
	if len(f.in) != 2 {
		t.Fatalf("a new go line hit the cache: %+v", f.in)
	}
	tc.For(context.Background(), root, sub, map[string]string{"PATH": "/usr/bin", "GOTOOLCHAIN": "local"})
	if len(f.in) != 3 {
		t.Fatalf("a new GOTOOLCHAIN hit the cache: %+v", f.in)
	}
}

func TestToolchainsXcodeVersionFile(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Xcode is only on macOS.")
	}
	apps := []XcodeApp{{Path: "/Applications/Xcode.app", Version: "26.0.1", Build: "17A400"}, {Path: "/Applications/Xcode-26.2.app", Version: "26.2", Build: "17C52"}}
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"Package.swift": "", ".xcode-version": "26.0.1\n"})
	f := &fakeTools{apps: apps}
	got := f.toolchains().For(context.Background(), root, root, nil)
	if x := byName(got)["xcodebuild"]; x != (checks.VerifyToolchain{Name: "xcodebuild", Version: "Xcode 26.0.1 Build version 17A400", Source: ".xcode-version"}) {
		t.Fatalf("got %+v", got)
	}
	if slices.Contains(f.calls, "xcodebuild") {
		t.Fatalf("xcodebuild ran: %v", f.calls)
	}
	if len(f.in) != 1 || f.in[0].exe != "swift" || !slices.Contains(f.in[0].env, "DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer") {
		t.Fatalf("the swift probe: %+v", f.in)
	}
	// No app has the version: the probe works as before, with one warning.
	writeFiles(t, root, map[string]string{".xcode-version": "25.9\n"})
	f = &fakeTools{apps: apps}
	tc := f.toolchains()
	for range 2 {
		got = tc.For(context.Background(), root, root, nil)
	}
	if x := byName(got)["xcodebuild"]; x.Source != "" || x.Version != "xcodebuild 1.0 line2" || f.warnings() != 1 {
		t.Fatalf("got %+v, warnings %d", got, f.warnings())
	}
}

func TestToolchainsEnv(t *testing.T) {
	apps := []XcodeApp{{Path: "/Applications/Xcode.app", Version: "26.0.1", Build: "17A400"}}
	pins := []checks.VerifyToolchain{
		{Name: "node", Version: "22.19.0", Source: "mise"},
		{Name: "go", Version: "go1.26.5 darwin arm64", Source: "go.mod"},
		{Name: "xcodebuild", Version: "Xcode 26.0.1 Build version 17A400", Source: ".xcode-version"},
	}
	f := &fakeTools{apps: apps, mise: &fakeMise{bins: map[string][]string{"node@22.19.0": {"/mise/node/22.19.0/bin"}}}}
	tc := f.toolchains()
	got, err := tc.Env(context.Background(), pins, []string{"HOME=/h", "PATH=/usr/bin:/bin"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"HOME=/h", "PATH=/mise/node/22.19.0/bin" + string(os.PathListSeparator) + "/usr/bin:/bin", "GOTOOLCHAIN=go1.26.5", "DEVELOPER_DIR=" + apps[0].DeveloperDir()}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
	// An env that sets GOTOOLCHAIN keeps it. A missing PATH is made.
	got, err = tc.Env(context.Background(), pins[:2], []string{"GOTOOLCHAIN=go1.26.5"})
	if err != nil || !slices.Equal(got, []string{"GOTOOLCHAIN=go1.26.5", "PATH=/mise/node/22.19.0/bin"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	got, _ = tc.Env(context.Background(), pins[1:2], []string{"GOTOOLCHAIN=local"})
	if !slices.Equal(got, []string{"GOTOOLCHAIN=local"}) {
		t.Fatalf("got %v", got)
	}
	got, _ = tc.Env(context.Background(), pins[1:2], []string{"GOTOOLCHAIN="})
	if !slices.Equal(got, []string{"GOTOOLCHAIN=go1.26.5"}) {
		t.Fatalf("an empty GOTOOLCHAIN: got %v", got)
	}
	// A pin that is not installed fails.
	_, err = tc.Env(context.Background(), []checks.VerifyToolchain{{Name: "node", Version: "20.1.0", Source: "mise"}}, nil)
	if err == nil || err.Error() != "node 20.1.0 (mise) is not installed." {
		t.Fatalf("err %v", err)
	}
	f.mise = nil
	if _, err = tc.Env(context.Background(), pins[:1], nil); err == nil {
		t.Fatal("no error without mise")
	}
	// An env with no pins is not changed.
	got, err = tc.Env(context.Background(), []checks.VerifyToolchain{{Name: "node", Version: "v22.19.0"}}, []string{"PATH=/x"})
	if err != nil || !slices.Equal(got, []string{"PATH=/x"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestToolchainsAllListsMiseInstalls(t *testing.T) {
	f := &fakeTools{mise: &fakeMise{installed: []MiseTool{{Name: "node", Version: "22.19.0"}, {Name: "node", Version: "24.1.0"}}}}
	tc := f.toolchains()
	got := tc.All(context.Background())
	for _, v := range []string{"22.19.0", "24.1.0"} {
		if !slices.Contains(got, checks.VerifyToolchain{Name: "node", Version: v, Source: "mise"}) {
			t.Fatalf("got %+v", got)
		}
	}
	if !slices.Contains(got, checks.VerifyToolchain{Name: "node", Version: "node 1.0 line2"}) {
		t.Fatalf("the PATH node is gone: %+v", got)
	}
	tc.All(context.Background())
	if len(f.mise.calls) != 1 {
		t.Fatalf("the list was not kept: %v", f.mise.calls)
	}
}

func TestMiseCurrentSetsTrustAndReadsTheRealFormat(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake mise is a shell script")
	}
	bin := filepath.Join(t.TempDir(), "mise")
	script := `#!/bin/sh
echo "$MISE_TRUSTED_CONFIG_PATHS" > "$0.trust"
case "$1 $2" in
"ls --current") cat <<'JSON'
{"node":[{"version":"22.19.0","requested_version":"22","install_path":"/i","source":{"type":"mise.toml","path":"/r/mise.toml"},"installed":true,"active":true}],
 "pnpm":[{"version":"10.1.0","requested_version":"10.1.0","source":{"type":"mise.toml","path":"/r/mise.toml"},"installed":false,"active":true}]}
JSON
;;
"bin-paths node@22.19.0") echo /i/bin;;
*) echo "mise ERROR Config files in /r/mise.toml are not trusted." >&2; exit 1;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MISE_TRUSTED_CONFIG_PATHS", "")
	m := ExecMise{Bin: bin}
	got, err := m.Current(context.Background(), "/r", t.TempDir())
	if err != nil || len(got) != 2 || got[0] != (MiseTool{"node", "22.19.0", "22", "/r/mise.toml", true}) || got[1].Installed {
		t.Fatalf("got %+v, %v", got, err)
	}
	if b, _ := os.ReadFile(bin + ".trust"); strings.TrimSpace(string(b)) != "/r" {
		t.Fatalf("trusted paths %q", b)
	}
	if paths, err := m.BinPaths(context.Background(), "node", "22.19.0"); err != nil || !slices.Equal(paths, []string{"/i/bin"}) {
		t.Fatalf("paths %v, %v", paths, err)
	}
	if _, err := m.Installed(context.Background()); !errors.Is(err, ErrMiseUntrusted) {
		t.Fatalf("err %v", err)
	}
}

// noMiseTools reads the real tools but never starts mise.
func noMiseTools() *Toolchains {
	t := NewToolchains(ExecRun)
	t.mise = noMise
	return t
}
