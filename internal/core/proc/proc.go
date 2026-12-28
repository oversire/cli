// Package proc runs child processes. The other packages get it as a small interface.
package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/core/obs"
)

// Local runs commands on this machine.
type Local struct{}

// trace gives the trace of ctx to the child of cmd.
func trace(ctx context.Context, cmd *exec.Cmd) {
	if t := obs.Trace(ctx); t != "" {
		cmd.Env = append(cmd.Environ(), obs.EnvTrace+"="+t)
	}
}

// Run starts exe with args, writes stdin to it and waits. stdout and stderr come back also on an error.
func (Local) Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	trace(ctx, cmd)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := run(ctx, cmd)
	return out.Bytes(), errOut.Bytes(), err
}

// Output starts exe in dir and gives its stdout with no space around it. A nil env is the env of the daemon.
// A failed command gives its stderr in the error. The end of ctx kills the child.
func Output(ctx context.Context, dir string, env []string, exe string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

// Attached runs exe in dir with the given streams, for example those of a terminal, and waits. A nil stream is the
// null device. An empty dir is the folder of this process. The end of ctx kills the child.
func Attached(ctx context.Context, dir string, stdin io.Reader, stdout, stderr io.Writer, exe string, args ...string) error {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	return cmd.Run()
}

// Logged runs commands like Local and writes one line for each command: debug when it works, warn when it fails.
// The same failure of the same command again is at debug, so a poll that fails each time does not fill the log.
// The line has no stdin and no stdout. A secret goes on stdin, so it stays out of the log.
type Logged struct {
	log *slog.Logger

	mu   sync.Mutex
	last map[string]string // the failure of each full command line
}

func NewLogged(log *slog.Logger) *Logged {
	return &Logged{log: log, last: map[string]string{}}
}

func (l *Logged) Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	_, unit := obs.Unit(obs.WithLogger(ctx, l.log), "command", filepath.Base(exe))
	out, errOut, err := Local{}.Run(ctx, exe, args, stdin)
	unit.Add(slog.String("exe", filepath.Base(exe)), slog.String("args", short(args)))
	key := exe + "\x00" + strings.Join(args, "\x00")
	if err == nil {
		l.seen(key, "")
		unit.Read()
		unit.End(nil)
		return out, errOut, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		unit.Add(slog.Int("exit", exit.ExitCode()))
	}
	unit.Add(slog.String("stderr", tail(errOut)))
	if l.seen(key, err.Error()+tail(errOut)) {
		unit.Level(slog.LevelDebug)
	}
	unit.End(err)
	return out, errOut, err
}

// seen keeps the failure of the command line and tells if it is the same as the last one.
func (l *Logged) seen(key, failure string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	same := failure != "" && l.last[key] == failure
	if failure == "" {
		delete(l.last, key)
	} else {
		l.last[key] = failure
	}
	return same
}

// short cuts each argument to 80 characters and keeps at most 12 arguments.
func short(args []string) string {
	keep := args[:min(len(args), 12)]
	parts := make([]string, 0, len(keep)+1)
	for _, a := range keep {
		if len(a) > 80 {
			a = a[:79] + "…"
		}
		parts = append(parts, a)
	}
	if len(args) > len(keep) {
		parts = append(parts, "…")
	}
	return strings.Join(parts, " ")
}

// tail gives the last 300 characters of the output on one line.
func tail(b []byte) string {
	t := strings.Join(strings.Fields(string(b)), " ")
	if len(t) > 300 {
		t = "…" + t[len(t)-299:]
	}
	return t
}
