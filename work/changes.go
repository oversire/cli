package work

import (
	"strings"

	"github.com/oversire/cli/provider"
)

// RepoChanges are the loaded pull requests of one tracked repo.
type RepoChanges struct {
	Repo string
	List []provider.ChangeRequest
}

// Changes gives the loaded pull requests of the tracked repo repo, with no case, or of each tracked repo when repo is
// empty. user is the login of the user on the code host.
func (b *Board) Changes(repo string) (user string, out []RepoChanges) {
	c, _ := b.o.Docs.Catalog()
	for _, r := range b.repos() {
		if repo == "" || strings.EqualFold(r, repo) {
			list, _ := b.o.Docs.Changes(r)
			out = append(out, RepoChanges{Repo: r, List: list})
		}
	}
	return c.Repos.User, out
}

// Named finds a status of the project of an item by id, by name or by category word.
func (b *Board) Named(i Item, word string) (provider.StatusOption, bool) {
	return withCategories(i.Project, b.o.Settings.Now()).named(word)
}
