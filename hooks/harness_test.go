package hooks

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

var update = flag.Bool("update", false, "write the golden files")

const testExe = "/usr/local/bin/oversire"

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func golden(t *testing.T, path string, got []byte) {
	t.Helper()
	full := filepath.Join("testdata", path)
	if *update {
		if err := os.WriteFile(full, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs:\n%s", path, got)
	}
}

func TestCommand(t *testing.T) {
	want := `: oversire-hook=2; if [ -x '/usr/local/bin/oversire' ]; then '/usr/local/bin/oversire' hook claude; else cat >/dev/null; fi`
	if got := Command(testExe, "claude"); got != want {
		t.Fatalf("got %s", got)
	}
	if got := Command("/Users/o'neil/bin/oversire", "codex"); !strings.Contains(got, `'/Users/o'\''neil/bin/oversire'`) {
		t.Fatalf("quote: %s", got)
	}
}

func TestClaudeInstallRemove(t *testing.T) {
	orig := read(t, "claude/settings.json")
	c := Claude{}
	if s := c.Status(orig, nil); s.Hooks != wire.HooksMissing {
		t.Fatalf("status before: %s", s.Hooks)
	}
	got, err := c.Install(orig, testExe)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "claude/settings.installed.json", got)
	again, err := c.Install(got, testExe)
	if err != nil || !bytes.Equal(again, got) {
		t.Fatalf("second install changed the file: %v", err)
	}
	if s := c.Status(got, nil); s.Hooks != wire.HooksInstalled {
		t.Fatalf("status: %s", s.Hooks)
	}
	back, err := c.Remove(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back, orig) {
		t.Fatalf("remove did not give the original bytes:\n%s", back)
	}
}

// TestClaudeTableHooksAllTools: the PreToolUse hook of Claude has no matcher, so the pace gate sees each tool.
func TestClaudeTableHooksAllTools(t *testing.T) {
	if e, ok := claudeTable.wants("PreToolUse"); !ok || e.Matcher != "" {
		t.Fatalf("PreToolUse event %+v", e)
	}
	var cfg struct {
		Hooks map[string][]map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(read(t, "claude/settings.installed.json"), &cfg); err != nil {
		t.Fatal(err)
	}
	ours := 0
	for _, g := range cfg.Hooks["PreToolUse"] {
		if strings.Contains(string(g["hooks"]), "oversire-hook") {
			ours++
			if _, has := g["matcher"]; has {
				t.Fatalf("our PreToolUse group has a matcher: %s", g["matcher"])
			}
		}
	}
	if ours != 1 {
		t.Fatalf("%d groups of ours in PreToolUse", ours)
	}
}

// TestTableStateOutdatedOnMatcher: a matcher that differs from the table makes the hooks outdated, with no new Version.
// So the daemon repairs the Claude hooks and Codex keeps its trust.
func TestTableStateOutdatedOnMatcher(t *testing.T) {
	installed := read(t, "claude/settings.installed.json")
	old := bytes.Replace(installed, []byte("\"timeout\": 5\n          }\n        ]\n      }\n    ],\n    \"PostToolUse\""),
		[]byte("\"timeout\": 5\n          }\n        ],\n        \"matcher\": \"AskUserQuestion|ExitPlanMode|Bash\"\n      }\n    ],\n    \"PostToolUse\""), 1)
	if bytes.Equal(old, installed) {
		t.Fatal("the fixture changed: the matcher was not added back")
	}
	if s := (Claude{}).Status(old, nil); s.Hooks != wire.HooksOutdated {
		t.Fatalf("the old matcher: %s", s.Hooks)
	}
	if got, err := (Claude{}).Install(old, testExe); err != nil || !bytes.Equal(got, installed) {
		t.Fatalf("the repair changed the hooks: %v\n%s", err, got)
	}
	codex := read(t, "codex/hooks.installed.json")
	p, err := codexTable.places(codex)
	if err != nil {
		t.Fatal(err)
	}
	if installed, outdated := codexTable.state(p); !installed || outdated || p["PreToolUse"].version != 2 || p["PreToolUse"].matcher != "request_user_input|Bash" {
		t.Fatalf("codex %v %v %+v", installed, outdated, p["PreToolUse"])
	}
	if s := (Codex{}).Status(codex, read(t, "codex/config.trusted.toml")); s.Hooks != wire.HooksInstalled {
		t.Fatalf("codex is still installed and trusted: %s", s.Hooks)
	}
}

func TestClaudeOutdated(t *testing.T) {
	installed := read(t, "claude/settings.installed.json")
	old := bytes.ReplaceAll(installed, []byte("oversire-hook=2;"), []byte("oversire-hook=1;"))
	old = bytes.ReplaceAll(old, []byte("/usr/local/bin/oversire"), []byte("/opt/old/oversire"))
	if s := (Claude{}).Status(old, nil); s.Hooks != wire.HooksOutdated {
		t.Fatalf("status: %s", s.Hooks)
	}
	got, err := Claude{}.Install(old, testExe)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, installed) {
		t.Fatalf("the outdated entries were not replaced:\n%s", got)
	}
}

