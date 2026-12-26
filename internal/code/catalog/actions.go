package catalog

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// Actions gives the entries of the table that list and choose the projects and repos.
func (b *Book) Actions() []app.Action {
	workspace := app.ActionArg{Name: "workspace", Type: app.ArgString, Help: "The tracker account id. Leave out for all."}
	owner := app.ActionArg{Name: "owner", Type: app.ArgString, Help: "The owner login. Leave out for all."}
	all := app.ActionArg{Name: "all", Type: app.ArgBool, Help: "All of the account or the owner, also new ones."}
	project := []app.ActionArg{
		{Name: "project", Type: app.ArgString, Help: "The project as account/KEY."},
		{Name: "account", Type: app.ArgString, Help: "The tracker account id, with all."}, all}
	repo := []app.ActionArg{
		{Name: "repo", Type: app.ArgString, Help: "The repo as owner/name."},
		{Name: "owner", Type: app.ArgString, Help: "The owner login, with all."}, all}
	return []app.Action{
		{ID: "project.available", Title: "List the projects to track", Kind: app.ActionRead, Command: "project ls --available",
			Args: []app.ActionArg{workspace}, Help: "Gives the projects that the tracker accounts list, and which OverSire tracks.",
			Run: b.availableProjects},
		{ID: "project.catalogRefresh", Title: "Refresh the project list", Kind: app.ActionChange, Command: "project catalog-refresh",
			Args: []app.ActionArg{workspace}, Help: "Fetches the projects of a tracker workspace again, or of all.", Run: b.refreshProjects},
		{ID: "project.create", Title: "Make a project", Kind: app.ActionChange, Command: "project create", Run: b.createProject,
			Help: "Makes a project in the ticket store of OverSire and tracks it.", Args: []app.ActionArg{
				{Name: "key", Type: app.ArgString, Help: "1 to 12 letters and digits. It starts with a letter.", Required: true},
				{Name: "name", Type: app.ArgString, Help: "The project name.", Required: true}}},
		{ID: "project.archive", Title: "Archive a project", Kind: app.ActionChange, Command: "project archive", Run: b.archiveProject,
			Help: "Takes a project of the ticket store out of the lists, or brings it back.", Args: []app.ActionArg{
				{Name: "project", Type: app.ArgString, Help: "The project key.", Required: true},
				{Name: "on", Type: app.ArgBool, Help: "False brings the project back. Default true."}}},
		{ID: "project.track", Title: "Track a project", Kind: app.ActionSettings, Command: "project track", Args: project,
			Help: "Adds a project, or all projects of a tracker account, to the tracked projects.", Run: b.pickProject(true)},
		{ID: "project.untrack", Title: "Untrack a project", Kind: app.ActionSettings, Command: "project untrack", Args: project,
			Help: "Removes a project, or all projects of a tracker account, from the tracked projects.", Run: b.pickProject(false)},
		{ID: "repo.available", Title: "List the repos to track", Kind: app.ActionRead, Command: "repo ls --available",
			Args: []app.ActionArg{owner}, Help: "Gives the repos that the owners list, and which OverSire tracks.", Run: b.availableRepos},
		{ID: "repo.catalogRefresh", Title: "Refresh the repo list", Kind: app.ActionChange, Command: "repo catalog-refresh",
			Args: []app.ActionArg{owner}, Help: "Fetches the repos of a GitHub owner again, or the owners and all repos.", Run: b.refreshRepos},
		{ID: "repo.track", Title: "Track a repo", Kind: app.ActionSettings, Command: "repo track", Args: repo,
			Help: "Adds a repo, or all repos of an owner, to the tracked repos.", Run: b.pickRepo(true)},
		{ID: "repo.untrack", Title: "Untrack a repo", Kind: app.ActionSettings, Command: "repo untrack", Args: repo,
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
		return app.NotAllowed("No workspace %s.", id)
	}
	return nil
}

func (b *Book) availableProjects(_ context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Workspace string `json:"workspace"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	if err := b.knownWorkspace(in.Workspace); err != nil {
		return app.Answer{}, err
	}
	s := b.o.Settings.Now().Projects
	trackers := b.trackers("")
	b.mu.Lock()
	defer b.mu.Unlock()
	tracked := map[vendors.ProjectRef]bool{}
	for _, p := range b.tracked(s, trackers) {
		tracked[p.Ref] = true
	}
	out := []available{}
	for _, w := range b.workspaces(trackers) {
		if in.Workspace != "" && w.ID != in.Workspace {
			continue
		}
		a := available{ID: w.ID, Error: w.Error, Builtin: slices.Contains(trackers, vendors.AccountID{Provider: vendors.BuiltinID, ID: w.ID})}
		if !w.FetchedAt.IsZero() {
			a.FetchedAt = w.FetchedAt.Format(time.RFC3339)
		}
		for _, p := range w.Projects {
			a.Projects = append(a.Projects, availableProject{p.Identifier, p.Title, tracked[p.Ref]})
		}
		out = append(out, a)
	}
	return app.Answer{Summary: fmt.Sprintf("%d tracker accounts.", len(out)), Data: map[string]any{"workspaces": out}}, nil
}

func (b *Book) availableRepos(_ context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Owner string `json:"owner"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s := b.o.Settings.Now().Repos
	b.mu.Lock()
	defer b.mu.Unlock()
	if in.Owner != "" && b.owner(in.Owner) < 0 {
		return app.Answer{}, app.NotAllowed("No owner %s.", in.Owner)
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
	return app.Answer{Summary: fmt.Sprintf("%d owners.", len(out)), Data: map[string]any{"owners": out}}, nil
}

func (b *Book) refreshProjects(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Workspace string `json:"workspace"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	if err := b.knownWorkspace(in.Workspace); err != nil {
		return app.Answer{}, err
	}
	trackers := b.trackers(in.Workspace)
	n := len(b.workspaces(trackers))
	err := b.readProjects(ctx, trackers)
	b.Publish(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	if n == 1 {
		return app.Answer{Summary: "Fetched 1 workspace."}, nil
	}
	return app.Answer{Summary: fmt.Sprintf("Fetched %d workspaces.", n)}, nil
}

func (b *Book) refreshRepos(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Owner string `json:"owner"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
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
			return app.Answer{}, app.NotAllowed("No owner %s.", in.Owner)
		}
		name = in.Owner
	}
	err := b.readRepos(ctx, in.Owner)
	b.Publish(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: "Fetched the repos of " + name + "."}, nil
}

