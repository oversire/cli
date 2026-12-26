package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Spec is one command for Tree. Env is the full env of the child, and nil is the env of the daemon. It is never logged.
type Spec struct {
	Dir        string
	Argv, Env  []string
	Out        io.Writer
	Timeout    time.Duration // 0: no limit
	Background bool
	Started    func(pid int) // nil: no call. Exec calls it once, when the process runs.
}

// Check tells if the command can start. A bare name must be in the PATH of the env.
// A path is tested from Dir. The exit is 127 for a missing file and 126 for a file that cannot run.
func (s Spec) Check() (exit int, err error) {
	name := s.Argv[0]
	if !strings.ContainsAny(name, "/"+string(filepath.Separator)) {
		if _, err := LookPathIn(name, EnvValue(s.Env, "PATH")); err != nil {
			return 127, err
		}
		return 0, nil
	}
	p := name
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.Dir, p)
	}
	st, err := os.Stat(p)
	switch {
	case err != nil:
		return 127, fmt.Errorf("The command %s does not exist.", name) //nolint:staticcheck // a person reads the text
	case st.IsDir() || runtime.GOOS != "windows" && st.Mode()&0o111 == 0:
		return 126, fmt.Errorf("The command %s cannot run.", name) //nolint:staticcheck // a person reads the text
	}
	return 0, nil
}

// Result is how a command ended. Exit is 127 when the command did not start.
type Result struct {
	Exit                int
	TimedOut, Cancelled bool
	Err                 error // the start error, or the wait error that is not an exit code
}

// Tree runs a command with its process tree.
type Tree struct{}

// Run runs s and waits for it. It stops the command and each process below it when ctx ends.
func (Tree) Run(ctx context.Context, s Spec) Result {
	if len(s.Argv) == 0 {
		return Result{Exit: 127, Err: errors.New("The command is empty.")} //nolint:staticcheck // a person reads the text
	}
	if exit, err := s.Check(); err != nil {
		return Result{Exit: exit, Err: err}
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
	path, err := LookPathIn(argv[0], EnvValue(s.Env, "PATH"))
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
	if err = cmd.Start(); err == nil {
		if s.Started != nil {
			s.Started(cmd.Process.Pid)
		}
		err = cmd.Wait()
	}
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

// EnvValue gives the last value of name in a list of KEY=value entries.
func EnvValue(env []string, name string) string {
	v := ""
	for _, e := range env {
		if len(e) > len(name) && e[:len(name)] == name && e[len(name)] == '=' {
			v = e[len(name)+1:]
		}
	}
	return v
}
