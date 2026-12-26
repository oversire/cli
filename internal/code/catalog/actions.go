package catalog

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Actions gives the entries of the table that list and choose the projects and repos.
func (b *Book) Actions() []action.Spec {
	workspace := action.Arg{Name: "workspace", Type: action.String, Help: "The tracker account id. Leave out for all."}
	owner := action.Arg{Name: "owner", Type: action.String, Help: "The owner login. Leave out for all."}
	all := action.Arg{Name: "all", Type: action.Bool, Help: "All of the account or the owner, also new ones."}
	project := []action.Arg{
		{Name: "project", Type: action.String, Help: "The project as account/KEY."},
		{Name: "account", Type: action.String, Help: "The tracker account id, with all."}, all}
	repo := []action.Arg{
		{Name: "repo", Type: action.String, Help: "The repo as owner/name."},
		{Name: "owner", Type: action.String, Help: "The owner login, with all."}, all}
	return []action.Spec{
		{ID: "project.available", Title: "List the projects to track", Kind: action.Read, Command: "project ls --available",
			Args: []action.Arg{workspace}, Help: "Gives the projects that the tracker accounts list, and which OverSire tracks.",
			Run: b.availableProjects},
		{ID: "project.catalogRefresh", Title: "Refresh the project list", Kind: action.Change, Command: "project catalog-refresh",
			Args: []action.Arg{workspace}, Help: "Fetches the projects of a tracker workspace again, or of all.", Run: b.refreshProjects},
		{ID: "project.create", Title: "Make a project", Kind: action.Change, Command: "project create", Run: b.createProject,
			Help: "Makes a project in the ticket store of OverSire and tracks it.", Args: []action.Arg{
				{Name: "key", Type: action.String, Help: "1 to 12 letters and digits. It starts with a letter.", Required: true},
				{Name: "name", Type: action.String, Help: "The project name.", Required: true}}},
		{ID: "project.archive", Title: "Archive a project", Kind: action.Change, Command: "project archive", Run: b.archiveProject,
			Help: "Takes a project of the ticket store out of the lists, or brings it back.", Args: []action.Arg{
				{Name: "project", Type: action.String, Help: "The project key.", Required: true},
				{Name: "on", Type: action.Bool, Help: "False brings the project back. Default true."}}},
		{ID: "project.track", Title: "Track a project", Kind: action.Settings, Command: "project track", Args: project,
			Help: "Adds a project, or all projects of a tracker account, to the tracked projects.", Run: b.pickProject(true)},
		{ID: "project.untrack", Title: "Untrack a project", Kind: action.Settings, Command: "project untrack", Args: project,
			Help: "Removes a project, or all projects of a tracker account, from the tracked projects.", Run: b.pickProject(false)},
		{ID: "repo.available", Title: "List the repos to track", Kind: action.Read, Command: "repo ls --available",
			Args: []action.Arg{owner}, Help: "Gives the repos that the owners list, and which OverSire tracks.", Run: b.availableRepos},
		{ID: "repo.catalogRefresh", Title: "Refresh the repo list", Kind: action.Change, Command: "repo catalog-refresh",
			Args: []action.Arg{owner}, Help: "Fetches the repos of a GitHub owner again, or the owners and all repos.", Run: b.refreshRepos},
		{ID: "repo.track", Title: "Track a repo", Kind: action.Settings, Command: "repo track", Args: repo,
			Help: "Adds a repo, or all repos of an owner, to the tracked repos.", Run: b.pickRepo(true)},
		{ID: "repo.untrack", Title: "Untrack a repo", Kind: action.Settings, Command: "repo untrack", Args: repo,
			Help: "Removes a repo, or all repos of an owner, from the tracked repos.", Run: b.pickRepo(false)},
	}
}

type availableProject struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Tracked bool   `json:"tracked"`
}

type availableRepo struct {
	Repo    string `json:"repo"`
	Tracked bool   `json:"tracked"`
}

type available struct {
	ID        string             `json:"id"`
	Builtin   bool               `json:"builtin,omitempty"` // the ticket store of OverSire
	Projects  []availableProject `json:"projects,omitempty"`
	Repos     []availableRepo    `json:"repos,omitempty"`
	FetchedAt string             `json:"fetchedAt,omitempty"`
	Error     string             `json:"error,omitempty"`
}

func (b *Book) knownWorkspace(id string) error {
	if id != "" && len(b.trackers(id)) == 0 {
		return action.NotAllowed("No workspace %s.", id)
	}
	return nil
}

