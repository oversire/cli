package hooks

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/ciredirect"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
)

var ompFile = filepath.Join("/h", ".omp", "agent", "extensions", "oversire-hook.ts")

func TestOMPInstallRemove(t *testing.T) {
	o := OMP{}
	got, err := o.Install(nil, testExe)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "omp/oversire-hook.ts", got)
	if s := o.Status(got, nil); s.Name != "omp" || s.Hooks != wire.HooksInstalled {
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
	if s := (OMP{}).Status(foreign, nil); s.Hooks != wire.HooksMissing {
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

func TestHookOMPDeniesTests(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "omp", bytes.NewReader(openCodePayload("PreToolUse", "bash", "go test ./...")), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire verify -- go test ./...") {
		t.Fatalf("reason %q", r)
	}
	if got.Redirect != "verify" || !got.Redirected || readPayload(got.Payload).ToolName != "Bash" {
		t.Fatalf("post %+v", got)
	}
}

func TestHookOMPAllows(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}, {"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "omp", bytes.NewReader(openCodePayload("PreToolUse", "bash", "ls")), &out)
	if out.String() != "{}\n" || got.Redirected {
		t.Fatalf("stdout %q post %+v", out.String(), got)
	}
}

func TestIngestOMPChangesNoSession(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	w := NewWatch(func() time.Time { return now }, OMP{})
	g := NewIngest(book, nil).WithEvents(r).WithWatch(w).WithClock(func() time.Time { return now })
	for _, name := range []string{"PreToolUse", "UserPromptSubmit"} {
		call := server.HookCall{
			Env:     wire.HookEnv{PaneKey: "tab1:leaf1", TerminalHandle: "term_1"},
			Payload: openCodePayload(name, "bash", "ls"),
		}
		if _, err := g.Ingest(context.Background(), "omp", call); err != nil {
			t.Fatal(err)
		}
	}
	if len(book.All()) != 0 || len(r.got) != 0 {
		t.Fatalf("sessions %v rows %v", book.All(), r.got)
	}
	st := w.Annotate([]wire.HarnessHooks{{Name: "omp", Hooks: wire.HooksInstalled}})
	if st[0].LastCall == nil || !st[0].LastCall.Equal(now) {
		t.Fatalf("status %+v", st[0])
	}
}
