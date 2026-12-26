package hooks

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/internal/session"
)

func TestScreenConfigAddRemove(t *testing.T) {
	entry := "file:///h/.config/opencode/plugins/oversire-hook-tui/tui.js"
	q := `"` + entry + `"`
	add := []struct{ in, want string }{
		{"", `{"plugin":[` + q + `]}`},
		{"{}", `{"plugin": [` + q + `]}`},
		{`{"theme":"x"}`, `{"plugin": [` + q + `],"theme":"x"}`},
		{`{"plugin": []}`, `{"plugin": [` + q + `]}`},
		{`{"plugin":["a"]}`, `{"plugin":["a",` + q + `]}`},
		{`{"plugin":["a",]}`, `{"plugin":["a",` + q + `]}`},
		{`{"plugin":[[` + q + `, {}]]}`, `{"plugin":[[` + q + `, {}]]}`},
		{`{"plugin":[["other", {}]]}`, `{"plugin":[["other", {}],` + q + `]}`},
	}
	for _, tc := range add {
		got, err := screenConfigAdd([]byte(tc.in), entry)
		if err != nil || string(got) != tc.want {
			t.Errorf("add %q: %q (%v), want %q", tc.in, got, err, tc.want)
		}
	}
	comment := "{\n  // keep this\n  \"plugin\": [\n    \"a\", // first\n  ],\n  \"theme\": \"dark\",\n}\n"
	got, err := screenConfigAdd([]byte(comment), entry)
	if err != nil || !strings.Contains(string(got), q) || !strings.Contains(string(got), "// keep this") ||
		!strings.Contains(string(got), "// first") || !strings.Contains(string(got), `"theme": "dark"`) {
		t.Fatalf("comment add: %q %v", got, err)
	}
	if ok, err := screenConfigHas(got, entry); !ok || err != nil {
		t.Fatalf("added config is not ready: %v %v", ok, err)
	}
	back, err := screenConfigRemove(got, entry)
	if err != nil || !bytes.Contains(back, []byte(`"a"`)) || !bytes.Contains(back, []byte("// keep this")) ||
		!bytes.Contains(back, []byte("// first")) || !bytes.Contains(back, []byte(`"theme": "dark"`)) {
		t.Fatalf("remove after comment add: %q %v", back, err)
	}
	if ok, err := screenConfigHas(back, entry); ok || err != nil {
		t.Fatalf("removed config is not clean: %v %v", ok, err)
	}
	got2, err := screenConfigAdd(got, entry)
	if err != nil || !bytes.Equal(got2, got) {
		t.Fatalf("a second add changed the file: %q %v", got2, err)
	}
	for _, in := range []string{"[]", "[1]", "{", `{"plugin": {}}`, `{"plugin": "x"}`, `{"plugin": [}`} {
		if _, err := screenConfigAdd([]byte(in), entry); !errors.Is(err, ErrBadScreenConfig) {
			t.Errorf("add %q: %v", in, err)
		}
		if _, err := screenConfigRemove([]byte(in), entry); !errors.Is(err, ErrBadScreenConfig) {
			t.Errorf("remove %q: %v", in, err)
		}
	}
	remove := []struct{ in, want string }{
		{`{"plugin":["a",` + q + `,"b"]}`, `{"plugin":["a","b"]}`},
		{`{"plugin":[` + q + `,"a"]}`, `{"plugin":["a"]}`},
		{`{"plugin":["a",` + q + `]}`, `{"plugin":["a"]}`},
		{`{"plugin":[` + q + `]}`, `{"plugin":[]}`},
		{`{"plugin":["a",[` + q + `,{}],"b"]}`, `{"plugin":["a","b"]}`},
		{`{"plugin":["a" /*x*/, ` + q + `]}`, `{"plugin":["a" /*x*/ ]}`},
		{`{"plugin":["a",` + q + `]}`, `{"plugin":["a"]}`},
		{`{"plugin":["a"]}`, `{"plugin":["a"]}`},
		{`{"theme":"x"}`, `{"theme":"x"}`},
	}
	for _, tc := range remove {
		got, err := screenConfigRemove([]byte(tc.in), entry)
		if err != nil || string(got) != tc.want {
			t.Errorf("remove %q: %q (%v), want %q", tc.in, got, err, tc.want)
		}
	}
	if ok, err := screenConfigHas([]byte(`{"plugin":["a"]}`), entry); ok || err != nil {
		t.Fatalf("has: %v %v", ok, err)
	}
	if ok, err := screenConfigHas(nil, entry); ok || err != nil {
		t.Fatalf("has nil: %v %v", ok, err)
	}
}

