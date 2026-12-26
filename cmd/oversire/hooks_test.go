package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/session"
)

// testExe sets c.exe to an executable file, so that the hooks of the tests are not outdated.
func testExe(t *testing.T, c *cli) {
	t.Helper()
	c.exe = filepath.Join(t.TempDir(), "oversire")
	if err := os.WriteFile(c.exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestHooksCommands(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home = t.TempDir()
	testExe(t, c)
	if err := c.hooks(context.Background(), []string{"install", "--harness", "claude"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(c.home, ".claude", "settings.json"))
	want, _ := json.Marshal("'" + c.exe + "' hook claude") // JSON escapes the backslashes of a Windows path
	if err != nil || !strings.Contains(string(b), strings.Trim(string(want), `"`)) {
		t.Fatalf("%v %s", err, b)
	}
	if _, err := os.Stat(filepath.Join(c.home, ".codex")); !os.IsNotExist(err) {
		t.Fatal("codex was touched")
	}
	out.Reset()
	if err := c.hooks(context.Background(), []string{"status", "--json"}); err != nil {
		t.Fatal(err)
	}
	var st []session.HarnessHooks
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || len(st) != 2 || st[0].Hooks != session.HooksInstalled || st[1].Hooks != session.HooksMissing {
		t.Fatalf("%v %s", err, out)
	}
	if err := c.hooks(context.Background(), []string{"remove"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(c.home, ".claude", "settings.json")); string(b) != "{}\n" {
		t.Fatalf("%s", b)
	}
	if err := c.hooks(context.Background(), []string{"install", "--harness", "cursor"}); err == nil {
		t.Fatal("an unknown harness must fail")
	}
	if err := c.hooks(context.Background(), []string{"bogus"}); err == nil {
		t.Fatal("an unknown command must fail")
	}
}

func TestHookCommandSpools(t *testing.T) {
	c, out, _ := testCLI(t, `{"session_id":"s1","hook_event_name":"Stop","cwd":"/tmp"}`)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	data := t.TempDir()
	if err := c.paths.SaveConfig(config.Config{DataDir: data, Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
	if err := c.hook(context.Background(), []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{}\n" {
		t.Fatalf("stdout %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(data, "spool", "hooks.jsonl")); err != nil {
		t.Fatal(err)
	}
}

func TestHooksCIRedirectCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.hooks(context.Background(), args); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run("ci-redirect"); got != "CI redirect: on\n" {
		t.Fatalf("default %q", got)
	}
	run("ci-redirect", "off")
	if got := run("status"); !strings.Contains(got, "CI redirect: off\n") {
		t.Fatalf("status %q", got)
	}
	if got := run("ci-redirect", "on"); got != "CI redirect: on\n" {
		t.Fatalf("on %q", got)
	}
	if err := c.hooks(context.Background(), []string{"ci-redirect", "maybe"}); err == nil {
		t.Fatal("a bad value must fail")
	}
}

func TestHooksVerifyRedirectCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.hooks(context.Background(), args); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run("verify-redirect"); got != "Verify redirect: on\n" {
		t.Fatalf("default %q", got)
	}
	run("ci-redirect", "off")
	if got := run("verify-redirect", "off"); got != "Verify redirect: off\n" {
		t.Fatalf("off %q", got)
	}
	if got := run("status"); !strings.Contains(got, "CI redirect: off\n") || !strings.Contains(got, "Verify redirect: off\n") {
		t.Fatalf("status %q", got)
	}
	run("ci-redirect", "on")
	if got := run("verify-redirect"); got != "Verify redirect: off\n" {
		t.Fatalf("ci-redirect changed the verify switch: %q", got)
	}
	if err := c.hooks(context.Background(), []string{"verify-redirect", "maybe"}); err == nil {
		t.Fatal("a bad value must fail")
	}
}

func TestHookCommandUsesConfig(t *testing.T) {
	payload := `{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"gh run watch 9"},"cwd":"/tmp"}`
	for _, on := range []bool{true, false} {
		c, out, _ := testCLI(t, payload)
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		cfg := config.Config{DataDir: t.TempDir(), Serve: &config.ServeConfig{Port: port}, Hooks: &config.HooksConfig{CIRedirect: &on}}
		if err := c.paths.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		if err := c.hook(context.Background(), []string{"claude"}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), `"permissionDecision":"deny"`); got != on {
			t.Fatalf("ciRedirect %v: stdout %q", on, out.String())
		}
		if !on && out.String() != "{}\n" {
			t.Fatalf("stdout %q", out.String())
		}
	}
	// A config with no hooks key: the default is on. The port is free, so the real daemon gets no call.
	c, out, _ := testCLI(t, payload)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if err := c.paths.SaveConfig(config.Config{DataDir: t.TempDir(), Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
	if err := c.hook(context.Background(), []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "oversire ci wait 9") {
		t.Fatalf("stdout %q", out.String())
	}
}

// deadHooks installs the claude hooks with a binary that is missing.
func deadHooks(t *testing.T, c *cli) {
	t.Helper()
	exe := c.exe
	c.exe = "/gone/oversire"
	if _, err := c.installer().Install("claude"); err != nil {
		t.Fatal(err)
	}
	c.exe = exe
}

func TestHooksStatusShowsDeadBinary(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home = t.TempDir()
	testExe(t, c)
	deadHooks(t, c)
	if err := c.hooks(context.Background(), []string{"status"}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "claude   outdated") || !strings.Contains(s, "The hooks call /gone/oversire, which is missing") {
		t.Fatalf("%s", s)
	}
	out.Reset()
	if err := c.hooks(context.Background(), []string{"status", "--json"}); err != nil {
		t.Fatal(err)
	}
	var st []session.HarnessHooks
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || st[0].Problem != session.HookExeMissing || st[0].Exe != "/gone/oversire" {
		t.Fatalf("%v %s", err, out)
	}
}

func TestHooksStatusAsksTheDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home = t.TempDir()
	testExe(t, c)
	last := time.Now().Add(-40 * time.Minute)
	calls := 0
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/hooks/install" {
			http.NotFound(w, r)
			return
		}
		calls++
		_ = json.NewEncoder(w).Encode([]session.HarnessHooks{{Name: "claude", Hooks: session.HooksInstalled, Problem: session.HookStale, LastCall: &last}})
	}))
	if err := c.hooks(context.Background(), []string{"status"}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 || strings.Contains(out.String(), "Last hook call") {
		t.Fatalf("no serve role, but the daemon got %d calls: %s", calls, out)
	}
	cfg, _, _ := c.paths.LoadConfig()
	cfg.Roles = []string{config.RoleServe}
	if err := c.paths.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := c.hooks(context.Background(), []string{"status"}); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if calls != 1 || !strings.Contains(s, "No claude hook call for 15 min") || !strings.Contains(s, "Last hook call:") || !strings.Contains(s, "ago).") {
		t.Fatalf("%d %s", calls, s)
	}
}

func TestHookCommandOpenCodeUsesConfig(t *testing.T) {
	payload := `{"session_id":"ses_1","hook_event_name":"PreToolUse","tool_name":"shell","tool_input":{"command":"go test ./..."},"cwd":"/tmp"}`
	for _, on := range []bool{true, false} {
		c, out, _ := testCLI(t, payload)
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		cfg := config.Config{DataDir: t.TempDir(), Serve: &config.ServeConfig{Port: port}, Hooks: &config.HooksConfig{VerifyRedirect: &on}}
		if err := c.paths.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		if err := c.hook(context.Background(), []string{"opencode"}); err != nil {
			t.Fatal(err)
		}
		if on && !strings.Contains(out.String(), "oversire verify -- go test ./...") || !on && out.String() != "{}\n" {
			t.Fatalf("verifyRedirect %v: stdout %q", on, out.String())
		}
	}
}

func TestHooksRemoveRecords(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home = t.TempDir()
	testExe(t, c)
	if err := os.MkdirAll(filepath.Join(c.home, ".config", "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(c.home, ".config", "opencode", "plugins", "oversire-hook.js")
	restart := "OpenCode loads the plugin when a session starts. Restart the running sessions.\n"
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.hooks(context.Background(), args); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	removed := func() []string {
		cfg, _, err := c.paths.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		return cfg.HooksRemoved()
	}
	if got := run("install", "--harness", "opencode"); !strings.Contains(got, "opencode installed") || !strings.HasSuffix(got, restart) {
		t.Fatalf("install: %q", got)
	}
	if _, err := os.Stat(plugin); err != nil {
		t.Fatal(err)
	}
	if got := run("install", "--harness", "opencode"); strings.Contains(got, "Restart") {
		t.Fatalf("a second install gave the note: %q", got)
	}
	run("remove", "--harness", "opencode")
	if _, err := os.Stat(plugin); !os.IsNotExist(err) {
		t.Fatalf("the plugin stays: %v", err)
	}
	if got := removed(); len(got) != 1 || got[0] != "opencode" {
		t.Fatalf("removed %v", got)
	}
	status := run("status")
	if !strings.Contains(status, "opencode missing") || !strings.Contains(status, "You removed these hooks. The daemon does not install them again. Run `oversire hooks install --harness opencode` to add them.") {
		t.Fatalf("status: %q", status)
	}
	if got := run("install", "--harness", "opencode"); !strings.HasSuffix(got, restart) {
		t.Fatalf("install: %q", got)
	}
	if got := removed(); len(got) != 0 {
		t.Fatalf("removed %v", got)
	}
}

func TestHookCommandRefusesWrapper(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(repo, ".git"), filepath.Join(repo, "scripts")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	payload := `{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"scripts/test.changed.sh --deps"},"cwd":` +
		strconv.Quote(repo) + `}`
	for _, on := range []bool{true, false} {
		c, out, _ := testCLI(t, payload)
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		data := t.TempDir()
		list := verify.Wrappers{Dirs: map[string]verify.WrapperRepo{filepath.Join(repo, ".git"): {Repo: "o/r", Paths: []string{"scripts/test.changed.sh"}}}}
		if err := config.WriteJSON(verify.WrappersPath(data), list); err != nil {
			t.Fatal(err)
		}
		cfg := config.Config{DataDir: data, Serve: &config.ServeConfig{Port: port}, Hooks: &config.HooksConfig{VerifyRedirect: &on}}
		if err := c.paths.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		if err := c.hook(context.Background(), []string{"claude"}); err != nil {
			t.Fatal(err)
		}
		if on && !strings.Contains(out.String(), "oversire verify -- scripts/test.changed.sh --deps") || !on && out.String() != "{}\n" {
			t.Fatalf("verifyRedirect %v: stdout %q", on, out.String())
		}
	}
}

func TestHooksInstallPrintsScreenConfigWarning(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home = t.TempDir()
	c.errOut = out
	testExe(t, c)
	dir := filepath.Join(c.home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tui.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.hooks(context.Background(), []string{"install", "--harness", "opencode"}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "Warning:") || !strings.Contains(s, "not a JSON object with a plugin list") {
		t.Fatalf("output %q", s)
	}
}
