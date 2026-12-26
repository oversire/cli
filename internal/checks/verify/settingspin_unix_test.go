//go:build !windows

package verify

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

func TestRemoteInstallsSettingsPin(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	f := &fakeTools{mise: &fakeMise{}}
	r.n.b.keyer.tools = f.toolchains()
	r.pushHead(t)
	if code, text := r.postPins(t, "vr_set", lintPin); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_set")
	if n := f.mise.count("install golangci-lint@2.14.0"); n != 1 {
		t.Fatalf("installs %d: %v", n, f.mise.calls)
	}
	runner.mu.Lock()
	env := runner.specs[0].Env
	runner.mu.Unlock()
	if p := proc.EnvValue(env, "PATH"); !strings.HasPrefix(p, "/mise/golangci-lint/2.14.0/bin"+string(os.PathListSeparator)) {
		t.Fatalf("PATH %q", p)
	}
	r.n.rows.mu.Lock()
	defer r.n.rows.mu.Unlock()
	if len(r.n.rows.tools) != 1 || r.n.rows.tools[0].tool != lintPin || r.n.rows.tools[0].tool.Source != "settings" {
		t.Fatalf("rows %+v", r.n.rows.tools)
	}
}

func TestRemoteRefusesSettingsPinWithoutMise(t *testing.T) {
	r := newTargetRigWith(t, newFakeRunner())
	r.n.b.keyer.tools = (&fakeTools{}).toolchains()
	r.pushHead(t)
	code, text := r.postPins(t, "vr_nomise", lintPin)
	if code != http.StatusConflict || !strings.Contains(text, "The toolchain differs: golangci-lint 2.14.0 (settings).") {
		t.Fatalf("%d %s", code, text)
	}
	if _, err := r.n.ledger.Get(context.Background(), "vr_nomise"); err == nil {
		t.Fatal("the target wrote a record")
	}
}

func TestRemoteFindsAToolOfASettingsPin(t *testing.T) {
	runner := newFakeRunner()
	r := newTargetRigWith(t, runner)
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/pinned-lint", []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeTools{mise: &fakeMise{
		installed: []MiseTool{{Name: "golangci-lint", Version: "2.14.0"}},
		bins:      map[string][]string{"golangci-lint@2.14.0": {bin}},
	}}
	r.n.b.keyer.tools = f.toolchains()
	r.pushHead(t)
	if code, text := r.postArgv(t, "vr_nolint", []string{"pinned-lint", "run"}); code != http.StatusConflict || !strings.Contains(text, "The command pinned-lint is not on mbt.") {
		t.Fatalf("%d %s", code, text)
	}
	if code, text := r.postArgv(t, "vr_lint", []string{"pinned-lint", "run"}, lintPin); code != http.StatusAccepted {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_lint")
}

func TestRemoteSettingsPinPlacesAndInstalls(t *testing.T) {
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	hf := &fakeTools{mise: &fakeMise{}}
	home.b.keyer.tools = hf.toolchains()
	mf := &fakeTools{mise: &fakeMise{}}
	member.b.keyer.tools = mf.toolchains()
	member.b.keyer.Settings = func(context.Context, string) checks.VerifyRepoSettings {
		return checks.VerifyRepoSettings{Pins: []string{"golangci-lint@2.14.0"}}
	}

	a := member.request(t, src, true, "sh", "-c", "true")
	if a.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", a.Run.Machine, a.Run.Reason)
	}
	run, err := waitEnd(context.Background(), member.b, a.Run.ID, 30*time.Second)
	if err != nil || run.State != checks.VerifyPassed || run.Machine != "mbp" {
		t.Fatalf("%v %+v", err, run)
	}
	if n := hf.mise.count("install golangci-lint@2.14.0"); n != 1 {
		t.Fatalf("installs on the target: %d", n)
	}
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if len(home.rows.tools) != 1 || home.rows.tools[0].tool != lintPin {
		t.Fatalf("rows %+v", home.rows.tools)
	}
}
