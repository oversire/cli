package verify

import (
	"context"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

var lintPin = checks.VerifyToolchain{Name: "golangci-lint", Version: "2.14.0", Source: checks.PinSourceSettings}

func TestToolchainsSettingsPin(t *testing.T) {
	root := t.TempDir()
	f := &fakeTools{mise: &fakeMise{}}
	got := f.toolchains().For(context.Background(), root, root, nil, lintPin)
	if p := byName(got)["golangci-lint"]; p != lintPin {
		t.Fatalf("got %+v", got)
	}
	if len(f.mise.calls) != 0 {
		t.Fatalf("mise calls %v", f.mise.calls)
	}
}

func TestToolchainsSettingsPinReplacesTheProbe(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"package.json": "{}"})
	f := &fakeTools{}
	node := checks.VerifyToolchain{Name: "node", Version: "22.19.0", Source: checks.PinSourceSettings}
	got := f.toolchains().For(context.Background(), root, root, nil, node)
	if len(byName(got)) != len(got) {
		t.Fatalf("a tool twice: %+v", got)
	}
	if byName(got)["node"] != node || slices.Contains(f.calls, "node") {
		t.Fatalf("got %+v, calls %v", got, f.calls)
	}
}

func TestToolchainsMisePinWinsOverSettings(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"mise.toml": "[tools]\nnode = \"22.19.0\"\n", "package.json": "{}"})
	f := &fakeTools{mise: &fakeMise{current: []MiseTool{nodeTool(root)}}}
	tc := f.toolchains()
	node := checks.VerifyToolchain{Name: "node", Version: "20.1.0", Source: checks.PinSourceSettings}
	for range 2 {
		got := tc.For(context.Background(), root, root, nil, node)
		if n := byName(got)["node"]; n != (checks.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}) {
			t.Fatalf("got %+v", got)
		}
	}
	if f.warnings() != 1 || !strings.Contains(f.logs.String(), "The mise config of the repo pins node. Verify ignores the pin of the repo settings.") {
		t.Fatalf("logs %s", f.logs.String())
	}
}

