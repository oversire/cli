package work

import (
	"context"
	"slices"
	"strings"

	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// RepoChanges are the loaded pull requests of one tracked repo.
type RepoChanges struct {
	Repo string
	List []provider.ChangeRequest
}

// Changes gives the loaded pull requests of the tracked repo repo, with no case, or of each tracked repo when repo is
// empty. user is the login of the user on the code host.
func Changes(b *twork.Board, d *docs.Book, repo string) (user string, out []RepoChanges) {
	c, _ := d.Catalog()
	for _, r := range TrackedRepos(b, d) {
		if repo == "" || strings.EqualFold(r, repo) {
			list, _ := d.Changes(r)
			out = append(out, RepoChanges{Repo: r, List: list})
		}
	}
	return c.Repos.User, out
}

// TrackedRepos gives the tracked repos by name, with no case.
func TrackedRepos(b *twork.Board, d *docs.Book) []string {
	c, _ := d.Catalog()
	var out []string
	for _, r := range docs.PlanOf(b.Options().Settings.Now(), c, nil, func(string) bool { return false }).Repos {
		out = append(out, r.Path)
	}
	slices.SortFunc(out, func(x, y string) int { return strings.Compare(strings.ToLower(x), strings.ToLower(y)) })
	return out
}

// Host gives the code host adapter of an account.
func Host(ctx context.Context, b *twork.Board, account wire.AccountID) (provider.CodeHost, error) {
	return twork.Adapter[provider.CodeHost](ctx, b, account)
}
