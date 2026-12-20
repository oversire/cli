package hooks

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

var (
	openCodeFile = filepath.Join("/h", ".config", "opencode", "plugins", "oversire-hook.js")
	claudeFile   = filepath.Join("/h", ".claude", "settings.json")
)

func TestOpenCodeInstallRemove(t *testing.T) {
	o := OpenCode{}
	got, err := o.Install(nil, testExe)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "opencode/oversire-hook.js", got)
	if s := o.Status(got, nil); s.Name != "opencode" || s.Hooks != wire.HooksInstalled {
		t.Fatalf("status %+v", s)
	}
	if s := o.Status(nil, nil); s.Hooks != wire.HooksMissing {
		t.Fatalf("status of no file: %+v", s)
	}
	if exes := o.Exes(got); !slices.Equal(exes, []string{testExe}) {
		t.Fatalf("exes %v", exes)
	}
	again, err := o.Install(got, testExe)
	if err != nil || !bytes.Equal(again, got) {
		t.Fatalf("second install: %v", err)
	}
	if back, err := o.Remove(got); err != nil || back != nil {
		t.Fatalf("remove: %q %v", back, err)
	}
	if o.ConfigPath("/h") != openCodeFile || o.AgentDir("/h") != filepath.Join("/h", ".config", "opencode") {
		t.Fatalf("paths %s %s", o.ConfigPath("/h"), o.AgentDir("/h"))
	}
}

func TestOpenCodeForeignFile(t *testing.T) {
	foreign := []byte("export default {}\n")
	if _, err := (OpenCode{}).Install(foreign, testExe); !errors.Is(err, ErrForeignFile) {
		t.Fatalf("install: %v", err)
	}
	back, err := OpenCode{}.Remove(foreign)
	if err != nil || !bytes.Equal(back, foreign) {
		t.Fatalf("remove: %q %v", back, err)
	}
	if s := (OpenCode{}).Status(foreign, nil); s.Hooks != wire.HooksMissing {
		t.Fatalf("status %+v", s)
	}
	fs := memFS{openCodeFile: foreign}
	if _, err := NewInstaller("/h", testExe).WithFS(fs).Install("opencode"); !errors.Is(err, ErrForeignFile) {
		t.Fatalf("named install: %v", err)
	}
	if _, err := NewInstaller("/h", testExe).WithFS(fs).Install(); err != nil || !bytes.Equal(fs[openCodeFile], foreign) {
		t.Fatalf("install all: %v", err)
	}
}

func TestPluginExeQuotes(t *testing.T) {
	for _, exe := range []string{"/Users/o'neil/bin/over sire", `C:\x\"y`, testExe} {
		src := openCodePlugin.render(exe, pluginTimeout, pluginTick)
		if got, ok := pluginExe(src); !ok || got != exe {
			t.Errorf("%q: %q %v", exe, got, ok)
		}
		if !bytes.HasPrefix(src, []byte(pluginMarker)) {
			t.Errorf("%q: no marker", exe)
		}
	}
	if _, ok := pluginExe([]byte("const OTHER = 1;\n")); ok {
		t.Error("a file with no exe line gave an exe")
	}
}

func TestOpenCodeOutdated(t *testing.T) {
	cur, _ := OpenCode{}.Install(nil, testExe)
	old := append(slices.Clone(cur), "// edited\n"...)
	if s := (OpenCode{}).Status(old, nil); s.Hooks != wire.HooksOutdated {
		t.Fatalf("status %+v", s)
	}
	fs := memFS{openCodeFile: old, claudeFile: read(t, "claude/settings.installed.json")}
	i := NewInstaller("/h", testExe).WithFS(fs)
	done, err := i.RefreshOutdated()
	if err != nil || len(done) != 1 || done[0] != (Repair{"opencode", "outdated", ""}) {
		t.Fatalf("done %v %v", done, err)
	}
	if !bytes.Equal(fs[openCodeFile], cur) {
		t.Fatal("the plugin was not written again")
	}
}

func TestOpenCodeExeMissing(t *testing.T) {
	gone, _ := OpenCode{}.Install(nil, "/gone/oversire")
	fs := memFS{openCodeFile: gone}
	i := NewInstaller("/h", testExe).WithFS(fs)
	var st wire.HarnessHooks
	for _, s := range i.Status() {
		if s.Name == "opencode" {
			st = s
		}
	}
	if want := (wire.HarnessHooks{Name: "opencode", Hooks: wire.HooksOutdated, Problem: wire.HookExeMissing, Exe: "/gone/oversire"}); st != want {
		t.Fatalf("status %+v", st)
	}
	done, err := i.RefreshOutdated()
	if err != nil || len(done) != 1 || done[0] != (Repair{"opencode", "exe-missing", "/gone/oversire"}) {
		t.Fatalf("done %v %v", done, err)
	}
	if exe, _ := pluginExe(fs[openCodeFile]); exe != testExe {
		t.Fatalf("exe %q", exe)
	}
}

