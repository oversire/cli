//go:build darwin || linux

package proc

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"
)

// orphan starts a child that no exec.Cmd waits for, as a child of the image before a restart.
func orphan(t *testing.T, args ...string) int {
	t.Helper()
	pid, err := syscall.ForkExec(args[0], args, &syscall.ProcAttr{Files: []uintptr{0, 1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestChildrenFindsAChild(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	kids, err := Children(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(kids, Child{PID: cmd.Process.Pid, Name: "sleep"}) {
		t.Fatalf("no sleep child in %v", kids)
	}
}

func TestReaperWaitsForAnInheritedChild(t *testing.T) {
	pid := orphan(t, "/bin/sh", "-c", "exit 0")
	r := NewReaper([]Child{{PID: pid, Name: "sh"}}, slog.New(slog.DiscardHandler))
	r.Every = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.Run(ctx)
	if ctx.Err() != nil {
		t.Fatal("the reaper did not end")
	}
	var ws syscall.WaitStatus
	if _, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil); !errors.Is(err, syscall.ECHILD) {
		t.Fatalf("the child is not reaped: %v", err)
	}
}

func TestReaperLeavesOtherChildren(t *testing.T) {
	pid := orphan(t, "/bin/sleep", "0.3")
	r := NewReaper([]Child{{PID: pid, Name: "sleep"}}, slog.New(slog.DiscardHandler))
	r.Every = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	for range 20 {
		err := exec.Command("/bin/sh", "-c", "exit 3").Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 {
			t.Fatalf("exit code lost: %v", err)
		}
	}
	<-done
	cancel()
	if r.Has("sleep") {
		t.Fatal("the sleep child is not reaped")
	}
}
