package main

import (
	"context"
	"log/slog"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/review"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// reviewServe is what the pull request actions need from the daemon (OVERSIRE-1269).
type reviewServe struct {
	board    *work.Board
	settings *settings.Book
	acts     *action.Book
	plan     func() poll.Plan
	changes  func(repo string) ([]provider.ChangeRequest, bool)
	reviews  *review.Engine
	log      *slog.Logger
}

func pullRequests(d reviewServe) *review.Changes {
	return review.NewChanges(review.ChangeOptions{Board: d.board, Settings: d.settings, Acts: d.acts, Log: d.log,
		ItemOf: func(repo string, r provider.ChangeRequest) string {
			links := d.plan().Links
			open, _ := d.changes(repo)
			links.Changes = map[string][]provider.ChangeRequest{repo: open}
			return links.OfChange(repo, r)
		},
		Listed: func(ctx context.Context, key string) []wire.ReviewPR {
			detail, err := d.reviews.Get(ctx, key, wire.ReviewCode, review.Fold{})
			if err != nil {
				return nil
			}
			return detail.Summary.PRs
		},
	})
}
