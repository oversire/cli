package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session/hooks"
)

func TestMain(m *testing.M) {
	for _, k := range []string{"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "PI_SESSION_ID", "OMP_BASH_SESSION", "OVERSIRE_SESSION"} {
		os.Unsetenv(k)
	}
	// The visor of a live test starts the test binary as its holder: `oversire visor hold`.
	if len(os.Args) > 1 && os.Args[1] == "visor" {
		if err := visorCLI(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// freePort gives a port that is free now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

type noRun struct{ calls [][]string }

func (n *noRun) Run(_ context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	n.calls = append(n.calls, append([]string{exe}, args...))
	return nil, nil, nil
}

func testCLI(t *testing.T, stdin string) (*cli, *bytes.Buffer, *noRun) {
	dir := t.TempDir()
	paths := config.Paths{Dir: dir}
	run := &noRun{}
	out := &bytes.Buffer{}
	short := defaultWaits()
	short.floor = 5 * time.Millisecond // short waits between the polls of the worker commands
	return &cli{
		paths: paths, in: strings.NewReader(stdin), out: out,
		log:         slog.New(slog.DiscardHandler),
		secrets:     secret.New(run, "windows", secret.Daemon, paths.Token(), nil),
		clientStore: secret.New(run, "windows", secret.Client, filepath.Join(dir, "client.token"), nil),
		service:     service.NewManager("linux", dir, 1000, "/bin/oversire", run),
		exe:         "/bin/oversire",
		waits:       short,
		getenv:      func(string) string { return "" },
		// No test reaches the Orca of the user.
		findOrca: func() (string, bool) { return filepath.Join(dir, "no-orca"), false },
		newPeer:  func(hc *http.Client) fleet.Remote { return peer.New(hc) },
		hubPair:  hub.Pair,
	}, out, run
}

func fakePair(t *testing.T, role string, got *map[string]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pair" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(got)
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "abc123", "deviceId": "DEV1", "role": role, "account": "acc", "hookRoute": "h"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPairFromStdin(t *testing.T) {
	var body map[string]string
	srv := fakePair(t, "runner", &body)
	c, out, run := testCLI(t, "  ABCD-1234 \n")
	if err := c.pair(context.Background(), []string{"-", "--hub", srv.URL + "/", "--name", "mini"}); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "abcd-1234" || body["name"] != "mini" {
		t.Fatalf("body %v", body)
	}
	cfg, ok, _ := c.paths.LoadConfig()
	if !ok || cfg.Hub != srv.URL || cfg.Device != "DEV1" || cfg.Name != "mini" {
		t.Fatalf("config %#v", cfg)
	}
	if tok, _ := c.secrets.Get(context.Background(), "DEV1"); tok != "abc123" {
		t.Fatal(tok)
	}
	for _, call := range run.calls {
		if strings.Contains(strings.Join(call, " "), "abc123") || strings.Contains(strings.Join(call, " "), "abcd") {
			t.Fatalf("argv holds a secret: %q", call)
		}
	}
	if !strings.Contains(out.String(), "Paired as mini") {
		t.Fatal(out.String())
	}
	if st, _ := os.Stat(c.paths.Config()); goruntime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", st.Mode())
	}
}

func TestPairFlagsBeforeCode(t *testing.T) {
	var body map[string]string
	srv := fakePair(t, "runner", &body)
	c, _, _ := testCLI(t, "")
	if err := c.pair(context.Background(), []string{"--hub", srv.URL, "WXYZ-0000"}); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "wxyz-0000" || body["name"] == "" {
		t.Fatalf("body %v", body)
	}
}

func TestPairClientCodeFails(t *testing.T) {
	var body map[string]string
	srv := fakePair(t, "client", &body)
	c, _, _ := testCLI(t, "")
	err := c.pair(context.Background(), []string{"ABCD-1234", "--hub", srv.URL})
	if err == nil || err.Error() != "This code is for a client. Make a runner code in the console." {
		t.Fatal(err)
	}
	if cfg, _, _ := c.paths.LoadConfig(); cfg.Paired() {
		t.Fatal("a client code paired the daemon")
	}
}

func TestStatusJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Hub: "https://hub", Device: "DEV1", Name: "mini"})
	if err := c.status(context.Background(), []string{"--json"}); err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"version", "roles", "paired", "device", "hub", "connected", "since", "lastError", "service", "runtimes"} {
		if _, ok := r[k]; !ok {
			t.Errorf("status has no %s", k)
		}
	}
	if r["paired"] != true || r["device"] != "DEV1" || r["connected"] != false {
		t.Fatal(r)
	}
}