func TestRefreshAddsOpenCode(t *testing.T) {
	fs := memFS{claudeFile: read(t, "claude/settings.installed.json"), filepath.Join("/h", ".config", "opencode", "x"): []byte("{}")}
	r := &rows{}
	i := NewInstaller("/h", testExe).WithFS(fs).WithEvents(r)
	done, err := i.RefreshOutdated()
	if err != nil || len(done) != 1 || done[0] != (Repair{"opencode", "added", ""}) {
		t.Fatalf("done %v %v", done, err)
	}
	want, _ := OpenCode{}.Install(nil, testExe)
	if !bytes.Equal(fs[openCodeFile], want) {
		t.Fatal("the plugin was not written")
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.got) != 1 {
		t.Fatalf("rows %+v", r.got)
	}
	d := r.got[0]
	d.Actor = "oversire"
	if d.Kind != wire.KindHooksRepaired || len(cat.Problems(d)) > 0 || !strings.Contains(string(d.Payload), `"reason":"added"`) ||
		!strings.Contains(d.Summary, "Installed the opencode hooks:") {
		t.Fatalf("%+v: %v", d, cat.Problems(d))
	}
	if done, err := i.RefreshOutdated(); err != nil || len(done) != 0 {
		t.Fatalf("second run %v %v", done, err)
	}
}

func TestRefreshAddsNothingWithoutConsent(t *testing.T) {
	fs := memFS{filepath.Join("/h", ".config", "opencode", "x"): []byte("{}"), claudeFile: read(t, "claude/settings.json")}
	i := NewInstaller("/h", testExe).WithFS(fs)
	if done, err := i.RefreshOutdated(); err != nil || len(done) != 0 {
		t.Fatalf("%v %v", done, err)
	}
	if _, ok := fs[openCodeFile]; ok {
		t.Fatal("the plugin was written")
	}
}

func TestRefreshAddsNothingWithoutAgent(t *testing.T) {
	fs := memFS{claudeFile: read(t, "claude/settings.installed.json")}
	i := NewInstaller("/h", testExe).WithFS(fs)
	if done, err := i.RefreshOutdated(); err != nil || len(done) != 0 {
		t.Fatalf("%v %v", done, err)
	}
	if _, ok := fs[openCodeFile]; ok {
		t.Fatal("the plugin was written")
	}
	for _, s := range i.Status() {
		if s.Name == "opencode" {
			t.Fatalf("status has %+v", s)
		}
	}
}

type removedStore map[string]bool

func (r removedStore) Removed() ([]string, error) {
	var out []string
	for n, on := range r {
		if on {
			out = append(out, n)
		}
	}
	return out, nil
}

func (r removedStore) SetRemoved(h string, removed bool) error {
	r[h] = removed
	return nil
}

func TestRemovedHarnessStaysRemoved(t *testing.T) {
	fs := memFS{claudeFile: read(t, "claude/settings.installed.json"), filepath.Join("/h", ".config", "opencode", "x"): []byte("{}")}
	store := removedStore{}
	i := NewInstaller("/h", testExe).WithFS(fs).WithRemoved(store)
	if _, err := i.RefreshOutdated(); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs[openCodeFile]; !ok {
		t.Fatal("the plugin was not added")
	}
	if err := i.Remove("opencode"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs[openCodeFile]; ok || !store["opencode"] {
		t.Fatalf("remove: %v %v", fs, store)
	}
	if done, err := i.RefreshOutdated(); err != nil || len(done) != 0 {
		t.Fatalf("refresh %v %v", done, err)
	}
	var st wire.HarnessHooks
	for _, s := range i.Status() {
		if s.Name == "opencode" {
			st = s
		}
	}
	if want := (wire.HarnessHooks{Name: "opencode", Hooks: wire.HooksMissing, Problem: wire.HookRemoved}); st != want {
		t.Fatalf("status %+v", st)
	}
	if _, err := i.Install("opencode"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs[openCodeFile]; !ok || store["opencode"] {
		t.Fatalf("install: %v", store)
	}
}

func TestOpenCodeNormalize(t *testing.T) {
	norm := func(in string) string { return string(OpenCode{}.Normalize([]byte(in))) }
	if got := norm(`{"tool_name":"shell","tool_input":{"command":"ls"}}`); !strings.Contains(got, `"tool_name":"Bash"`) || !strings.Contains(got, `"command":"ls"`) {
		t.Fatalf("shell: %s", got)
	}
	got := norm(`{"tool_name":"edit","tool_input":{"path":"/a/b.go","oldString":"x"}}`)
	p := readPayload([]byte(got))
	if p.ToolName != "Edit" || !strings.Contains(string(p.ToolInput), `"file_path":"/a/b.go"`) || !strings.Contains(string(p.ToolInput), `"path":"/a/b.go"`) {
		t.Fatalf("edit: %s", got)
	}
	if p := readPayload([]byte(norm(`{"tool_name":"write","tool_input":{"file_path":"/c","path":"/d"}}`))); p.ToolName != "Write" || !strings.Contains(string(p.ToolInput), `"file_path":"/c"`) {
		t.Fatalf("write: %+v", p)
	}
	if got := norm(`{"tool_name":"question","tool_input":{}}`); !strings.Contains(got, `"question"`) {
		t.Fatalf("question: %s", got)
	}
	for _, in := range []string{`{`, `{"hook_event_name":"Stop"}`, `[]`} {
		if got := norm(in); got != in {
			t.Errorf("%q changed to %q", in, got)
		}
	}
}
