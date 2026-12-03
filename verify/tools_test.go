package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeTools struct {
	calls []string
	mtime time.Time
}

func (f *fakeTools) toolchains() *Toolchains {
	t := NewToolchains(func(_ context.Context, exe string, args ...string) (string, error) {
		f.calls = append(f.calls, exe)
		return exe + " 1.0\nline2", nil
	})
	t.stat = func(exe string) (string, time.Time, bool) { return "/bin/" + exe, f.mtime, true }
	return t
}

func TestToolchainsByMarker(t *testing.T) {
	root := t.TempDir()
	for f, body := range map[string]string{"go.mod": "module x\n", "package.json": `{"packageManager":"pnpm@9.1.0"}`} {
		if err := os.WriteFile(filepath.Join(root, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeTools{}
	got := f.toolchains().For(context.Background(), root, root)
	have := map[string]string{}
	for _, x := range got {
		have[x.Name] = x.Version
	}
	if have["go"] != "go 1.0 line2" || have["node"] == "" || have["packageManager"] != "pnpm@9.1.0" || have["daemon"] == "" {
		t.Fatalf("got %+v", got)
	}
	if _, ok := have["swift"]; ok {
		t.Fatalf("swift without a marker: %+v", got)
	}
	if _, ok := have["rust"]; ok {
		t.Fatalf("rust without a marker: %+v", got)
	}
	// Swift, Xcode and Cargo markers.
	if err := os.WriteFile(filepath.Join(root, "Package.swift"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Cargo.toml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, x := range f.toolchains().For(context.Background(), root, root) {
		all = append(all, x.Name)
	}
	if s := strings.Join(all, ","); !strings.Contains(s, "swift") || !strings.Contains(s, "xcodebuild") || !strings.Contains(s, "rust") {
		t.Fatalf("names %s", s)
	}
}

func TestToolchainsMissingTool(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "go.mod"), nil, 0o644)
	tc := NewToolchains(func(context.Context, string, ...string) (string, error) { return "", nil })
	tc.stat = func(string) (string, time.Time, bool) { return "", time.Time{}, false }
	for _, x := range tc.For(context.Background(), root, root) {
		if x.Name == "go" && x.Version != "missing" {
			t.Fatalf("got %+v", x)
		}
	}
}

func TestToolchainsCacheByMtime(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "go.mod"), nil, 0o644)
	f := &fakeTools{mtime: time.Unix(100, 0)}
	tc := f.toolchains()
	tc.For(context.Background(), root, root)
	tc.For(context.Background(), root, root)
	if len(f.calls) != 1 {
		t.Fatalf("calls %v", f.calls)
	}
	f.mtime = time.Unix(200, 0)
	tc.For(context.Background(), root, root)
	if len(f.calls) != 2 {
		t.Fatalf("calls %v", f.calls)
	}
}