func (b *Book) availableProjects(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Workspace string `json:"workspace"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if err := b.knownWorkspace(in.Workspace); err != nil {
		return action.Answer{}, err
	}
	s := b.o.Settings.Now().Projects
	trackers := b.trackers("")
	b.mu.Lock()
	defer b.mu.Unlock()
	tracked := map[wire.ProjectRef]bool{}
	for _, p := range b.tracked(s, trackers) {
		tracked[p.Ref] = true
	}
	out := []available{}
	for _, w := range b.workspaces(trackers) {
		if in.Workspace != "" && w.ID != in.Workspace {
			continue
		}
		a := available{ID: w.ID, Error: w.Error, Builtin: slices.Contains(trackers, wire.AccountID{Provider: provider.BuiltinID, ID: w.ID})}
		if !w.FetchedAt.IsZero() {
			a.FetchedAt = w.FetchedAt.Format(time.RFC3339)
		}
		for _, p := range w.Projects {
			a.Projects = append(a.Projects, availableProject{p.Identifier, p.Title, tracked[p.Ref]})
		}
		out = append(out, a)
	}
	return action.Answer{Summary: fmt.Sprintf("%d tracker accounts.", len(out)), Data: map[string]any{"workspaces": out}}, nil
}

func (b *Book) availableRepos(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Owner string `json:"owner"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	s := b.o.Settings.Now().Repos
	b.mu.Lock()
	defer b.mu.Unlock()
	if in.Owner != "" && b.owner(in.Owner) < 0 {
		return action.Answer{}, action.NotAllowed("No owner %s.", in.Owner)
	}
	out := []available{}
	for _, o := range b.cache.Owners {
		if in.Owner != "" && !strings.EqualFold(o.Login, in.Owner) {
			continue
		}
		a := available{ID: o.Login, Error: o.Error}
		if !o.FetchedAt.IsZero() {
			a.FetchedAt = o.FetchedAt.Format(time.RFC3339)
		}
		all := hasFold(s.Orgs, o.Login)
		for _, r := range o.Repos {
			a.Repos = append(a.Repos, availableRepo{r, all || hasFold(s.Repos, r)})
		}
		out = append(out, a)
	}
	return action.Answer{Summary: fmt.Sprintf("%d owners.", len(out)), Data: map[string]any{"owners": out}}, nil
}

func (b *Book) refreshProjects(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Workspace string `json:"workspace"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if err := b.knownWorkspace(in.Workspace); err != nil {
		return action.Answer{}, err
	}
	trackers := b.trackers(in.Workspace)
	n := len(b.workspaces(trackers))
	err := b.readProjects(ctx, trackers)
	b.Publish(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	if n == 1 {
		return action.Answer{Summary: "Fetched 1 workspace."}, nil
	}
	return action.Answer{Summary: fmt.Sprintf("Fetched %d workspaces.", n)}, nil
}

func (b *Book) refreshRepos(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Owner string `json:"owner"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	name := "all owners"
	if in.Owner != "" {
		b.mu.Lock()
		i := b.owner(in.Owner)
		if i >= 0 {
			in.Owner = b.cache.Owners[i].Login
		}
		b.mu.Unlock()
		if i < 0 {
			return action.Answer{}, action.NotAllowed("No owner %s.", in.Owner)
		}
		name = in.Owner
	}
	err := b.readRepos(ctx, in.Owner)
	b.Publish(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "Fetched the repos of " + name + "."}, nil
}

// maker gives the tracker account that makes projects: the ticket store.
func (b *Book) maker(ctx context.Context) (wire.AccountID, provider.ProjectMaker, error) {
	for _, id := range b.trackers("") {
		p, err := b.o.Vendors.Provider(ctx, id)
		if err != nil {
			continue // a linked account with a fault does not stop the ticket store
		}
		if m, ok := p.(provider.ProjectMaker); ok {
			return id, m, nil
		}
	}
	return wire.AccountID{}, nil, action.NotAllowed("No tracker of this daemon makes projects.")
}

// relist reads the projects of an account again and publishes the lists.
func (b *Book) relist(ctx context.Context, id wire.AccountID) error {
	err := b.readProjects(ctx, []wire.AccountID{id})
	b.Publish(ctx)
	return err
}

