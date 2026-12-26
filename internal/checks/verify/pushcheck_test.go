//go:build !windows

package verify

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/checks"
)

// tempRepo makes a git repo in a temp folder and gives its .git folder. The global and system git config are off.
func tempRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:o/r.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	gitdir := filepath.Join(dir, ".git")
	_ = os.Remove(filepath.Join(gitdir, "hooks", "pre-push"))
	return gitdir
}

func hookFile(gitdir string) string { return filepath.Join(gitdir, "hooks", "pre-push") }

func TestEnsureInstallsWhenFree(t *testing.T) {
	gitdir := tempRepo(t)
	h := NewHookInstaller(NewGit(), nil)
	state, err := h.Ensure(context.Background(), gitdir, checks.PushCheckWarn)
	if err != nil || state != HookInstalled {
		t.Fatalf("%v %v", state, err)
	}
	fi, err := os.Stat(hookFile(gitdir))
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("%v %v", fi, err)
	}
	if b, _ := os.ReadFile(hookFile(gitdir)); !strings.Contains(string(b), "\n# oversire verify push-check v1\n") { // old hooks on disk have this line
		t.Fatalf("%s", b)
	}
	if state, _ := h.Ensure(context.Background(), gitdir, checks.PushCheckBlock); state != HookInstalled {
		t.Fatalf("again %v", state)
	}
}

func TestEnsureKeepsAForeignHook(t *testing.T) {
	gitdir := tempRepo(t)
	own := "#!/bin/sh\nmake lint\n"
	if err := os.WriteFile(hookFile(gitdir), []byte(own), 0o755); err != nil {
		t.Fatal(err)
	}
	h := NewHookInstaller(NewGit(), nil)
	for _, m := range []checks.VerifyPushCheck{checks.PushCheckWarn, checks.PushCheckOff} {
		if state, err := h.Ensure(context.Background(), gitdir, m); err != nil || state != HookForeign {
			t.Fatalf("%s: %v %v", m, state, err)
		}
	}
	if b, _ := os.ReadFile(hookFile(gitdir)); string(b) != own {
		t.Fatalf("changed: %s", b)
	}
	h.check(context.Background(), []string{gitdir}, func(context.Context, string) (checks.VerifyPushCheck, error) { return checks.PushCheckWarn, nil })
	st := h.Status()
	if len(st) != 1 || st[0].Repo != "o/r" || !strings.Contains(st[0].Hint, PushCheckLine) {
		t.Fatalf("%+v", st)
	}
}

func TestEnsureSkipsHooksPath(t *testing.T) {
	gitdir := tempRepo(t)
	if out, err := exec.Command("git", "-C", gitdir, "config", "core.hooksPath", ".husky").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	h := NewHookInstaller(NewGit(), nil)
	if state, err := h.Ensure(context.Background(), gitdir, checks.PushCheckWarn); err != nil || state != HookForeign {
		t.Fatalf("%v %v", state, err)
	}
	if _, err := os.Stat(hookFile(gitdir)); !os.IsNotExist(err) {
		t.Fatalf("wrote the hook: %v", err)
	}
	if hint := h.hint(context.Background(), gitdir); !strings.Contains(hint, ".husky") {
		t.Fatal(hint)
	}
}

func TestEnsureOffRemovesOnlyOurs(t *testing.T) {
	gitdir := tempRepo(t)
	h := NewHookInstaller(NewGit(), nil)
	if _, err := h.Ensure(context.Background(), gitdir, checks.PushCheckWarn); err != nil {
		t.Fatal(err)
	}
	if state, err := h.Ensure(context.Background(), gitdir, checks.PushCheckOff); err != nil || state != HookRemoved {
		t.Fatalf("%v %v", state, err)
	}
	if _, err := os.Stat(hookFile(gitdir)); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
	if state, _ := h.Ensure(context.Background(), gitdir, checks.PushCheckOff); state != HookNone {
		t.Fatalf("%v", state)
	}
}

func TestHookScriptRunsWithoutOversire(t *testing.T) {
	gitdir := tempRepo(t)
	if _, err := NewHookInstaller(NewGit(), nil).Ensure(context.Background(), gitdir, checks.PushCheckBlock); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(hookFile(gitdir), "origin", "git@github.com:o/r.git")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader("refs/heads/main abc refs/heads/main def\n")
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("%v %s", err, out)
	}
}
