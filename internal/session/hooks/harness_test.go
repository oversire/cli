package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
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
	if s := c.Status(orig, nil); s.Hooks != session.HooksMissing {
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
	if s := c.Status(got, nil); s.Hooks != session.HooksInstalled {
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
	if s := (Claude{}).Status(old, nil); s.Hooks != session.HooksOutdated {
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
	if s := (Codex{}).Status(codex, read(t, "codex/config.trusted.toml")); s.Hooks != session.HooksInstalled {
		t.Fatalf("codex is still installed and trusted: %s", s.Hooks)
	}
}

func TestClaudeOutdated(t *testing.T) {
	installed := read(t, "claude/settings.installed.json")
	old := bytes.ReplaceAll(installed, []byte("oversire-hook=2;"), []byte("oversire-hook=1;"))
	old = bytes.ReplaceAll(old, []byte("/usr/local/bin/oversire"), []byte("/opt/old/oversire"))
	if s := (Claude{}).Status(old, nil); s.Hooks != session.HooksOutdated {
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
	if s := (Claude{}).Status(got, nil); s.Hooks != session.HooksInstalled {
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

	if s := c.Status(got, nil); s.Hooks != session.HooksUntrusted {
		t.Fatalf("no trust: %s", s.Hooks)
	}
	if s := c.Status(got, read(t, "codex/config.untrusted.toml")); s.Hooks != session.HooksUntrusted {
		t.Fatalf("partial trust: %s", s.Hooks)
	}
	if s := c.Status(got, read(t, "codex/config.trusted.toml")); s.Hooks != session.HooksInstalled {
		t.Fatalf("trusted: %s", s.Hooks)
	}
	if s := c.Status(orig, read(t, "codex/config.trusted.toml")); s.Hooks != session.HooksMissing {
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
	want := session.HarnessHooks{Name: "claude", Hooks: session.HooksOutdated, Problem: session.HookExeMissing, Exe: "/gone/oversire"}
	if st := i.Status(); st[0] != want {
		t.Fatalf("status %+v", st[0])
	}
	fs[path] = read(t, "claude/settings.installed.json")
	if st := i.Status(); st[0] != (session.HarnessHooks{Name: "claude", Hooks: session.HooksInstalled}) {
		t.Fatalf("installed %+v", st[0])
	}
}

func TestInstaller(t *testing.T) {
	fs := memFS{filepath.Join("/h", ".claude", "settings.json"): read(t, "claude/settings.json")}
	i := NewInstaller("/h", testExe).WithFS(fs)
	st := i.Status()
	if len(st) != 2 || st[0] != (session.HarnessHooks{Name: "claude", Hooks: session.HooksMissing}) || st[1].Hooks != session.HooksMissing {
		t.Fatalf("status: %+v", st)
	}
	st, err := i.Install("claude")
	if err != nil {
		t.Fatal(err)
	}
	if st[0].Hooks != session.HooksInstalled || st[1].Hooks != session.HooksMissing {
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
	if i.Status()[1].Hooks != session.HooksUntrusted {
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
	if st := i.Status(); st[0].Hooks != session.HooksOutdated || st[1].Hooks != session.HooksOutdated {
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
	if len(r.got) != 2 {
		t.Fatalf("rows %+v", r.got)
	}
	for _, d := range r.got {
		checkRepaired(t, d)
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

// feeder is a harness that asks and feeds. Claude and OpenCode implement it.
type feeder interface {
	Asks(event string) bool
	Feeds(event string) (feeds, confirms bool)
	Feed(event string, it FeedItem, harnessSession string) session.HookAnswer
}

func TestFeed(t *testing.T) {
	it := FeedItem{Batch: "b7", Text: "Feedback b7"}
	for _, tc := range []struct {
		name, event           string
		h                     feeder
		asks, feeds, confirms bool
		want                  session.HookAnswer
	}{
		{"claude stop", "Stop", Claude{}, true, true, false, session.HookAnswer{Decision: "block", Reason: "Feedback b7"}},
		{"claude prompt", "UserPromptSubmit", Claude{}, true, true, false,
			session.HookAnswer{HookSpecificOutput: &session.HookOutput{HookEventName: "UserPromptSubmit", AdditionalContext: "Feedback b7"}}},
		{"claude other", "Notification", Claude{}, false, false, false, session.HookAnswer{}},
		{"opencode pending", FeedbackPending, OpenCode{}, true, true, true,
			session.HookAnswer{Feedback: &session.FeedbackOrder{Batch: "b7", SessionID: "ses_1", Text: "Feedback b7"}}},
		{"opencode stop", "Stop", OpenCode{}, false, false, false, session.HookAnswer{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.h.Asks(tc.event); got != tc.asks {
				t.Errorf("Asks: %v", got)
			}
			feeds, confirms := tc.h.Feeds(tc.event)
			if feeds != tc.feeds || confirms != tc.confirms {
				t.Errorf("Feeds: %v %v", feeds, confirms)
			}
			if tc.feeds {
				if got := tc.h.Feed(tc.event, it, "ses_1"); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("Feed: %+v", got)
				}
			}
		})
	}
}

type rows struct{ got []event.Draft }

func (r *rows) AddSession(_ context.Context, _ string, d event.Draft) { r.got = append(r.got, d) }

// checkRepaired checks a repair row.
func checkRepaired(t *testing.T, d event.Draft) {
	t.Helper()
	if d.Kind != session.KindHooksRepaired {
		t.Errorf("kind %s is not the repair kind", d.Kind)
	}
	checkRow(t, d)
}

// checkRow checks a row with the entry of its kind in the event catalog.
func checkRow(t *testing.T, d event.Draft) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string            `json:"kind"`
			Private    bool              `json:"private"`
			ActorTypes []event.ActorType `json:"actorTypes"`
			Payload    struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"payload"`
		} `json:"kinds"`
	}
	got := map[string]any{}
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatal(err)
	}
	if len(d.Payload) > 0 {
		if err := json.Unmarshal(d.Payload, &got); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range cat.Kinds {
		if k.Kind != d.Kind {
			continue
		}
		if !slices.Contains(k.ActorTypes, d.ActorType) || k.Private != d.Private {
			t.Errorf("%s: actor type %s, private %v", d.Kind, d.ActorType, d.Private)
		}
		for name := range got {
			if _, ok := k.Payload.Properties[name]; !ok {
				t.Errorf("%s: payload field %q is not in the schema", d.Kind, name)
			}
		}
		for _, name := range k.Payload.Required {
			if _, ok := got[name]; !ok {
				t.Errorf("%s: payload needs %s", d.Kind, name)
			}
		}
		// The limits of event.json.
		if utf8.RuneCountInString(d.Summary) > 200 || len(d.Payload) > 4096 {
			t.Errorf("%s: the summary or the payload is too long", d.Kind)
		}
		return
	}
	t.Errorf("kind %s is not in the catalog", d.Kind)
}
