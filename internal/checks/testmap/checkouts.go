package testmap

import (
	"context"
	"strings"

	"github.com/oversire/cli/internal/core/gitremote"
	"github.com/oversire/cli/internal/session"
)

// Checkouts finds the checkout of a repo on this machine.
type Checkouts interface {
	Find(ctx context.Context, repo string) (dir string, ok bool)
}

type registryCheckouts struct {
	repos func(ctx context.Context) session.DaemonReposPage
	git   Git
}

// NewCheckouts finds a checkout among the repos of the runtimes (runtime.Registry.Repos) by its origin.
func NewCheckouts(repos func(ctx context.Context) session.DaemonReposPage, git Git) Checkouts {
	return registryCheckouts{repos: repos, git: git}
}

func (c registryCheckouts) Find(ctx context.Context, repo string) (string, bool) {
	for _, r := range c.repos(ctx).Repos {
		if r.Folder || r.Path == "" {
			continue
		}
		out, err := c.git.Run(ctx, r.Path, "remote", "get-url", "origin")
		if err != nil {
			continue
		}
		if got, ok := gitremote.ParseRemote(out); ok && strings.EqualFold(got, repo) {
			return r.Path, true
		}
	}
	return "", false
}