func TestInstallKeepAwake(t *testing.T) {
	c, _, _ := testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Hub: "https://hub", Device: "DEV1"})
	if err := c.install(context.Background(), []string{"--keep-awake"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _, _ := c.paths.LoadConfig(); !cfg.KeepAwake {
		t.Fatal("keepAwake not stored")
	}
}

func TestInstallKeepsKeepAwake(t *testing.T) {
	c, _, _ := testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Hub: "https://hub", Device: "DEV1", KeepAwake: true})
	if err := c.install(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if cfg, _, _ := c.paths.LoadConfig(); !cfg.KeepAwake {
		t.Fatal("keepAwake cleared by an install without the flag")
	}
	if err := c.install(context.Background(), []string{"--keep-awake=false"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _, _ := c.paths.LoadConfig(); cfg.KeepAwake {
		t.Fatal("keepAwake stays after --keep-awake=false")
	}
}

func TestMoveServiceReloadsAtTheNewPath(t *testing.T) {
	c, _, run := testCLI(t, "")
	c.home = t.TempDir()
	c.service = service.NewManager("darwin", c.home, 501, "/old/oversire", run)
	var started []string
	c.restart = func(exe string) error { started = append(started, exe); return nil }
	if _, err := hooks.NewInstaller(c.home, "/old/oversire").Install("claude"); err != nil {
		t.Fatal(err)
	}
	r := fleet.Result{Latest: "0.4.0", Installed: "0.4.0", Exe: "/new/oversire", From: "/old/oversire"}
	if err := c.moveService(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(started, []string{"/new/oversire"}) {
		t.Fatalf("restart %q", started)
	}
	plist, err := os.ReadFile(c.service.ReloadPath())
	if err != nil || !strings.Contains(string(plist), "<string>/new/oversire</string>") || strings.Contains(string(plist), "/old/oversire") {
		t.Fatalf("reload plist %s %v", plist, err)
	}
	if !slices.ContainsFunc(run.calls, func(call []string) bool {
		return call[0] == "launchctl" && call[1] == "bootstrap" && call[len(call)-1] == c.service.ReloadPath()
	}) {
		t.Fatalf("calls %q", run.calls)
	}
	cfg, err := os.ReadFile(filepath.Join(c.home, ".claude", "settings.json"))
	if err != nil || !strings.Contains(string(cfg), "/new/oversire") || strings.Contains(string(cfg), "/old/oversire") {
		t.Fatalf("hooks %s %v", cfg, err)
	}
}

func TestPairAddsRunnerRole(t *testing.T) {
	var body map[string]string
	srv := fakePair(t, "runner", &body)
	c, _, _ := testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, MaxSessions: 4})
	if err := c.pair(context.Background(), []string{"ABCD-1234", "--hub", srv.URL}); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := c.paths.LoadConfig()
	if !cfg.Has(config.RoleServe) || !cfg.Has(config.RoleRunner) || cfg.MaxSessions != 4 || !cfg.Paired() {
		t.Fatalf("config %#v", cfg)
	}
}

func TestNewInstallGetsServe(t *testing.T) {
	c, _, _ := testCLI(t, "")
	cfg, err := c.setup(context.Background())
	if err != nil || !cfg.Has(config.RoleServe) || cfg.Has(config.RoleRunner) {
		t.Fatalf("%#v %v", cfg, err)
	}
}

// OVERSIRE-413: the first start writes a fixed machine name. The name of the group file wins.
func TestSetupSetsTheName(t *testing.T) {
	c, _, _ := testCLI(t, "")
	cfg, err := c.setup(context.Background())
	if err != nil || cfg.Name != config.ShortHost() || strings.Contains(cfg.Name, ".") {
		t.Fatalf("%q %v", cfg.Name, err)
	}
	if saved, _, _ := c.paths.LoadConfig(); saved.Name != cfg.Name {
		t.Fatalf("saved %q", saved.Name)
	}

	c, _, _ = testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}})
	_ = os.WriteFile(filepath.Join(c.paths.Dir, "group.json"), []byte(`{"id":"g1","self":"mbp.tail8ed2.ts.net"}`), 0o600)
	if cfg, _ := c.setup(context.Background()); cfg.Name != "mbp.tail8ed2.ts.net" {
		t.Fatalf("got %q, want the name in the group", cfg.Name)
	}

	c, _, _ = testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Name: "mbp"})
	_ = os.WriteFile(filepath.Join(c.paths.Dir, "group.json"), []byte(`{"id":"g1","self":"mbp.local"}`), 0o600)
	if cfg, _ := c.setup(context.Background()); cfg.Name != "mbp" {
		t.Fatalf("got %q, want the name of the config", cfg.Name)
	}
}

