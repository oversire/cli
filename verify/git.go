package verify

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
)

// Git runs git. env entries (KEY=value) go on top of the env of the process.
type Git interface {
	Run(ctx context.Context, dir string, env []string, args ...string) (string, error)
}

type execGit struct{}

func NewGit() Git { return execGit{} }

// Run gives stdout without the final newline. An error carries the first line of stderr.
func (execGit) Run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if len(env) > 0 {
		cmd.Env = append(cmd.Environ(), env...)
	}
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
