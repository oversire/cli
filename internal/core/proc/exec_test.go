//go:build !windows

package proc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/obs"
)

// TestExecChild is the child of TestExec. EXEC_CHILD is the mode.
func TestExecChild(t *testing.T) {
	switch os.Getenv("EXEC_CHILD") {
	case "":
		return
	case "env":
		wd, _ := os.Getwd()
		fmt.Print(strings.Join(os.Environ(), ","), "|", wd)
	case "long":
		fmt.Print(strings.Repeat("a", 1<<20))
	case "exit":
		os.Exit(7)
	case "deaf": // ignores SIGTERM
		signal.Ignore(syscall.SIGTERM)
		fmt.Print("up")
		time.Sleep(30 * time.Second)
	case "sleep":
		time.Sleep(30 * time.Second)
	case "pipe": // a child of the child keeps the pipes open
		c := exec.Command("sleep", "5")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		_ = c.Start() // the parent test sees a failure in the output
		fmt.Print("done")
	case "term":
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM) // the parent test sees a failure in the code
		time.Sleep(time.Second)
	case "kill":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL) // the parent test sees a failure in the code
		time.Sleep(time.Second)
	}
	os.Exit(0)
}

func TestExec(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode     string
		wait     time.Duration
		code     int
		out      string
		cut      bool
		timedOut bool
	}{
		{mode: "env", out: "EXEC_CHILD=env|" + dir},
		{mode: "long", out: strings.Repeat("a", 100), cut: true},
		{mode: "exit", code: 7},
		{mode: "sleep", wait: time.Second, code: 15, timedOut: true},
		{mode: "deaf", wait: time.Second, code: 9, out: "up", timedOut: true},
		{mode: "pipe", out: "done"},
		{mode: "term", code: 15},
		{mode: "kill", code: 9},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx := context.Background()
			if tc.wait > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.wait)
				defer cancel()
			}
			max := 1 << 10
			if tc.mode == "long" {
				max = 100
			}
			start := time.Now()
			e, err := Local{}.Exec(ctx, Cmd{Exe: os.Args[0], Args: []string{"-test.run=^TestExecChild$"},
				Env: []string{"EXEC_CHILD=" + tc.mode}, Dir: dir, MaxStdout: max, MaxStderr: 1 << 10})
			if err != nil || e.Code != tc.code || string(e.Stdout) != tc.out || e.Truncated != tc.cut || e.TimedOut != tc.timedOut {
				t.Fatalf("%+v %q %q %v", e, e.Stdout, e.Stderr, err)
			}
			if took := time.Since(start); took > 4*time.Second {
				t.Fatal("took", took)
			}
		})
	}
	if _, err := (Local{}).Exec(context.Background(), Cmd{Exe: filepath.Join(dir, "no")}); err == nil {
		t.Fatal("a child that does not start is an error")
	}
}

func TestChildGetsTheTrace(t *testing.T) {
	const id = "4bf92f3577b34da6a3ce929d0e0e4736"
	t.Setenv(obs.EnvTrace, "")
	os.Unsetenv(obs.EnvTrace) // t.Setenv puts the value back
	args := []string{"-c", `printf %s "${OVERSIRE_TRACE-none}"`}
	for _, c := range []struct{ trace, want string }{{"", "none"}, {id, id}} {
		ctx := context.Background()
		if c.trace != "" {
			ctx = obs.WithTrace(ctx, c.trace)
		}
		ran, _, err := Local{}.Run(ctx, "/bin/sh", args, nil)
		if err != nil || string(ran) != c.want {
			t.Errorf("Run: %q, %v, want %q", ran, err, c.want)
		}
		exit, err := Local{}.Exec(ctx, Cmd{Exe: "/bin/sh", Args: args, MaxStdout: 100})
		if err != nil || string(exit.Stdout) != c.want {
			t.Errorf("Exec: %q, %v, want %q", exit.Stdout, err, c.want)
		}
	}
}