func (b *Book) createProject(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	account, maker, err := b.maker(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	// Two projects with one key would give two items with one key.
	taken := b.Tracked()
	b.mu.Lock()
	for _, w := range b.workspaces([]wire.AccountID{account}) {
		taken = append(taken, w.Projects...)
	}
	b.mu.Unlock()
	for _, p := range taken {
		if strings.EqualFold(p.Identifier, in.Key) {
			return action.Answer{}, action.NotAllowed("The project %s has the key %s. Use a different key.", p.Title, p.Identifier)
		}
	}
	made, err := maker.CreateProject(ctx, provider.ProjectDraft{Key: in.Key, Name: in.Name})
	if err != nil {
		return action.Answer{}, err
	}
	if err := b.relist(ctx, account); err != nil {
		return action.Answer{}, err
	}
	err = b.edit(ctx, c.Who, settings.Projects, func(v map[string]any) error {
		if !slices.Contains(texts(v["allOf"]), account.ID) {
			v["picked"] = list(append(texts(v["picked"]), made.Ref.StoreKey()))
		}
		return nil
	})
	if err != nil {
		return action.Answer{}, err
	}
	b.Publish(ctx)
	return action.Answer{Summary: "Made and tracked " + made.Identifier + ".", Data: map[string]any{"key": made.Identifier}}, nil
}

func (b *Book) archiveProject(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string `json:"project"`
		On      *bool  `json:"on"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	account, maker, err := b.maker(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	// An archived project is in no list of the catalog, so the tracker gives it.
	projects, err := maker.(provider.Tracker).Projects(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	n := slices.IndexFunc(projects, func(p provider.Project) bool { return strings.EqualFold(p.Identifier, in.Project) })
	if n < 0 {
		return action.Answer{}, action.NotAllowed("The ticket store has no project %s.", in.Project)
	}
	on := in.On == nil || *in.On
	if err := maker.ArchiveProject(ctx, projects[n].Ref, on); err != nil {
		return action.Answer{}, err
	}
	if err := b.relist(ctx, account); err != nil {
		return action.Answer{}, err
	}
	if on {
		return action.Answer{Summary: projects[n].Identifier + " is archived."}, nil
	}
	return action.Answer{Summary: projects[n].Identifier + " is back from the archive."}, nil
}

func (b *Book) pickProject(track bool) func(context.Context, action.Call) (action.Answer, error) {
	return func(ctx context.Context, c action.Call) (action.Answer, error) {
		var in struct {
			Project string `json:"project"`
			Account string `json:"account"`
			All     bool   `json:"all"`
		}
		if err := c.Decode(&in); err != nil {
			return action.Answer{}, err
		}
		account, k, ok := strings.Cut(in.Project, "/")
		switch {
		case in.All && in.Account != "" && in.Project == "":
			return b.pickAccount(ctx, c.Who, in.Account, track)
		case in.All || in.Account != "" || !ok || account == "" || k == "":
			return action.Answer{}, action.NotAllowed("Give the project as account/KEY, or an account with all.")
		}
		k = strings.ToUpper(k)
		trackers := b.trackers("")
		missing := action.NotAllowed("No project %s in %s.", k, account)
		err := b.edit(ctx, c.Who, settings.Projects, func(v map[string]any) error {
			s := settings.ProjectsSettings{Picked: texts(v["picked"]), AllOf: texts(v["allOf"])}
			b.mu.Lock()
			defer b.mu.Unlock()
			var p *wire.ProjectRef
			for _, w := range b.workspaces(trackers) {
				for _, x := range w.Projects {
					if w.ID == account && strings.EqualFold(x.Identifier, k) {
						p = &x.Ref
					}
				}
			}
			if p == nil {
				return missing
			}
			all := slices.Contains(s.AllOf, account)
			if !track {
				switch {
				case all:
					return action.NotAllowed("%s comes with all projects of %s. Untrack them first.", k, account)
				case !slices.Contains(s.Picked, p.StoreKey()):
					return action.NotAllowed("%s is not tracked.", k)
				}
				v["picked"] = list(slices.DeleteFunc(s.Picked, func(x string) bool { return x == p.StoreKey() }))
				return nil
			}
			if all || slices.Contains(s.Picked, p.StoreKey()) {
				return action.NotAllowed("%s is tracked already.", k)
			}
			for _, holder := range b.tracked(s, trackers) {
				if strings.EqualFold(holder.Identifier, k) {
					return action.NotAllowed("%s has the key %s, and %s tracks it.", account, k, holder.Ref.Account.ID)
				}
			}
			v["picked"] = list(append(s.Picked, p.StoreKey()))
			return nil
		})
		return done(err, track, account+"/"+k)
	}
}

func (b *Book) pickAccount(ctx context.Context, who server.Who, account string, track bool) (action.Answer, error) {
	if err := b.knownWorkspace(account); err != nil {
		return action.Answer{}, err
	}
	err := b.edit(ctx, who, settings.Projects, func(v map[string]any) error {
		all := slices.DeleteFunc(texts(v["allOf"]), func(x string) bool { return x == account })
		if track {
			if len(all) != len(texts(v["allOf"])) {
				return action.NotAllowed("All projects of %s are tracked already.", account)
			}
			all = append(all, account)
		}
		v["allOf"] = list(all)
		v["picked"] = list(slices.DeleteFunc(texts(v["picked"]), func(x string) bool { return strings.HasPrefix(x, account+"/") }))
		return nil
	})
	return done(err, track, "all projects of "+account)
}

func (b *Book) pickRepo(track bool) func(context.Context, action.Call) (action.Answer, error) {
	return func(ctx context.Context, c action.Call) (action.Answer, error) {
		var in struct {
			Repo  string `json:"repo"`
			Owner string `json:"owner"`
			All   bool   `json:"all"`
		}
		if err := c.Decode(&in); err != nil {
			return action.Answer{}, err
		}
		login, _, ok := strings.Cut(in.Repo, "/")
		switch {
		case in.All && in.Owner != "" && in.Repo == "":
			login = in.Owner
		case in.All || in.Owner != "" || !ok:
			return action.Answer{}, action.NotAllowed("Give the repo as owner/name, or an owner with all.")
		}
		var listed []string
		b.mu.Lock()
		if i := b.owner(login); i >= 0 {
			login, listed = b.cache.Owners[i].Login, b.cache.Owners[i].Repos
		} else if in.All && track {
			b.mu.Unlock()
			return action.Answer{}, action.NotAllowed("No owner %s.", login)
		}
		b.mu.Unlock()
		repo := in.Repo
		if i := slices.IndexFunc(listed, func(r string) bool { return strings.EqualFold(r, repo) }); i >= 0 {
			repo = listed[i]
		} else if !in.All && track {
			return action.Answer{}, action.NotAllowed("%s is not a repo that %s lists.", repo, login)
		}
		name := repo
		if in.All {
			name = "all repos of " + login
		}
		err := b.edit(ctx, c.Who, settings.Repos, func(v map[string]any) error {
			repos, orgs := texts(v["repos"]), texts(v["orgs"])
			whole := hasFold(orgs, login)
			same := func(x string) bool { return strings.EqualFold(x, repo) }
			switch {
			case in.All:
				if whole && track {
					return action.NotAllowed("All repos of %s are tracked already.", login)
				}
				orgs = slices.DeleteFunc(orgs, func(x string) bool { return strings.EqualFold(x, login) })
				if track {
					orgs = append(orgs, login)
				}
				repos = slices.DeleteFunc(repos, func(x string) bool {
					o, _, _ := strings.Cut(x, "/")
					return strings.EqualFold(o, login)
				})
			case !track && whole:
				return action.NotAllowed("%s comes with all repos of %s. Untrack them first.", repo, login)
			case track && (whole || slices.ContainsFunc(repos, same)):
				return action.NotAllowed("%s is tracked already.", repo)
			case track:
				repos = append(repos, repo)
			case !slices.ContainsFunc(repos, same):
				return action.NotAllowed("%s is not tracked.", repo)
			default:
				repos = slices.DeleteFunc(repos, same)
			}
			slices.SortFunc(repos, fold)
			slices.SortFunc(orgs, fold)
			v["repos"], v["orgs"] = list(repos), list(orgs)
			return nil
		})
		return done(err, track, name)
	}
}

func (b *Book) edit(ctx context.Context, who server.Who, s settings.Section, change func(map[string]any) error) error {
	_, err := b.o.Settings.Edit(ctx, who, s, change)
	return err
}

func done(err error, track bool, name string) (action.Answer, error) {
	switch {
	case err != nil:
		return action.Answer{}, err
	case track:
		return action.Answer{Summary: "Tracked " + name + "."}, nil
	}
	return action.Answer{Summary: "Untracked " + name + "."}, nil
}

func hasFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// texts and list convert the lists of a section value.
func texts(v any) []string {
	in, _ := v.([]any)
	out := []string{}
	for _, e := range in {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func list(s []string) []any {
	out := make([]any, len(s))
	for i, e := range s {
		out[i] = e
	}
	return out
}
