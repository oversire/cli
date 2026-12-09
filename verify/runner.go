package verify

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"time"
)

// Spec is one command to run. Env is the full env of the child. It is never logged.
type Spec struct {
	Dir        string
	Argv, Env  []string
	Out        io.Writer
	Timeout    time.Duration // 0: no limit
	Background bool
}

// Result is how a command ended. Exit is 127 when the command did not start.
type Result struct {
	Exit                int
	TimedOut, Cancelled bool
	Err                 error // the start error, or the wait error that is not an exit code
}

// Runner runs a command and waits for it. It stops the command when ctx ends.
type Runner interface {
	Run(ctx context.Context, s Spec) Result
}

// Exec runs real processes.
type Exec struct{}

func (Exec) Run(ctx context.Context, s Spec) Result {
	if len(s.Argv) == 0 {
		return Result{Exit: 127, Err: errors.New("The command is empty.")}
	}
	argv := s.Argv
	if s.Background {
		argv = lowPriority(argv)
	}
	rctx := ctx
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		rctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	path, err := lookPath(argv[0], envValue(s.Env, "PATH"))
	if err != nil {
		return Result{Exit: 127, Err: err}
	}
	cmd := exec.CommandContext(rctx, argv[0], argv[1:]...)
	cmd.Path, cmd.Err = path, nil
	cmd.Dir, cmd.Stdout, cmd.Stderr = s.Dir, s.Out, s.Out
	if s.Env != nil {
		cmd.Env = s.Env
	}
	setup(cmd)
	err = cmd.Run()
	res := Result{}
	switch {
	case ctx.Err() != nil:
		res.Cancelled = true
	case rctx.Err() != nil:
		res.TimedOut = true
	}
	if err == nil {
		return res
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.Exit = exitCode(ee)
		return res
	}
	res.Exit, res.Err = 127, err
	return res
}

// envValue gives the last value of name in a list of KEY=value entries.
func envValue(env []string, name string) string {
	v := ""
	for _, e := range env {
		if len(e) > len(name) && e[:len(name)] == name && e[len(name)] == '=' {
			v = e[len(name)+1:]
		}
	}
	return v
}
