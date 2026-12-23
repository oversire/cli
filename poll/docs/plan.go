package docs

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// homeID is the id of the settings, catalog and ciState docs.
const homeID = "home"

// Settings holds the fields of the settings doc that the plan needs.
type Settings struct {
	Repos       []string `json:"repos"`
	Orgs        []string `json:"orgs"`
	RunsPerRepo int      `json:"runsPerRepo"`
	Projects    struct {
		PollMinutes     int `json:"pollMinutes"`
		ItemsPerProject int `json:"itemsPerProject"`
		Settings        map[string]struct {
			Categories poll.Categories `json:"categories"`
		} `json:"settings"` // by project identifier
	} `json:"projects"`
	Linking *poll.LinkRules `json:"linking"` // nil: all rules
}

// Catalog holds the fields of the catalog doc that the plan needs.
type Catalog struct {
	Projects []struct {
		Summary provider.Project `json:"summary"`
	} `json:"projects"`
	Repos struct {
		Owners []struct {
			Login string   `json:"login"`
			Repos []string `json:"repos"`
		} `json:"owners"`
	} `json:"repos"`
}

func (b *Book) Settings() (Settings, bool) {
	var s Settings
	ok := b.read(wire.MirrorSettings, homeID, &s)
	return s, ok
}

func (b *Book) Catalog() (Catalog, bool) {
	var c Catalog
	ok := b.read(wire.MirrorCatalog, homeID, &c)
	return c, ok
}

// PlanOf gives what the poller reads. hooked tells if the cloud reports the changes of a repo.
func PlanOf(s Settings, c Catalog, w []poll.Worktree, hooked func(repo string) bool) poll.Plan {
	rules := s.Linking
	if rules == nil {
		rules = &poll.LinkRules{}
		_ = json.Unmarshal([]byte("{}"), rules) // cannot fail
	}
	p := poll.Plan{
		TrackerEvery: time.Duration(min(30, max(2, s.Projects.PollMinutes))) * time.Minute,
		ItemLimit:    s.Projects.ItemsPerProject,
		RunLimit:     s.RunsPerRepo,
		Links:        poll.Links{Rules: *rules, Worktrees: w},
	}
	add := func(repo string) {
		if !slices.ContainsFunc(p.Repos, func(r poll.Repo) bool { return strings.EqualFold(r.Path, repo) }) {
			p.Repos = append(p.Repos, poll.Repo{Path: repo, Hooked: hooked(repo)})
		}
	}
	for _, repo := range s.Repos {
		add(repo)
	}
	for _, org := range s.Orgs {
		for _, o := range c.Repos.Owners {
			if strings.EqualFold(o.Login, org) {
				for _, repo := range o.Repos {
					add(repo)
				}
			}
		}
	}
	for _, pr := range c.Projects {
		p.Projects = append(p.Projects, poll.Project{Project: pr.Summary, Categories: s.Projects.Settings[pr.Summary.Identifier].Categories})
		p.Links.Projects = append(p.Links.Projects, pr.Summary.Identifier)
	}
	return p
}