func TestClaudeEmptyConfig(t *testing.T) {
	got, err := Claude{}.Install(nil, testExe)
	if err != nil {
		t.Fatal(err)
	}
	if s := (Claude{}).Status(got, nil); s.Hooks != wire.HooksInstalled {
		t.Fatalf("status: %s", s.Hooks)
	}
	back, err := Claude{}.Remove(got)
	if err != nil || string(back) != "{}\n" {
		t.Fatalf("remove: %q %v", back, err)
	}
}

func TestCodexInstallRemove(t *testing.T) {
	orig := read(t, "codex/hooks.json")
	c := Codex{}
	got, err := c.Install(orig, testExe)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "codex/hooks.installed.json", got)
	if again, _ := c.Install(got, testExe); !bytes.Equal(again, got) {
		t.Fatal("second install changed the file")
	}
	back, err := c.Remove(got)
	if err != nil || !bytes.Equal(back, orig) {
		t.Fatalf("remove: %v\n%s", err, back)
	}

	if s := c.Status(got, nil); s.Hooks != wire.HooksUntrusted {
		t.Fatalf("no trust: %s", s.Hooks)
	}
	if s := c.Status(got, read(t, "codex/config.untrusted.toml")); s.Hooks != wire.HooksUntrusted {
		t.Fatalf("partial trust: %s", s.Hooks)
	}
	if s := c.Status(got, read(t, "codex/config.trusted.toml")); s.Hooks != wire.HooksInstalled {
		t.Fatalf("trusted: %s", s.Hooks)
	}
	if s := c.Status(orig, read(t, "codex/config.trusted.toml")); s.Hooks != wire.HooksMissing {
		t.Fatalf("not installed: %s", s.Hooks)
	}
}

