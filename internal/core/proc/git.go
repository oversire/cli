package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Runner runs one child process. Local is the real one.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// Git runs git in a folder through a Runner.
type Git struct{ run Runner }

func NewGit(r Runner) Git { return Git{run: r} }

// Run gives the stdout of git without the last line end. A failure has the stderr text.
func (g Git) Run(ctx context.Context, dir string, args ...string) (string, error) {
	out, _, err := g.Exit(ctx, dir, args...)
	return out, err
}

// Exit is Run that also gives the exit code. A git that exits with a code > 0 gives the code and an error.
func (g Git) Exit(ctx context.Context, dir string, args ...string) (string, int, error) {
	out, errOut, err := g.run.Run(ctx, "git", append([]string{"-C", dir}, args...), nil)
	if err == nil {
		return strings.TrimRight(string(out), "\n"), 0, nil
	}
	code := -1
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	}
	text := strings.TrimSpace(string(errOut))
	if text == "" {
		text = err.Error()
	}
	return strings.TrimRight(string(out), "\n"), code, fmt.Errorf("git %s: %s", args[0], text)
}

// Base is the default branch of a checkout: the branch of origin/HEAD when it is there locally, then main, then
// master. "" when there is none.
func (g Git) Base(ctx context.Context, dir string) string {
	var names []string
	if head, err := g.Run(ctx, dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		names = append(names, strings.TrimPrefix(head, "origin/"))
	}
	for _, name := range append(names, "main", "master") {
		if _, err := g.Run(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+name); err == nil {
			return name
		}
	}
	return ""
}

// Changed gives the paths that the worktree dir changed since it left the HEAD of repo:
// the diff from the merge base to the work tree (deletes and both names of a rename included), plus untracked files.
func (g Git) Changed(ctx context.Context, repo, dir string) ([]string, error) {
	head, err := g.Run(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	base, err := g.Run(ctx, dir, "merge-base", head, "HEAD")
	if err != nil {
		return nil, err
	}
	// With -z, git does not quote a name. A NUL ends each name.
	diff, err := g.Run(ctx, dir, "diff", "--name-only", "--no-renames", "-z", base)
	if err != nil {
		return nil, err
	}
	untracked, err := g.Run(ctx, dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(strings.Split(diff+untracked, "\x00"), func(name string) bool { return name == "" }), nil
}

// TermGit runs git with a stop by SIGTERM. Git removes its lock files on SIGTERM.
type TermGit struct{}

// Run gives stdout without the final newline. env entries (KEY=value) go on top of the env of the daemon.
// An error carries the first line of stderr.
func (TermGit) Run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if len(env) > 0 {
		cmd.Env = append(cmd.Environ(), env...)
	}
	// Windows has no SIGTERM, so the kill after WaitDelay stops git there.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg, _, _ := strings.Cut(strings.TrimSpace(errb.String()), "\n")
		if msg == "" {
			return "", err
		}
		return "", errors.New(msg)
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

// Lines gives the lines of s that are not blank, trimmed.
func Lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
