package verify

import (
	"context"

	"github.com/oversire/cli/internal/core/proc"
)

// Git runs git. env entries (KEY=value) go on top of the env of the process.
type Git interface {
	Run(ctx context.Context, dir string, env []string, args ...string) (string, error)
}

func NewGit() Git { return proc.TermGit{} }
