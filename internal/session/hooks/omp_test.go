package hooks

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/session"
)

var ompFile = filepath.Join("/h", ".omp", "agent", "extensions", "oversire-hook.ts")

func TestOMPInstallRemove(t *testing.T) {
	o := OMP{}
	got, err := o.Install(nil, testExe)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "omp/oversire-hook.ts", got)
	if s := o.Status(got, nil); s.Name != "omp" || s.Hooks != session.HooksInstalled {
		t.Fatalf("status %+v", s)
	}
	if s := o.Status(nil, nil); s.Hooks != session.HooksMissing {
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
	if o.ConfigPath("/h") != ompFile || o.AgentDir("/h") != filepath.Join("/h", ".omp", "agent") {
		t.Fatalf("paths %s %s", o.ConfigPath("/h"), o.AgentDir("/h"))
	}
	if h, ok := Lookup("omp"); !ok || h.Name() != "omp" {
		t.Fatal("omp is not in the harness list")
	}
}

func TestOMPForeignFile(t *testing.T) {
	foreign := []byte("export default function () {}\n")
	if _, err := (OMP{}).Install(foreign, testExe); !errors.Is(err, ErrForeignFile) {
		t.Fatalf("install: %v", err)
	}
	back, err := OMP{}.Remove(foreign)
	if err != nil || !bytes.Equal(back, foreign) {
		t.Fatalf("remove: %q %v", back, err)
	}
	if s := (OMP{}).Status(foreign, nil); s.Hooks != session.HooksMissing {
		t.Fatalf("status %+v", s)
	}
}

func TestRefreshAddsOMP(t *testing.T) {
	fs := memFS{claudeFile: read(t, "claude/settings.installed.json"), filepath.Join("/h", ".omp", "agent", "x"): []byte("{}")}
	i := NewInstaller("/h", testExe).WithFS(fs)
	done, err := i.RefreshOutdated()
	if err != nil || len(done) != 1 || done[0] != (Repair{"omp", "added", ""}) {
		t.Fatalf("done %v %v", done, err)
	}
	want, _ := OMP{}.Install(nil, testExe)
	if !bytes.Equal(fs[ompFile], want) {
		t.Fatal("the extension was not written")
	}
	if done, err := i.RefreshOutdated(); err != nil || len(done) != 0 {
		t.Fatalf("second run %v %v", done, err)
	}
}

func TestRemovedOMPStaysRemoved(t *testing.T) {
	fs := memFS{claudeFile: read(t, "claude/settings.installed.json"), filepath.Join("/h", ".omp", "agent", "x"): []byte("{}")}
	store := removedStore{}
	i := NewInstaller("/h", testExe).WithFS(fs).WithRemoved(store)
	if _, err := i.RefreshOutdated(); err != nil {
		t.Fatal(err)
	}
	if err := i.Remove("omp"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs[ompFile]; ok || !store["omp"] {
		t.Fatalf("remove: %v %v", fs, store)
	}
	if done, err := i.RefreshOutdated(); err != nil || len(done) != 0 {
		t.Fatalf("refresh %v %v", done, err)
	}
	if _, ok := fs[ompFile]; ok {
		t.Fatal("the extension came back")
	}
}

func TestOMPNormalize(t *testing.T) {
	got := string(OMP{}.Normalize([]byte(`{"tool_name":"bash","tool_input":{"command":"ls"}}`)))
	if !strings.Contains(got, `"tool_name":"Bash"`) || !strings.Contains(got, `"command":"ls"`) {
		t.Fatalf("bash: %s", got)
	}
	if got := string(OMP{}.Normalize([]byte(`{"tool_name":"read","tool_input":{}}`))); !strings.Contains(got, `"read"`) {
		t.Fatalf("read: %s", got)
	}
}