func TestToolchainsEnvSettingsPin(t *testing.T) {
	f := &fakeTools{mise: &fakeMise{bins: map[string][]string{"golangci-lint@2.14.0": {"/mise/lint/bin"}}}}
	tc := f.toolchains()
	got, err := tc.Env(context.Background(), []checks.VerifyToolchain{lintPin}, []string{"PATH=/usr/bin"})
	if err != nil || !slices.Equal(got, []string{"PATH=/mise/lint/bin" + string(os.PathListSeparator) + "/usr/bin"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	other := checks.VerifyToolchain{Name: "golangci-lint", Version: "2.15.0", Source: checks.PinSourceSettings}
	if _, err := tc.Env(context.Background(), []checks.VerifyToolchain{other}, nil); err == nil || err.Error() != "golangci-lint 2.15.0 (settings) is not installed." {
		t.Fatalf("err %v", err)
	}
}

func TestToolchainsInstallSettingsPin(t *testing.T) {
	f := &fakeTools{mise: &fakeMise{}}
	tc := f.toolchains()
	if ok, err := tc.Install(context.Background(), lintPin); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if ok, err := tc.Install(context.Background(), lintPin); ok || err != nil {
		t.Fatalf("again: %v %v", ok, err)
	}
	if f.mise.count("install golangci-lint@2.14.0") != 1 {
		t.Fatalf("calls %v", f.mise.calls)
	}
}

func TestSettingsPinsParse(t *testing.T) {
	got := settingsPins(checks.VerifyRepoSettings{Pins: []string{"golangci-lint@2.14.0", "node@22", "npm:@biomejs/biome@1.9.4"}})
	want := []checks.VerifyToolchain{lintPin, {Name: "npm:@biomejs/biome", Version: "1.9.4", Source: checks.PinSourceSettings}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestPickSettingsPin(t *testing.T) {
	have := []checks.VerifyToolchain{{Name: "golangci-lint", Version: "2.14.0", Source: "mise"}}
	if m, _ := missingToolchains(have, []checks.VerifyToolchain{lintPin}, nil); len(m) != 0 {
		t.Fatalf("missing %+v", m)
	}
	m, inst := missingToolchains(nil, []checks.VerifyToolchain{lintPin}, []string{"mise"})
	if len(m) != 0 || !slices.Equal(inst, []checks.VerifyToolchain{lintPin}) {
		t.Fatalf("missing %+v install %+v", m, inst)
	}
	m, inst = missingToolchains(nil, []checks.VerifyToolchain{lintPin}, nil)
	if len(inst) != 0 || toolchainList(m) != "golangci-lint 2.14.0 (settings)" {
		t.Fatalf("missing %+v install %+v", m, inst)
	}
	// A version on the PATH does not cover a pin.
	if m, _ := missingToolchains([]checks.VerifyToolchain{{Name: "golangci-lint", Version: "2.14.0"}}, []checks.VerifyToolchain{lintPin}, nil); len(m) != 1 {
		t.Fatalf("missing %+v", m)
	}
}

func settingsKeyer(t *testing.T, s *checks.VerifyRepoSettings) (*Keyer, *int) {
	t.Helper()
	f := &fakeTools{mise: &fakeMise{}}
	k := NewKeyer(NewGit(), f.toolchains(), t.TempDir())
	calls := 0
	if s != nil {
		k.Settings = func(context.Context, string) checks.VerifyRepoSettings { calls++; return *s }
	}
	return k, &calls
}

func TestKeySettingsPin(t *testing.T) {
	dir := repo(t)
	plain, _ := settingsKeyer(t, nil)
	base := input(t, plain, dir, nil)
	k, _ := settingsKeyer(t, &checks.VerifyRepoSettings{Pins: []string{"golangci-lint@2.14.0"}})
	in := input(t, k, dir, nil)
	if got := byName(in.Toolchains)["golangci-lint"]; got != lintPin {
		t.Fatalf("toolchains %+v", in.Toolchains)
	}
	if in.Key() == base.Key() {
		t.Fatal("the pin is not in the key")
	}
	empty, _ := settingsKeyer(t, &checks.VerifyRepoSettings{})
	if input(t, empty, dir, nil).Key() != base.Key() {
		t.Fatal("empty settings change the key")
	}
}

// osPair gives the name of this system in a system list, and one other name.
func osPair() (here, other string) {
	here, other = checks.VerifyOSName(runtime.GOOS), "linux"
	if here == "linux" {
		other = "mac"
	}
	return here, other
}

func TestKeySettingsOS(t *testing.T) {
	dir := repo(t)
	write(t, dir, "go.mod", "module m\n\ngo 1.26\n\ntoolchain go1.26.5\n")
	here, other := osPair()
	both := []string{here, other}
	slices.Sort(both)
	platform, list := runtime.GOOS+"/"+runtime.GOARCH, strings.Join(both, ",")
	pin := "go1.26.5 " + runtime.GOOS + " " + runtime.GOARCH
	plain, _ := settingsKeyer(t, nil)
	for _, c := range []struct {
		name          string
		os            []string
		env           map[string]string
		daemon, goPin string
	}{
		{"no list", nil, map[string]string{}, platform, pin},
		{"this system and one other", both, map[string]string{}, list, "go1.26.5"},
		{"only another system", []string{other}, map[string]string{}, platform, pin},
		{"a build target", both, map[string]string{"GOOS": "plan9"}, list, "go1.26.5 plan9 " + runtime.GOARCH},
	} {
		t.Run(c.name, func(t *testing.T) {
			k, _ := settingsKeyer(t, &checks.VerifyRepoSettings{OS: c.os})
			in := input(t, k, dir, c.env)
			got := byName(in.Toolchains)
			if got["daemon"].Version != c.daemon || got["go"].Version != c.goPin {
				t.Fatalf("toolchains %+v", in.Toolchains)
			}
			if same := in.Key() == input(t, plain, dir, c.env).Key(); same != (c.daemon == platform) {
				t.Fatalf("same key as with no settings: %v", same)
			}
		})
	}
	// The key of a repo with no list must not change with a new release: the cached passes stay.
	fixed := Input{Dir: ".", Argv: []string{"go", "test"}, Repo: "o/r", Tree: "t", Locks: map[string]string{}, Links: map[string]string{}, Env: map[string]string{}, Full: true,
		Toolchains: []checks.VerifyToolchain{{Name: "daemon", Version: "linux/amd64"}, {Name: "go", Version: "go1.26.5 linux amd64", Source: "go.mod"}}}
	if got := fixed.Key(); got != "c5880df63b95c6e0acd634537117c0182479762d6a88e149988791adf1bd3a60" {
		t.Fatalf("key %s", got)
	}
}

func TestKeyReadsTheSettingsOnce(t *testing.T) {
	_, app, _ := extraRig(t)
	k, calls := settingsKeyer(t, &checks.VerifyRepoSettings{Links: []string{"o/oversire"}, Pins: []string{"golangci-lint@2.14.0"}})
	in := input(t, k, app, nil)
	if *calls != 1 {
		t.Fatalf("%d calls", *calls)
	}
	if len(in.Linked) != 1 || byName(in.Toolchains)["golangci-lint"] != lintPin {
		t.Fatalf("linked %+v toolchains %+v", in.Linked, in.Toolchains)
	}
}

func TestPickSettingsPinChoice(t *testing.T) {
	srv := func(installs []string, tc ...checks.VerifyToolchain) map[string]*httptest.Server {
		return map[string]*httptest.Server{"mba": loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: tc, Installs: installs}, 0)}
	}
	in := Input{Repo: "o/r", Toolchains: []checks.VerifyToolchain{lintPin}}
	if c := pickChoice(t, in, srv(nil, checks.VerifyToolchain{Name: "golangci-lint", Version: "2.14.0", Source: "mise"})); c.Machine != "mba" || len(c.Install) != 0 {
		t.Fatalf("a mise install covers the pin: %+v", c)
	}
	if c := pickChoice(t, in, srv([]string{"mise"})); c.Machine != "mba" || !slices.Equal(c.Install, []checks.VerifyToolchain{lintPin}) {
		t.Fatalf("mise installs the pin: %+v", c)
	}
	if c := pickChoice(t, in, srv(nil)); c.Machine != "" || c.Why != "mba: the toolchain differs: golangci-lint 2.14.0 (settings)" {
		t.Fatalf("no installs: %+v", c)
	}
}

func TestLocalRunInstallsSettingsPin(t *testing.T) {
	r := newRig(t, nil)
	f := &fakeTools{mise: &fakeMise{}}
	r.b.keyer.tools = f.toolchains()
	r.b.keyer.Settings = func(context.Context, string) checks.VerifyRepoSettings {
		return checks.VerifyRepoSettings{Pins: []string{"golangci-lint@2.14.0"}}
	}
	a := r.request(t, r.req("npm", "test"))
	run := r.finish(t, a.Run.ID)
	if run.State != checks.VerifyPassed || !slices.Contains(run.Toolchains, lintPin) {
		t.Fatalf("%+v", run)
	}
	if n := f.mise.count("install golangci-lint@2.14.0"); n != 1 {
		t.Fatalf("installs %d: %v", n, f.mise.calls)
	}
	r.runner.mu.Lock()
	env := r.runner.specs[0].Env
	r.runner.mu.Unlock()
	if p := proc.EnvValue(env, "PATH"); !strings.HasPrefix(p, "/mise/golangci-lint/2.14.0/bin"+string(os.PathListSeparator)) {
		t.Fatalf("PATH %q", p)
	}
}