func TestOpenCodeCompanions(t *testing.T) {
	home := "/h"
	comps := (OpenCode{}).Companions(home)
	if len(comps) != 2 {
		t.Fatalf("companions %d", len(comps))
	}
	tui := comps[0]
	if want := filepath.Join("/h", ".config", "opencode", "plugins", "oversire-hook-tui", "tui.js"); tui.Path != want {
		t.Fatalf("tui path %q", tui.Path)
	}
	got, err := tui.Install(nil, testExe)
	if err != nil {
		t.Fatal(err)
	}
	if want := openCodeTUIPlugin.render(testExe, pluginTimeout, pluginTick); !bytes.Equal(got, want) {
		t.Fatal("the tui plugin is not rendered from the template")
	}
	if ready, err := tui.State(got, testExe); err != nil || !ready {
		t.Fatalf("state %v %v", ready, err)
	}
	if ready, _ := tui.State(nil, testExe); ready {
		t.Fatal("a missing tui plugin is ready")
	}
	if back, err := tui.Remove(got); err != nil || back != nil {
		t.Fatalf("remove %q %v", back, err)
	}
	entry := "file:///h/.config/opencode/plugins/oversire-hook-tui/tui.js"
	cfg := comps[1]
	if want := filepath.Join("/h", ".config", "opencode", "tui.json"); cfg.Path != want {
		t.Fatalf("screen config path %q", cfg.Path)
	}
	cur, err := cfg.Install([]byte("{}"), testExe)
	if err != nil || string(cur) != `{"plugin": ["`+entry+`"]}` {
		t.Fatalf("screen install %q %v", cur, err)
	}
	if ready, err := cfg.State(cur, testExe); err != nil || !ready {
		t.Fatalf("screen state %v %v", ready, err)
	}
	back, err := cfg.Remove(cur)
	if err != nil || string(back) != `{"plugin": []}` {
		t.Fatalf("screen remove %q %v", back, err)
	}

	dir := t.TempDir()
	jsonc := filepath.Join(dir, ".config", "opencode", "tui.jsonc")
	if err := os.MkdirAll(filepath.Dir(jsonc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonc, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := (OpenCode{}).Companions(dir)[1].Path; !strings.HasSuffix(got, filepath.Join(".config", "opencode", "tui.jsonc")) {
		t.Fatalf("jsonc path %q", got)
	}
}

func TestInstallerOpenCodeCompanions(t *testing.T) {
	openCodeDir := filepath.Join("/h", ".config", "opencode", "x")
	tuiPath := filepath.Join("/h", ".config", "opencode", "plugins", "oversire-hook-tui", "tui.js")
	screenPath := filepath.Join("/h", ".config", "opencode", "tui.json")
	entry := "file:///h/.config/opencode/plugins/oversire-hook-tui/tui.js"
	fs := memFS{claudeFile: read(t, "claude/settings.installed.json"), openCodeDir: []byte("{}")}
	i := NewInstaller("/h", testExe).WithFS(fs)
	if _, err := i.Install("opencode"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs[tuiPath]; !ok {
		t.Fatal("the screen plugin was not written")
	}
	if got := string(fs[screenPath]); got != `{"plugin":["`+entry+`"]}` {
		t.Fatalf("screen config %q", got)
	}
	if len(i.Warnings()) != 0 {
		t.Fatalf("warnings %v", i.Warnings())
	}
	for _, s := range i.Status() {
		if s.Name == "opencode" && s.Hooks != session.HooksInstalled {
			t.Fatalf("status %+v", s)
		}
	}
	delete(fs, tuiPath)
	for _, s := range i.Status() {
		if s.Name == "opencode" && s.Hooks != session.HooksOutdated {
			t.Fatalf("missing companion status %+v", s)
		}
	}
	done, err := i.RefreshOutdated()
	if err != nil || !slices.Contains(done, Repair{"opencode", "outdated", ""}) {
		t.Fatalf("refresh %v %v", done, err)
	}
	if _, ok := fs[tuiPath]; !ok {
		t.Fatal("the screen plugin was not written again")
	}
	if err := i.Remove("opencode"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs[tuiPath]; ok {
		t.Fatal("remove kept the screen plugin")
	}
	if got := string(fs[screenPath]); got != `{"plugin":[]}` {
		t.Fatalf("screen config after remove %q", got)
	}

	bad := memFS{openCodeDir: []byte("{}"), screenPath: []byte("[]")}
	j := NewInstaller("/h", testExe).WithFS(bad)
	if _, err := j.Install("opencode"); err != nil {
		t.Fatalf("a bad screen config failed the install: %v", err)
	}
	if got := string(bad[screenPath]); got != "[]" {
		t.Fatalf("a bad screen config was changed: %q", got)
	}
	if w := j.Warnings(); len(w) != 1 || !strings.Contains(w[0], ErrBadScreenConfig.Error()) || !strings.Contains(w[0], screenPath) {
		t.Fatalf("warnings %v", w)
	}
	if err := j.Remove("opencode"); err != nil {
		t.Fatalf("a bad screen config failed the remove: %v", err)
	}
	if w := j.Warnings(); len(w) != 1 || !strings.Contains(w[0], ErrBadScreenConfig.Error()) {
		t.Fatalf("remove warnings %v", w)
	}

	stfs := memFS{claudeFile: read(t, "claude/settings.installed.json"), openCodeDir: []byte("{}"), screenPath: []byte("[]")}
	k := NewInstaller("/h", testExe).WithFS(stfs)
	if _, err := k.Install("opencode"); err != nil {
		t.Fatal(err)
	}
	for _, s := range k.Status() {
		if s.Name == "opencode" && s.Hooks != session.HooksInstalled {
			t.Fatalf("state error changed the status: %+v", s)
		}
	}
	if w := k.Warnings(); len(w) != 1 || !strings.Contains(w[0], ErrBadScreenConfig.Error()) {
		t.Fatalf("status warnings %v", w)
	}

	home := t.TempDir()
	jsoncPath := filepath.Join(home, ".config", "opencode", "tui.jsonc")
	if err := os.MkdirAll(filepath.Dir(jsoncPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsoncPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	jsoncFS := memFS{jsoncPath: []byte("{}")}
	j2 := NewInstaller(home, testExe).WithFS(jsoncFS)
	if _, err := j2.Install("opencode"); err != nil {
		t.Fatal(err)
	}
	if got := string(jsoncFS[jsoncPath]); !strings.Contains(got, "file://"+filepath.ToSlash(filepath.Join(home, ".config", "opencode", "plugins", "oversire-hook-tui", "tui.js"))) {
		t.Fatalf("tui.jsonc was not edited: %q", got)
	}
	if _, ok := jsoncFS[filepath.Join(home, ".config", "opencode", "tui.json")]; ok {
		t.Fatal("tui.jsonc exists, but tui.json was written")
	}
}

// The daemon calls Status from many goroutines. Run it with -race.
func TestInstallerParallelStatus(t *testing.T) {
	screenPath := filepath.Join("/h", ".config", "opencode", "tui.json")
	fs := memFS{filepath.Join("/h", ".config", "opencode", "x"): []byte("{}")}
	i := NewInstaller("/h", testExe).WithFS(fs)
	if _, err := i.Install("opencode"); err != nil {
		t.Fatal(err)
	}
	fs[screenPath] = []byte("[]")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			i.Status()
			i.Warnings()
		})
	}
	wg.Wait()
	i.Status()
	if w := i.Warnings(); len(w) != 1 {
		t.Fatalf("warnings %v", w)
	}
}
