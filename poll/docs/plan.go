package docs

import (
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// homeID is the id of the settings, catalog and ciState docs.
const homeID = "home"

// Catalog holds the fields of the catalog doc that the plan needs.
type Catalog struct {
	Projects []struct {
		Summary provider.Project `json:"summary"`
	} `json:"projects"`
	Repos struct {
		User   string `json:"user"` // the login of the user on the code host
		Owners []struct {
			Login string   `json:"login"`
			Repos []string `json:"repos"`
		} `json:"owners"`
	} `json:"repos"`
}

func (b *Book) Catalog() (Catalog, bool) {
	var c Catalog
	ok := b.Read(string(wire.MirrorCatalog), homeID, &c)
	return c, ok
}

// CodeUser gives the login of the user on the code host.
func (b *Book) CodeUser() string {
	c, _ := b.Catalog()
	return c.Repos.User
}

// TrackedRepos gives the repos that the settings s track, by name with no case.
func (b *Book) TrackedRepos(s settings.Settings) []string {
	c, _ := b.Catalog()
	var out []string
	for _, r := range PlanOf(s, c, nil, func(string) bool { return false }).Repos {
		out = append(out, r.Path)
	}
	slices.SortFunc(out, func(x, y string) int { return strings.Compare(strings.ToLower(x), strings.ToLower(y)) })
	return out
}

// PlanOf gives what the poller reads. hooked tells if the cloud reports the changes of a repo.
func PlanOf(s settings.Settings, c Catalog, w []poll.Worktree, hooked func(repo string) bool) poll.Plan {
	p := poll.Plan{
		TrackerEvery: time.Duration(min(30, max(2, s.Projects.PollMinutes))) * time.Minute,
		ItemLimit:    s.Projects.ItemsPerProject,
		RunLimit:     s.CI.RunsPerRepo,
		Links:        poll.Links{Rules: s.Linking, Worktrees: w},
	}
	add := func(repo string) {
		if !slices.ContainsFunc(p.Repos, func(r poll.Repo) bool { return strings.EqualFold(r.Path, repo) }) {
			p.Repos = append(p.Repos, poll.Repo{Path: repo, Hooked: hooked(repo)})
		}
	}
	for _, repo := range s.Repos.Repos {
		add(repo)
	}
	for _, org := range s.Repos.Orgs {
		for _, o := range c.Repos.Owners {
			if strings.EqualFold(o.Login, org) {
				for _, repo := range o.Repos {
					add(repo)
				}
			}
		}
	}
	for _, pr := range c.Projects {
		p.Projects = append(p.Projects, poll.Project{Project: pr.Summary, Categories: poll.CategoriesOf(s.Project(pr.Summary.Identifier).Categories)})
		p.Links.Projects = append(p.Links.Projects, pr.Summary.Identifier)
	}
	return p
}
