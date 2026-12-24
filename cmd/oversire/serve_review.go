package main

import (
	"log/slog"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/review"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/work"
)

// reviewServe is what the pull request actions need from the daemon (OVERSIRE-1269).
type reviewServe struct {
	board    *work.Board
	settings *settings.Book
	acts     *action.Book
	itemOf   func(repo string, r provider.ChangeRequest) string
	landing  *review.Landing
	log      *slog.Logger
}

func pullRequests(d reviewServe) *review.Changes {
	return review.NewChanges(review.ChangeOptions{Board: d.board, Settings: d.settings, Acts: d.acts, Log: d.log,
		ItemOf: d.itemOf, Listed: d.landing.Listed, Landed: d.landing.Landed})
}

// reviewItems gives the item key of a pull request from the links of the loaded projects.
func reviewItems(plan func() poll.Plan, changes func(repo string) ([]provider.ChangeRequest, bool)) func(string, provider.ChangeRequest) string {
	return func(repo string, r provider.ChangeRequest) string {
		links := plan().Links
		open, _ := changes(repo)
		links.Changes = map[string][]provider.ChangeRequest{repo: open}
		return links.OfChange(repo, r)
	}
}
