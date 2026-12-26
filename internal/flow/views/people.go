package views

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/tracker/source"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

const (
	peopleProjects = 10
	peopleRepos    = 8
)

// People joins the members of the trackers, the collaborators of the repos and the owner of the group machines.
type People struct {
	b        *twork.Board
	docs     loadedDocs
	repos    repoAdapters
	machines func() []fleet.GroupMember

	mu   sync.Mutex
	kept map[string]twork.MemberList // by store key of the project, or "*" for all
}

func NewPeople(b *twork.Board, d loadedDocs, repos repoAdapters, machines func() []fleet.GroupMember) *People {
	return &People{b: b, docs: d, repos: repos, machines: machines, kept: map[string]twork.MemberList{}}
}

// Actions gives the entries of the table.
func (p *People) Actions() []app.Action {
	return []app.Action{
		{ID: "people.list", Title: "People", Kind: app.ActionRead, Command: "people list", Run: p.list,
			Help: "Lists the people of a project, or of all projects: tracker members, code host collaborators and the owner of the group machines. Use the ids with item.assign.",
			Args: []app.ActionArg{{Name: "project", Type: app.ArgString, Help: "The project identifier, for example OVERSIRE."}}},
		{ID: "people.get", Title: "Person", Kind: app.ActionRead, Command: "people show", Run: p.get,
			Help: "Reads one person: name, login, email when a source has it, the sources and the machines.",
			Args: []app.ActionArg{{Name: "id", Type: app.ArgString, Help: "The person id from people.list."},
				{Name: "login", Type: app.ArgString, Help: "Or the login."}}},
	}
}

func (p *People) list(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	list, err := p.of(ctx, in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: fmt.Sprintf("%d people.", len(list)), Data: list}, nil
}

func (p *People) get(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		ID    string `json:"id"`
		Login string `json:"login"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	list, err := p.of(ctx, "")
	if err != nil {
		return app.Answer{}, err
	}
	n := slices.IndexFunc(list, func(d vendors.PersonDetail) bool { return d.ID == in.ID })
	if n < 0 && in.Login != "" {
		n = slices.IndexFunc(list, func(d vendors.PersonDetail) bool { return d.Login == in.Login })
	}
	if n < 0 {
		return app.Answer{}, app.NotAllowed("No person %s.", cmp.Or(in.ID, in.Login))
	}
	return app.Answer{Summary: list[n].Name, Data: list[n]}, nil
}

// of gives the people of one project, or of all projects for "". A source that fails leaves its people out.
func (p *People) of(ctx context.Context, project string) ([]vendors.PersonDetail, error) {
	all, err := p.b.Projects()
	if err != nil {
		return nil, err
	}
	key, projects := "*", all[:min(len(all), peopleProjects)]
	if project != "" {
		s, err := p.b.Project(project)
		if err != nil {
			return nil, err
		}
		key, projects = s.Summary.Ref.StoreKey(), []twork.Snap{s}
	}
	now := p.b.Options().Now()
	p.mu.Lock()
	kept, ok := p.kept[key]
	p.mu.Unlock()
	if ok && now.Sub(kept.At) < twork.MembersKept {
		return kept.List, nil
	}

	ctx = vendors.WithUser(ctx)
	r := &roster{list: []vendors.PersonDetail{}, logins: map[string]int{}}
	p.members(ctx, r, projects)
	p.collaborators(ctx, r)
	r.machines(p.machines(), all)
	p.mu.Lock()
	p.kept[key] = twork.MemberList{At: now, List: r.list}
	p.mu.Unlock()
	return r.list, nil
}

// members adds the tracker members of the projects.
func (p *People) members(ctx context.Context, r *roster, projects []twork.Snap) {
	for _, s := range projects {
		ref := s.Summary.Ref
		t, err := p.b.Tracker(ctx, ref.Account)
		if err != nil {
			p.b.Options().Log.Warn("people: no tracker", "project", s.Summary.Identifier, "err", err) //nolint:sloglint // the line stays as it was
			continue
		}
		reader, ok := t.(source.SettingsReader)
		if !ok {
			continue
		}
		set, err := reader.Settings(ctx, ref)
		if err != nil {
			p.b.Options().Log.Warn("people: no members", "project", s.Summary.Identifier, "err", err) //nolint:sloglint // the line stays as it was
		}
		for _, m := range set.Members {
			r.add(m.Person, ref.Account)
		}
	}
}

// collaborators adds the collaborators of the first tracked repos.
func (p *People) collaborators(ctx context.Context, r *roster) {
	repos := p.docs.TrackedRepos(p.b.Options().Settings.Now())
	for _, repo := range repos[:min(len(repos), peopleRepos)] {
		h, ok := p.repos.Host(repo)
		if !ok {
			continue
		}
		lister, ok := h.(code.CollaboratorLister)
		if !ok {
			continue
		}
		found, err := lister.Collaborators(ctx, h.RepoRef(repo))
		if err != nil {
			p.b.Options().Log.Warn("people: no collaborators", "repo", repo, "err", err) //nolint:sloglint // the line stays as it was
		}
		for _, c := range found {
			r.add(c, h.Account())
		}
	}
}

// roster is a list of people. One login from many sources is one person.
type roster struct {
	list   []vendors.PersonDetail
	logins map[string]int // the place in list of each login, in lower case
}

// add joins a person of a source. The first entry gives the id and the name.
func (r *roster) add(p vendors.PersonRef, account vendors.AccountID) {
	login, source := strings.ToLower(strings.TrimSpace(p.Login)), account.Provider+":"+account.ID
	n, ok := r.logins[login]
	if !ok || login == "" {
		r.logins[login] = len(r.list)
		r.list = append(r.list, vendors.PersonDetail{ID: p.ID, Name: p.Name, Login: p.Login, Sources: []string{source}})
	} else if !slices.Contains(r.list[n].Sources, source) {
		r.list[n].Sources = append(r.list[n].Sources, source)
	}
}

// machines adds the group machines: they are the machines of the developer, whose name the projects give.
func (r *roster) machines(members []fleet.GroupMember, projects []twork.Snap) {
	var machines []string
	for _, m := range members {
		machines = append(machines, m.Machine)
	}
	if len(machines) == 0 {
		return
	}
	me := ""
	for _, s := range projects {
		me = cmp.Or(me, s.Me)
	}
	if n := slices.IndexFunc(r.list, func(d vendors.PersonDetail) bool { return me != "" && strings.EqualFold(d.Name, me) }); n >= 0 {
		r.list[n].Machines, r.list[n].Sources = machines, append(r.list[n].Sources, "machines")
	} else {
		r.list = append(r.list, vendors.PersonDetail{ID: "me", Name: cmp.Or(me, "You"), Sources: []string{"machines"}, Machines: machines})
	}
}