func TestSnake(t *testing.T) {
	for in, want := range map[string]string{"PreToolUse": "pre_tool_use", "Stop": "stop", "SessionStart": "session_start"} {
		if got := snake(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

type memFS map[string][]byte

func (m memFS) ReadFile(p string) ([]byte, error) {
	b, ok := m[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}

func (m memFS) WriteFile(p string, b []byte) error {
	m[p] = b
	return nil
}

func (m memFS) Remove(p string) error {
	delete(m, p)
	return nil
}

func (m memFS) IsDir(p string) bool {
	for k := range m {
		if strings.HasPrefix(k, p+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// Executable is false only under /gone/.
func (memFS) Executable(p string) bool { return !strings.HasPrefix(p, "/gone/") }

func TestCommandExe(t *testing.T) {
	for _, exe := range []string{testExe, "/Users/o'neil/bin/over sire", "/x/'"} {
		if got, ok := commandExe(Command(exe, "claude")); !ok || got != exe {
			t.Errorf("%q: %q %v", exe, got, ok)
		}
	}
	for _, cmd := range []string{"/usr/local/bin/other hook", ": oversire-hook=1; /usr/local/bin/oversire hook claude", ": oversire-hook=2; if [ -x '/x ]; then"} {
		if got, ok := commandExe(cmd); ok {
			t.Errorf("%q gave %q", cmd, got)
		}
	}
}

func TestStatusExeMissing(t *testing.T) {
	path := filepath.Join("/h", ".claude", "settings.json")
	fs := memFS{path: bytes.ReplaceAll(read(t, "claude/settings.installed.json"), []byte(testExe), []byte("/gone/oversire"))}
	i := NewInstaller("/h", testExe).WithFS(fs)
	want := wire.HarnessHooks{Name: "claude", Hooks: wire.HooksOutdated, Problem: wire.HookExeMissing, Exe: "/gone/oversire"}
	if st := i.Status(); st[0] != want {
		t.Fatalf("status %+v", st[0])
	}
	fs[path] = read(t, "claude/settings.installed.json")
	if st := i.Status(); st[0] != (wire.HarnessHooks{Name: "claude", Hooks: wire.HooksInstalled}) {
		t.Fatalf("installed %+v", st[0])
	}
}

func TestInstaller(t *testing.T) {
	fs := memFS{filepath.Join("/h", ".claude", "settings.json"): read(t, "claude/settings.json")}
	i := NewInstaller("/h", testExe).WithFS(fs)
	st := i.Status()
	if len(st) != 2 || st[0] != (wire.HarnessHooks{Name: "claude", Hooks: wire.HooksMissing}) || st[1].Hooks != wire.HooksMissing {
		t.Fatalf("status: %+v", st)
	}
	st, err := i.Install("claude")
	if err != nil {
		t.Fatal(err)
	}
	if st[0].Hooks != wire.HooksInstalled || st[1].Hooks != wire.HooksMissing {
		t.Fatalf("after install: %+v", st)
	}
	if _, ok := fs[filepath.Join("/h", ".codex", "hooks.json")]; ok {
		t.Fatal("codex was written")
	}
	if _, err := i.Install("cursor"); err == nil {
		t.Fatal("an unknown harness must fail")
	}
	if _, err := i.Install(); err != nil {
		t.Fatal(err)
	}
	if i.Status()[1].Hooks != wire.HooksUntrusted {
		t.Fatalf("codex: %+v", i.Status())
	}
	if _, ok := fs[filepath.Join("/h", ".codex", "config.toml")]; ok {
		t.Fatal("the installer wrote the Codex trust")
	}
	if err := i.Remove(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fs[filepath.Join("/h", ".claude", "settings.json")], read(t, "claude/settings.json")) {
		t.Fatal("remove did not restore the claude config")
	}
	if string(fs[filepath.Join("/h", ".codex", "hooks.json")]) != "{}\n" {
		t.Fatalf("codex: %s", fs[filepath.Join("/h", ".codex", "hooks.json")])
	}
}

func TestRefreshOutdated(t *testing.T) {
	claudePath, codexPath := filepath.Join("/h", ".claude", "settings.json"), filepath.Join("/h", ".codex", "hooks.json")
	old := func(b []byte) []byte {
		return bytes.ReplaceAll(b, []byte("oversire-hook=2;"), []byte("oversire-hook=1;"))
	}
	// The installed fixtures use /usr/local/bin/oversire.
	fs := memFS{claudePath: old(read(t, "claude/settings.installed.json")), codexPath: old(read(t, "codex/hooks.installed.json"))}
	i := NewInstaller("/h", testExe).WithFS(fs)
	if st := i.Status(); st[0].Hooks != wire.HooksOutdated || st[1].Hooks != wire.HooksOutdated {
		t.Fatalf("before: %+v", st)
	}
	r := &rows{}
	i.WithEvents(r)
	done, err := i.RefreshOutdated()
	if err != nil || len(done) != 1 || done[0] != (Repair{"claude", "outdated", ""}) {
		t.Fatalf("done %v %v", done, err)
	}
	if !bytes.Equal(fs[claudePath], read(t, "claude/settings.installed.json")) {
		t.Fatal("claude was not installed again")
	}
	if !bytes.Equal(fs[codexPath], old(read(t, "codex/hooks.installed.json"))) {
		t.Fatal("codex was changed")
	}
	if done, err := i.RefreshOutdated(); err != nil || len(done) != 0 {
		t.Fatalf("second run %v %v", done, err)
	}

	fs[claudePath] = bytes.ReplaceAll(read(t, "claude/settings.installed.json"), []byte(testExe), []byte("/gone/oversire"))
	done, err = i.RefreshOutdated()
	if err != nil || len(done) != 1 || done[0] != (Repair{"claude", "exe-missing", "/gone/oversire"}) {
		t.Fatalf("dead binary: %v %v", done, err)
	}
	if !bytes.Equal(fs[claudePath], read(t, "claude/settings.installed.json")) {
		t.Fatal("claude does not call the binary again")
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.got) != 2 {
		t.Fatalf("rows %+v", r.got)
	}
	for _, d := range r.got {
		d.Actor = "oversire" // the capture writer sets it
		if d.Kind != wire.KindHooksRepaired || len(cat.Problems(d)) > 0 {
			t.Errorf("%+v: %v", d, cat.Problems(d))
		}
	}
	if !strings.Contains(r.got[1].Summary, "the binary was missing") || !strings.Contains(string(r.got[1].Payload), `"reason":"exe-missing"`) {
		t.Errorf("row %+v %s", r.got[1], r.got[1].Payload)
	}
}

func TestAdoptRepointsTheOldBinary(t *testing.T) {
	claudePath, codexPath := filepath.Join("/h", ".claude", "settings.json"), filepath.Join("/h", ".codex", "hooks.json")
	from := func(b []byte, exe string) []byte { return bytes.ReplaceAll(b, []byte(testExe), []byte(exe)) }
	oldClaude, oldCodex := from(read(t, "claude/settings.installed.json"), "/old/oversire"), from(read(t, "codex/hooks.installed.json"), "/old/oversire")
	fs := memFS{claudePath: oldClaude, codexPath: oldCodex}
	r := &rows{}
	i := NewInstaller("/h", testExe).WithFS(fs).WithEvents(r)
	done, err := i.Adopt("/old/oversire")
	if err != nil || len(done) != 1 || done[0] != (Repair{"claude", "moved", "/old/oversire"}) {
		t.Fatalf("done %v %v", done, err)
	}
	if !bytes.Equal(fs[claudePath], read(t, "claude/settings.installed.json")) {
		t.Fatal("claude does not call the new binary")
	}
	if !bytes.Equal(fs[codexPath], oldCodex) {
		t.Fatal("codex was changed")
	}
	if len(r.got) != 0 {
		t.Fatalf("rows %+v", r.got)
	}

	other := from(read(t, "claude/settings.installed.json"), "/other/oversire")
	fs[claudePath] = other
	if done, err := i.Adopt("/old/oversire"); err != nil || len(done) != 0 || !bytes.Equal(fs[claudePath], other) {
		t.Fatalf("hooks of another binary: %v %v", done, err)
	}
}

func TestOSFSExecutable(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "exe")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var fs OSFS
	if !fs.Executable(exe) {
		t.Error("a file with an x bit must be executable")
	}
	if got := fs.Executable(plain); got != (runtime.GOOS == "windows") {
		t.Errorf("a file with no x bit gave %v on %s", got, runtime.GOOS)
	}
	if fs.Executable(dir) || fs.Executable(filepath.Join(dir, "gone")) {
		t.Error("a folder or a missing path must not be executable")
	}
}