func TestCommandTree(t *testing.T) {
	c, out, _ := testCLI(t, "")
	if err := c.dispatch(context.Background(), []string{"help"}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"oversire daemon run", "oversire daemon install", "oversire daemon uninstall", "oversire daemon status",
		"oversire hub pair", "oversire digest", "oversire version"} {
		if !strings.Contains(out.String(), cmd) {
			t.Errorf("help has no %q", cmd)
		}
	}
	for old, want := range renamed {
		err := c.dispatch(context.Background(), []string{old})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", old, err)
		}
	}
	if err := c.dispatch(context.Background(), []string{"nope"}); err == nil {
		t.Fatal("unknown command passed")
	}
}

func TestReloadOnce(t *testing.T) {
	c, _, run := testCLI(t, "")
	dir := t.TempDir()
	c.service = service.NewManager("darwin", dir, 501, "/bin/oversire", run)
	c.getenv = func(k string) string {
		if k == "XPC_SERVICE_NAME" {
			return service.Current().Label
		}
		return ""
	}
	old := strings.Replace(c.service.Template(), "Interactive", "Standard", 1)
	if err := os.MkdirAll(filepath.Dir(c.service.PlistPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.service.PlistPath(), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	count := func() (n int) {
		for _, call := range run.calls {
			if call[0] == "launchctl" && call[1] == "bootstrap" {
				n++
			}
		}
		return n
	}
	if !c.newDaemon().reloadServiceIfOld(context.Background(), data) || count() != 1 {
		t.Fatalf("calls %q", run.calls)
	}
	if c.newDaemon().reloadServiceIfOld(context.Background(), data) || count() != 1 {
		t.Fatalf("second call ran: %q", run.calls)
	}
	// A child process of another job does not reload.
	os.Remove(filepath.Join(data, "service-reload"))
	c.getenv = func(string) string { return "" }
	if c.newDaemon().reloadServiceIfOld(context.Background(), data) || count() != 1 {
		t.Fatalf("not the daemon: %q", run.calls)
	}
}

func TestReloadServiceKeepsConfig(t *testing.T) {
	c, _, run := testCLI(t, "")
	c.service = service.NewManager("darwin", t.TempDir(), 501, "/bin/oversire", run)
	if err := c.paths.SaveConfig(config.Config{KeepAwake: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.service.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.reloadService(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cfg, _, _ := c.paths.LoadConfig(); !cfg.KeepAwake {
		t.Fatal("keep-awake cleared")
	}
	if _, err := os.Stat(c.service.ReloadPath()); err == nil {
		t.Fatal("one-shot plist remains")
	}
	if _, err := os.Stat(c.service.PlistPath()); err != nil {
		t.Fatal(err)
	}
}

func TestHarnessSessionOf(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want harnessSession
	}{
		{nil, harnessSession{}},
		{map[string]string{"CLAUDE_CODE_SESSION_ID": "c1"}, harnessSession{"claude", "c1"}},
		{map[string]string{"CODEX_THREAD_ID": "x1"}, harnessSession{"codex", "x1"}},
		{map[string]string{"PI_SESSION_ID": "o1"}, harnessSession{"omp", "o1"}},
		{map[string]string{"OMP_BASH_SESSION": "o2@123"}, harnessSession{"omp", "o2"}},
		{map[string]string{"PI_SESSION_ID": "o1", "OMP_BASH_SESSION": "o2@123"}, harnessSession{"omp", "o1"}},
		{map[string]string{"CLAUDE_CODE_SESSION_ID": "c1", "CODEX_THREAD_ID": "x1"}, harnessSession{"claude", "c1"}},
		{map[string]string{"CODEX_THREAD_ID": "x1", "PI_SESSION_ID": "o1"}, harnessSession{"codex", "x1"}},
		{map[string]string{"CLAUDE_CODE_SESSION_ID": "", "CODEX_THREAD_ID": "x1"}, harnessSession{"codex", "x1"}},
		{map[string]string{"OPENCODE_SESSION_ID": "ses_1"}, harnessSession{"opencode", "ses_1"}},
		{map[string]string{"OPENCODE_SESSION_ID": "ses_1", "ORCA_OPENCODE_AGENT": "opencode2"}, harnessSession{"opencode2", "ses_1"}},
		{map[string]string{"CLAUDE_CODE_SESSION_ID": "c1", "OPENCODE_SESSION_ID": "ses_1"}, harnessSession{"claude", "c1"}},
		{map[string]string{"CODEX_THREAD_ID": "x1", "OPENCODE_SESSION_ID": "ses_1"}, harnessSession{"codex", "x1"}},
		{map[string]string{"OPENCODE_SESSION_ID": "ses_1", "PI_SESSION_ID": "o1"}, harnessSession{"opencode", "ses_1"}},
	} {
		if got := harnessSessionOf(func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("%v: %+v, want %+v", tc.env, got, tc.want)
		}
	}
}
