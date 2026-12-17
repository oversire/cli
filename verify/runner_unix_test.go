//go:build !windows

package verify

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var unixEnv = []string{"PATH=/usr/bin:/bin", "FOO=bar"}

func TestRunnerExitCode(t *testing.T) {
	var out bytes.Buffer
	res := Exec{}.Run(context.Background(), Spec{Dir: t.TempDir(), Argv: []string{"sh", "-c", "echo out $FOO; echo err >&2; exit 3"}, Env: unixEnv, Out: &out})
	if res.Exit != 3 || res.Err != nil || res.TimedOut || res.Cancelled {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(out.String(), "out bar") || !strings.Contains(out.String(), "err") {
		t.Fatalf("output %q", out.String())
	}
	for _, bg := range []bool{false, true} {
		res := Exec{}.Run(context.Background(), Spec{Argv: []string{"sh", "-c", "exit 4"}, Env: unixEnv, Out: &out, Background: bg})
		if res.Exit != 4 || res.Err != nil {
			t.Fatalf("background %v: %+v", bg, res)
		}
	}
}

func TestRunnerUsesTheRequestPath(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/mytool", []byte("#!/bin/sh\necho from mytool\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	res := Exec{}.Run(context.Background(), Spec{Argv: []string{"mytool"}, Env: []string{"PATH=" + bin + ":/usr/bin:/bin"}, Out: &out})
	if res.Exit != 0 || !strings.Contains(out.String(), "from mytool") {
		t.Fatalf("%+v %q", res, out.String())
	}
	res = Exec{}.Run(context.Background(), Spec{Argv: []string{"no-such-tool-x"}, Env: unixEnv, Out: &out})
	if res.Exit != 127 || res.Err == nil {
		t.Fatalf("%+v", res)
	}
}

func TestExecChecksTheCommandBeforeTaskpolicy(t *testing.T) {
	for _, bg := range []bool{false, true} {
		res := Exec{}.Run(context.Background(), Spec{Dir: t.TempDir(), Argv: []string{"no-such-tool-x", "run"}, Env: unixEnv, Out: &bytes.Buffer{}, Background: bg})
		if res.Exit != 127 || res.Err == nil {
			t.Fatalf("background %v: %+v", bg, res)
		}
	}
}

func TestExecChecksAPathCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/plain", []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/ok", []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, bg := range []bool{false, true} {
		for argv0, want := range map[string]int{"./nope": 127, "./plain": 126, dir + "/nope": 127, dir + "/plain": 126, "./ok": 0} {
			res := Exec{}.Run(context.Background(), Spec{Dir: dir, Argv: []string{argv0}, Env: unixEnv, Out: &bytes.Buffer{}, Background: bg})
			if res.Exit != want || (want != 0) != (res.Err != nil) {
				t.Fatalf("%s background %v: %+v", argv0, bg, res)
			}
		}
	}
}

func TestRunnerTimeout(t *testing.T) {
	res := Exec{}.Run(context.Background(), Spec{Argv: []string{"sleep", "30"}, Env: unixEnv, Out: &bytes.Buffer{}, Timeout: 20 * time.Millisecond})
	if !res.TimedOut || res.Cancelled {
		t.Fatalf("result %+v", res)
	}
}

// signalWriter closes ready at the first write.
type signalWriter struct {
	once  sync.Once
	ready chan struct{}
	mu    sync.Mutex
	buf   bytes.Buffer
}

func (w *signalWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.buf.Write(p)
	w.mu.Unlock()
	w.once.Do(func() { close(w.ready) })
	return len(p), nil
}

func TestRunnerKillsTheGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	out := &signalWriter{ready: make(chan struct{})}
	done := make(chan Result, 1)
	go func() {
		// The shell starts a child, prints its pid and waits.
		done <- Exec{}.Run(ctx, Spec{Argv: []string{"sh", "-c", "sleep 60 & echo $!; wait"}, Env: unixEnv, Out: out})
	}()
	<-out.ready
	out.mu.Lock()
	pid, err := strconv.Atoi(strings.TrimSpace(out.buf.String()))
	out.mu.Unlock()
	if err != nil {
		t.Fatalf("pid %q: %v", out.buf.String(), err)
	}
	cancel()
	res := <-done
	if !res.Cancelled {
		t.Fatalf("result %+v", res)
	}
	// The child must stop too. A killed child can stay a zombie until init reaps it.
	for i := 0; i < 2000; i++ {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatal("the child of the command is still alive")
}

func aliveAfter(pid int) bool {
	for i := 0; i < 2000; i++ {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// A child with its own process group and a grandchild with another group escape the group stop.
func TestStopKillsGrandchildInOwnGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	out := &signalWriter{ready: make(chan struct{})}
	done := make(chan Result, 1)
	// dash without a tty writes a job control warning to stderr. The test reads only the pid.
	script := `exec 2>/dev/null; set -m; sh -c 'set -m; sleep 61 & echo $!; wait' & wait`
	go func() {
		done <- Exec{}.Run(ctx, Spec{Argv: []string{"sh", "-c", script}, Env: unixEnv, Out: out})
	}()
	<-out.ready
	out.mu.Lock()
	pid, err := strconv.Atoi(strings.TrimSpace(out.buf.String()))
	out.mu.Unlock()
	if err != nil {
		t.Fatalf("pid %q: %v", out.buf.String(), err)
	}
	cancel()
	if res := <-done; !res.Cancelled {
		t.Fatalf("result %+v", res)
	}
	if aliveAfter(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("the grandchild in its own group is still alive")
	}
}

func TestExecReportsThePid(t *testing.T) {
	var out bytes.Buffer
	var got int
	res := Exec{}.Run(context.Background(), Spec{Argv: []string{"sh", "-c", "echo $$"}, Env: unixEnv, Out: &out, Started: func(pid int) { got = pid }})
	if res.Exit != 0 || got == 0 || strings.TrimSpace(out.String()) != strconv.Itoa(got) {
		t.Fatalf("%+v pid %d out %q", res, got, out.String())
	}
}