// maker gives the tracker account that makes projects: the ticket store.
func (b *Book) maker(ctx context.Context) (vendors.AccountID, source.ProjectMaker, error) {
	for _, id := range b.trackers("") {
		p, err := b.o.Vendors.Provider(ctx, id)
		if err != nil {
			continue // a linked account with a fault does not stop the ticket store
		}
		if m, ok := p.(source.ProjectMaker); ok {
			return id, m, nil
		}
	}
	return vendors.AccountID{}, nil, app.NotAllowed("No tracker of this daemon makes projects.")
}

// relist reads the projects of an account again and publishes the lists.
func (b *Book) relist(ctx context.Context, id vendors.AccountID) error {
	err := b.readProjects(ctx, []vendors.AccountID{id})
	b.Publish(ctx)
	return err
}

func (b *Book) createProject(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	account, maker, err := b.maker(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	// Two projects with one key would give two items with one key.
	taken := b.Tracked()
	b.mu.Lock()
	for _, w := range b.workspaces([]vendors.AccountID{account}) {
		taken = append(taken, w.Projects...)
	}
	b.mu.Unlock()
	for _, p := range taken {
		if strings.EqualFold(p.Identifier, in.Key) {
			return app.Answer{}, app.NotAllowed("The project %s has the key %s. Use a different key.", p.Title, p.Identifier)
		}
	}
	made, err := maker.CreateProject(ctx, source.ProjectDraft{Key: in.Key, Name: in.Name})
	if err != nil {
		return app.Answer{}, err
	}
	if err := b.relist(ctx, account); err != nil {
		return app.Answer{}, err
	}
	err = b.edit(ctx, c.Who, settings.Projects, func(v map[string]any) error {
		if !slices.Contains(texts(v["allOf"]), account.ID) {
			v["picked"] = list(append(texts(v["picked"]), made.Ref.StoreKey()))
		}
		return nil
	})
	if err != nil {
		return app.Answer{}, err
	}
	b.Publish(ctx)
	return app.Answer{Summary: "Made and tracked " + made.Identifier + ".", Data: map[string]any{"key": made.Identifier}}, nil
}

func (b *Book) archiveProject(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string `json:"project"`
		On      *bool  `json:"on"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	account, maker, err := b.maker(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	// An archived project is in no list of the catalog, so the tracker gives it.
	projects, err := maker.(source.Tracker).Projects(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	n := slices.IndexFunc(projects, func(p source.Project) bool { return strings.EqualFold(p.Identifier, in.Project) })
	if n < 0 {
		return app.Answer{}, app.NotAllowed("The ticket store has no project %s.", in.Project)
	}
	on := in.On == nil || *in.On
	if err := maker.ArchiveProject(ctx, projects[n].Ref, on); err != nil {
		return app.Answer{}, err
	}
	if err := b.relist(ctx, account); err != nil {
		return app.Answer{}, err
	}
	if on {
		return app.Answer{Summary: projects[n].Identifier + " is archived."}, nil
	}
	return app.Answer{Summary: projects[n].Identifier + " is back from the archive."}, nil
}

func (b *Book) pickProject(track bool) func(context.Context, app.Call) (app.Answer, error) {
	return func(ctx context.Context, c app.Call) (app.Answer, error) {
		var in struct {
			Project string `json:"project"`
			Account string `json:"account"`
			All     bool   `json:"all"`
		}
		if err := c.Decode(&in); err != nil {
			return app.Answer{}, err
		}
		account, k, ok := strings.Cut(in.Project, "/")
		switch {
		case in.All && in.Account != "" && in.Project == "":
			return b.pickAccount(ctx, c.Who, in.Account, track)
		case in.All || in.Account != "" || !ok || account == "" || k == "":
			return app.Answer{}, app.NotAllowed("Give the project as account/KEY, or an account with all.")
		}
		k = strings.ToUpper(k)
		trackers := b.trackers("")
		err := b.edit(ctx, c.Who, settings.Projects, func(v map[string]any) error {
			return b.setPick(v, trackers, account, k, track)
		})
		return done(err, track, account+"/"+k)
	}
}

// setPick tracks or untracks one project in a value of the projects settings.
func (b *Book) setPick(v map[string]any, trackers []vendors.AccountID, account, k string, track bool) error {
	s := settings.ProjectsSettings{Picked: texts(v["picked"]), AllOf: texts(v["allOf"])}
	b.mu.Lock()
	defer b.mu.Unlock()
	var p *vendors.ProjectRef
	for _, w := range b.workspaces(trackers) {
		for _, x := range w.Projects {
			if w.ID == account && strings.EqualFold(x.Identifier, k) {
				p = &x.Ref
			}
		}
	}
	if p == nil {
		return app.NotAllowed("No project %s in %s.", k, account)
	}
	all := slices.Contains(s.AllOf, account)
	if !track {
		switch {
		case all:
			return app.NotAllowed("%s comes with all projects of %s. Untrack them first.", k, account)
		case !slices.Contains(s.Picked, p.StoreKey()):
			return app.NotAllowed("%s is not tracked.", k)
		}
		v["picked"] = list(slices.DeleteFunc(s.Picked, func(x string) bool { return x == p.StoreKey() }))
		return nil
	}
	if all || slices.Contains(s.Picked, p.StoreKey()) {
		return app.NotAllowed("%s is tracked already.", k)
	}
	for _, holder := range b.tracked(s, trackers) {
		if strings.EqualFold(holder.Identifier, k) {
			return app.NotAllowed("%s has the key %s, and %s tracks it.", account, k, holder.Ref.Account.ID)
		}
	}
	v["picked"] = list(append(s.Picked, p.StoreKey()))
	return nil
}

func (b *Book) pickAccount(ctx context.Context, who event.Actor, account string, track bool) (app.Answer, error) {
	if err := b.knownWorkspace(account); err != nil {
		return app.Answer{}, err
	}
	err := b.edit(ctx, who, settings.Projects, func(v map[string]any) error {
		all := slices.DeleteFunc(texts(v["allOf"]), func(x string) bool { return x == account })
		if track {
			if len(all) != len(texts(v["allOf"])) {
				return app.NotAllowed("All projects of %s are tracked already.", account)
			}
			all = append(all, account)
		}
		v["allOf"] = list(all)
		v["picked"] = list(slices.DeleteFunc(texts(v["picked"]), func(x string) bool { return strings.HasPrefix(x, account+"/") }))
		return nil
	})
	return done(err, track, "all projects of "+account)
}

func (b *Book) pickRepo(track bool) func(context.Context, app.Call) (app.Answer, error) {
	return func(ctx context.Context, c app.Call) (app.Answer, error) {
		var in struct {
			Repo  string `json:"repo"`
			Owner string `json:"owner"`
			All   bool   `json:"all"`
		}
		if err := c.Decode(&in); err != nil {
			return app.Answer{}, err
		}
		login, repo, err := b.listed(in.Repo, in.Owner, in.All, track)
		if err != nil {
			return app.Answer{}, err
		}
		name := repo
		if in.All {
			name = "all repos of " + login
		}
		err = b.edit(ctx, c.Who, settings.Repos, func(v map[string]any) error {
			return setRepos(v, login, repo, in.All, track)
		})
		return done(err, track, name)
	}
}

// listed checks the args of a repo pick and gives the owner and the repo with the case of the lists.
func (b *Book) listed(repo, owner string, all, track bool) (string, string, error) {
	login, _, ok := strings.Cut(repo, "/")
	switch {
	case all && owner != "" && repo == "":
		login = owner
	case all || owner != "" || !ok:
		return "", "", app.NotAllowed("Give the repo as owner/name, or an owner with all.")
	}
	var repos []string
	b.mu.Lock()
	if i := b.owner(login); i >= 0 {
		login, repos = b.cache.Owners[i].Login, b.cache.Owners[i].Repos
	} else if all && track {
		b.mu.Unlock()
		return "", "", app.NotAllowed("No owner %s.", login)
	}
	b.mu.Unlock()
	if i := slices.IndexFunc(repos, func(r string) bool { return strings.EqualFold(r, repo) }); i >= 0 {
		repo = repos[i]
	} else if !all && track {
		return "", "", app.NotAllowed("%s is not a repo that %s lists.", repo, login)
	}
	return login, repo, nil
}

// setRepos tracks or untracks a repo, or all repos of an owner, in a value of the repos settings.
func setRepos(v map[string]any, login, repo string, all, track bool) error {
	repos, orgs := texts(v["repos"]), texts(v["orgs"])
	whole := hasFold(orgs, login)
	same := func(x string) bool { return strings.EqualFold(x, repo) }
	switch {
	case all:
		if whole && track {
			return app.NotAllowed("All repos of %s are tracked already.", login)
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
		return app.NotAllowed("%s comes with all repos of %s. Untrack them first.", repo, login)
	case track && (whole || slices.ContainsFunc(repos, same)):
		return app.NotAllowed("%s is tracked already.", repo)
	case track:
		repos = append(repos, repo)
	case !slices.ContainsFunc(repos, same):
		return app.NotAllowed("%s is not tracked.", repo)
	default:
		repos = slices.DeleteFunc(repos, same)
	}
	slices.SortFunc(repos, fold)
	slices.SortFunc(orgs, fold)
	v["repos"], v["orgs"] = list(repos), list(orgs)
	return nil
}

func (b *Book) edit(ctx context.Context, who event.Actor, s settings.Section, change func(map[string]any) error) error {
	_, err := b.o.Settings.Edit(ctx, who, s, change)
	return err
}

func done(err error, track bool, name string) (app.Answer, error) {
	switch {
	case err != nil:
		return app.Answer{}, err
	case track:
		return app.Answer{Summary: "Tracked " + name + "."}, nil
	}
	return app.Answer{Summary: "Untracked " + name + "."}, nil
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
