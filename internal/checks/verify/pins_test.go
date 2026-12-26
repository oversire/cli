package verify

import (
	"context"
	"runtime"
	"testing"
)

func TestPinnedGoToolchainUsesRequestGOOS(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"go.mod": "module x\n\ngo 1.26.0\n\ntoolchain go1.26.5\n"})
	tc := (&fakeTools{}).toolchains()
	version := func(env map[string]string) string {
		return byName(tc.For(context.Background(), root, root, env))["go"].Version
	}
	if got := version(map[string]string{"GOOS": "windows", "GOARCH": "arm64"}); got != "go1.26.5 windows arm64" {
		t.Fatalf("got %q", got)
	}
	if got := version(map[string]string{"GOOS": "plan9"}); got != "go1.26.5 plan9 "+runtime.GOARCH {
		t.Fatalf("got %q", got)
	}
	if got := version(map[string]string{}); got != "go1.26.5 "+runtime.GOOS+" "+runtime.GOARCH {
		t.Fatalf("got %q", got)
	}
	t.Setenv("GOOS", "freebsd")
	if got := version(nil); got != "go1.26.5 freebsd "+runtime.GOARCH {
		t.Fatalf("env of the daemon: %q", got)
	}
}

func TestRemoteEnvKeepsGOOS(t *testing.T) {
	b := &Broker{o: Options{EnvNames: func() []string { return []string{"MODE"} }}}
	got := b.remoteEnv(map[string]string{"GOOS": "windows", "MODE": "x", "HOME": "/h"})
	if len(got) != 2 || got["GOOS"] != "windows" || got["MODE"] != "x" {
		t.Fatalf("got %v", got)
	}
}
