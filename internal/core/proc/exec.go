package proc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"
)

// Cmd is one command with its limits.
type Cmd struct {
	Exe                  string
	Args, Env            []string // Env is the full environment of the child
	Dir                  string
	MaxStdout, MaxStderr int
}

// Exit is the end of a command.
type Exit struct {
	Code                int // the exit code, or the number of the signal that ended the child
	Stdout, Stderr      []byte
	Truncated, TimedOut bool
	Took                time.Duration
}

const (
	killDelay = time.Second            // from SIGTERM to SIGKILL
	pipeGrace = 500 * time.Millisecond // a child of the child can keep a pipe open
)

// head keeps the first max bytes and takes all, so the child does not block.
type head struct {
	b   []byte
	max int
	cut bool
}

func (h *head) Write(p []byte) (int, error) {
	keep := p[:min(len(p), h.max-len(h.b))]
	h.b = append(h.b, keep...)
	h.cut = h.cut || len(keep) < len(p)
	return len(p), nil
}

// Exec runs c with no stdin. The end of ctx stops the child. An exit code that is not 0 is not an error:
// an error tells that the child did not start.
func (Local) Exec(ctx context.Context, c Cmd) (Exit, error) {
	if err := ctx.Err(); err != nil {
		return Exit{}, err
	}
	cmd := exec.Command(c.Exe, c.Args...)
	cmd.Env = append([]string{}, c.Env...) // nil gives the environment of the daemon
	cmd.Dir = c.Dir
	trace(ctx, cmd)
	out, errOut := &head{max: c.MaxStdout}, &head{max: c.MaxStderr}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.WaitDelay = pipeGrace
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return Exit{}, err
	}
	done := make(chan struct{})
	var stopped atomic.Bool
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		// Done: the child ended already. An other error: the OS has no SIGTERM, and Kill follows.
		if err := cmd.Process.Signal(syscall.SIGTERM); errors.Is(err, os.ErrProcessDone) {
			return
		}
		stopped.Store(true)
		select {
		case <-done:
		case <-time.After(killDelay):
			_ = cmd.Process.Kill() // an error tells that the child ended
		}
	}()
	// The error tells the exit code or an open pipe. ProcessState has the first.
	_ = cmd.Wait() // the error tells what ProcessState tells
	close(done)
	code := cmd.ProcessState.ExitCode()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		code = int(ws.Signal())
	}
	return Exit{Code: code, Stdout: out.b, Stderr: errOut.b, Truncated: out.cut || errOut.cut,
		TimedOut: stopped.Load(), Took: time.Since(start)}, nil
}
