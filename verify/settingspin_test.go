package verify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

var lintPin = wire.VerifyToolchain{Name: "golangci-lint", Version: "2.14.0", Source: wire.PinSourceSettings}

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
	node := wire.VerifyToolchain{Name: "node", Version: "22.19.0", Source: wire.PinSourceSettings}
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
	node := wire.VerifyToolchain{Name: "node", Version: "20.1.0", Source: wire.PinSourceSettings}
	for range 2 {
		got := tc.For(context.Background(), root, root, nil, node)
		if n := byName(got)["node"]; n != (wire.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}) {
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
	got, err := tc.Env(context.Background(), []wire.VerifyToolchain{lintPin}, []string{"PATH=/usr/bin"})
	if err != nil || !slices.Equal(got, []string{"PATH=/mise/lint/bin" + string(os.PathListSeparator) + "/usr/bin"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	other := wire.VerifyToolchain{Name: "golangci-lint", Version: "2.15.0", Source: wire.PinSourceSettings}
	if _, err := tc.Env(context.Background(), []wire.VerifyToolchain{other}, nil); err == nil || err.Error() != "golangci-lint 2.15.0 (settings) is not installed." {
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
	got := settingsPins(wire.VerifyRepoSettings{Pins: []string{"golangci-lint@2.14.0", "node@22", "npm:@biomejs/biome@1.9.4"}})
	want := []wire.VerifyToolchain{lintPin, {Name: "npm:@biomejs/biome", Version: "1.9.4", Source: wire.PinSourceSettings}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestPickSettingsPin(t *testing.T) {
	have := []wire.VerifyToolchain{{Name: "golangci-lint", Version: "2.14.0", Source: "mise"}}
	if m, _ := missingToolchains(have, []wire.VerifyToolchain{lintPin}, nil); len(m) != 0 {
		t.Fatalf("missing %+v", m)
	}
	m, inst := missingToolchains(nil, []wire.VerifyToolchain{lintPin}, []string{"mise"})
	if len(m) != 0 || !slices.Equal(inst, []wire.VerifyToolchain{lintPin}) {
		t.Fatalf("missing %+v install %+v", m, inst)
	}
	m, inst = missingToolchains(nil, []wire.VerifyToolchain{lintPin}, nil)
	if len(inst) != 0 || toolchainList(m) != "golangci-lint 2.14.0 (settings)" {
		t.Fatalf("missing %+v install %+v", m, inst)
	}
	// A version on the PATH does not cover a pin.
	if m, _ := missingToolchains([]wire.VerifyToolchain{{Name: "golangci-lint", Version: "2.14.0"}}, []wire.VerifyToolchain{lintPin}, nil); len(m) != 1 {
		t.Fatalf("missing %+v", m)
	}
}

func settingsKeyer(t *testing.T, s *wire.VerifyRepoSettings) (*Keyer, *int) {
	t.Helper()
	f := &fakeTools{mise: &fakeMise{}}
	k := NewKeyer(NewGit(), f.toolchains(), t.TempDir())
	calls := 0
	if s != nil {
		k.Settings = func(context.Context, string) wire.VerifyRepoSettings { calls++; return *s }
	}
	return k, &calls
}

func TestKeySettingsPin(t *testing.T) {
	dir := repo(t)
	plain, _ := settingsKeyer(t, nil)
	base := input(t, plain, dir, nil)
	k, _ := settingsKeyer(t, &wire.VerifyRepoSettings{Pins: []string{"golangci-lint@2.14.0"}})
	in := input(t, k, dir, nil)
	if got := byName(in.Toolchains)["golangci-lint"]; got != lintPin {
		t.Fatalf("toolchains %+v", in.Toolchains)
	}
	if in.Key() == base.Key() {
		t.Fatal("the pin is not in the key")
	}
	empty, _ := settingsKeyer(t, &wire.VerifyRepoSettings{})
	if input(t, empty, dir, nil).Key() != base.Key() {
		t.Fatal("empty settings change the key")
	}
}

func TestKeyReadsTheSettingsOnce(t *testing.T) {
	_, app, _ := extraRig(t)
	k, calls := settingsKeyer(t, &wire.VerifyRepoSettings{Links: []string{"o/oversire"}, Pins: []string{"golangci-lint@2.14.0"}})
	in := input(t, k, app, nil)
	if *calls != 1 {
		t.Fatalf("%d calls", *calls)
	}
	if len(in.Linked) != 1 || byName(in.Toolchains)["golangci-lint"] != lintPin {
		t.Fatalf("linked %+v toolchains %+v", in.Linked, in.Toolchains)
	}
}

func TestPickSettingsPinChoice(t *testing.T) {
	srv := func(installs []string, tc ...wire.VerifyToolchain) map[string]*httptest.Server {
		return map[string]*httptest.Server{"mba": loadServer(t, &wire.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: tc, Installs: installs}, 0)}
	}
	in := Input{Repo: "o/r", Toolchains: []wire.VerifyToolchain{lintPin}}
	if c := pickChoice(t, in, srv(nil, wire.VerifyToolchain{Name: "golangci-lint", Version: "2.14.0", Source: "mise"})); c.Machine != "mba" || len(c.Install) != 0 {
		t.Fatalf("a mise install covers the pin: %+v", c)
	}
	if c := pickChoice(t, in, srv([]string{"mise"})); c.Machine != "mba" || !slices.Equal(c.Install, []wire.VerifyToolchain{lintPin}) {
		t.Fatalf("mise installs the pin: %+v", c)
	}
	if c := pickChoice(t, in, srv(nil)); c.Machine != "" || c.Why != "mba: the toolchain differs: golangci-lint 2.14.0 (settings)" {
		t.Fatalf("no installs: %+v", c)
	}
}

func TestRemoteInstallsSettingsPin(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	f := &fakeTools{mise: &fakeMise{}}
	r.n.b.keyer.tools = f.toolchains()
	r.pushHead(t)
	if code, text := r.postPins(t, "vr_set", lintPin); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_set")
	if n := f.mise.count("install golangci-lint@2.14.0"); n != 1 {
		t.Fatalf("installs %d: %v", n, f.mise.calls)
	}
	runner.mu.Lock()
	env := runner.specs[0].Env
	runner.mu.Unlock()
	if p := envValue(env, "PATH"); !strings.HasPrefix(p, "/mise/golangci-lint/2.14.0/bin"+string(os.PathListSeparator)) {
		t.Fatalf("PATH %q", p)
	}
	r.n.rows.mu.Lock()
	defer r.n.rows.mu.Unlock()
	if len(r.n.rows.tools) != 1 || r.n.rows.tools[0].tool != lintPin || r.n.rows.tools[0].tool.Source != "settings" {
		t.Fatalf("rows %+v", r.n.rows.tools)
	}
}

func TestRemoteRefusesSettingsPinWithoutMise(t *testing.T) {
	r := newTargetRigWith(t, newFakeRunner())
	r.n.b.keyer.tools = (&fakeTools{}).toolchains()
	r.pushHead(t)
	code, text := r.postPins(t, "vr_nomise", lintPin)
	if code != http.StatusConflict || !strings.Contains(text, "The toolchain differs: golangci-lint 2.14.0 (settings).") {
		t.Fatalf("%d %s", code, text)
	}
	if _, err := r.n.ledger.Get(context.Background(), "vr_nomise"); err == nil {
		t.Fatal("the target wrote a record")
	}
}

func TestRemoteFindsAToolOfASettingsPin(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/pinned-lint", []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeTools{mise: &fakeMise{
		installed: []MiseTool{{Name: "golangci-lint", Version: "2.14.0"}},
		bins:      map[string][]string{"golangci-lint@2.14.0": {bin}},
	}}
	r.n.b.keyer.tools = f.toolchains()
	r.pushHead(t)
	if code, text := r.postArgv(t, "vr_nolint", []string{"pinned-lint", "run"}); code != http.StatusConflict || !strings.Contains(text, "The command pinned-lint is not on mbt.") {
		t.Fatalf("%d %s", code, text)
	}
	if code, text := r.postArgv(t, "vr_lint", []string{"pinned-lint", "run"}, lintPin); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_lint")
}

func TestRemoteSettingsPinPlacesAndInstalls(t *testing.T) {
	home, member := pair(t, Exec{})
	home.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	hf := &fakeTools{mise: &fakeMise{}}
	home.b.keyer.tools = hf.toolchains()
	mf := &fakeTools{mise: &fakeMise{}}
	member.b.keyer.tools = mf.toolchains()
	member.b.keyer.Settings = func(context.Context, string) wire.VerifyRepoSettings {
		return wire.VerifyRepoSettings{Pins: []string{"golangci-lint@2.14.0"}}
	}

	a := member.request(t, src, true, "sh", "-c", "true")
	if a.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
	}
	run, err := member.b.Wait(context.Background(), a.Run.ID, 30*time.Second)
	if err != nil || run.State != wire.VerifyPassed || run.Machine != "mbp" {
		t.Fatalf("%v %+v", err, run)
	}
	if n := hf.mise.count("install golangci-lint@2.14.0"); n != 1 {
		t.Fatalf("installs on the target: %d", n)
	}
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if len(home.rows.tools) != 1 || home.rows.tools[0].tool != lintPin {
		t.Fatalf("rows %+v", home.rows.tools)
	}
}

func TestLocalRunInstallsSettingsPin(t *testing.T) {
	r := newRig(t, nil)
	f := &fakeTools{mise: &fakeMise{}}
	r.b.keyer.tools = f.toolchains()
	r.b.keyer.Settings = func(context.Context, string) wire.VerifyRepoSettings {
		return wire.VerifyRepoSettings{Pins: []string{"golangci-lint@2.14.0"}}
	}
	a := r.request(t, r.req("npm", "test"))
	run := r.finish(t, a.Run.ID)
	if run.State != wire.VerifyPassed || !slices.Contains(run.Toolchains, lintPin) {
		t.Fatalf("%+v", run)
	}
	if n := f.mise.count("install golangci-lint@2.14.0"); n != 1 {
		t.Fatalf("installs %d: %v", n, f.mise.calls)
	}
	r.runner.mu.Lock()
	env := r.runner.specs[0].Env
	r.runner.mu.Unlock()
	if p := envValue(env, "PATH"); !strings.HasPrefix(p, "/mise/golangci-lint/2.14.0/bin"+string(os.PathListSeparator)) {
		t.Fatalf("PATH %q", p)
	}
}
