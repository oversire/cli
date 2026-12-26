package work

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/oversire/cli/action"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	peopleProjects = 10
	peopleRepos    = 8
)

// People joins the members of the trackers, the collaborators of the repos and the owner of the group machines.
type People struct {
	b        *twork.Board
	docs     *docs.Book
	repos    Repos
	machines func() []wire.GroupMember

	mu   sync.Mutex
	kept map[string]twork.MemberList // by store key of the project, or "*" for all
}

func NewPeople(b *twork.Board, d *docs.Book, repos Repos, machines func() []wire.GroupMember) *People {
	return &People{b: b, docs: d, repos: repos, machines: machines, kept: map[string]twork.MemberList{}}
}

// Actions gives the entries of the table.
func (p *People) Actions() []action.Spec {
	return []action.Spec{
		{ID: "people.list", Title: "People", Kind: action.Read, Command: "people list", Run: p.list,
			Help: "Lists the people of a project, or of all projects: tracker members, code host collaborators and the owner of the group machines. Use the ids with item.assign.",
			Args: []action.Arg{{Name: "project", Type: action.String, Help: "The project identifier, for example OVERSIRE."}}},
		{ID: "people.get", Title: "Person", Kind: action.Read, Command: "people show", Run: p.get,
			Help: "Reads one person: name, login, email when a source has it, the sources and the machines.",
			Args: []action.Arg{{Name: "id", Type: action.String, Help: "The person id from people.list."},
				{Name: "login", Type: action.String, Help: "Or the login."}}},
	}
}

func (p *People) list(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	list, err := p.of(ctx, in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("%d people.", len(list)), Data: list}, nil
}

func (p *People) get(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		ID    string `json:"id"`
		Login string `json:"login"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	list, err := p.of(ctx, "")
	if err != nil {
		return action.Answer{}, err
	}
	n := slices.IndexFunc(list, func(d wire.PersonDetail) bool { return d.ID == in.ID })
	if n < 0 && in.Login != "" {
		n = slices.IndexFunc(list, func(d wire.PersonDetail) bool { return d.Login == in.Login })
	}
	if n < 0 {
		return action.Answer{}, action.NotAllowed("No person %s.", cmp.Or(in.ID, in.Login))
	}
	return action.Answer{Summary: list[n].Name, Data: list[n]}, nil
}

// of gives the people of one project, or of all projects for "". A source that fails leaves its people out.
func (p *People) of(ctx context.Context, project string) ([]wire.PersonDetail, error) {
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

	ctx = provider.WithUser(ctx)
	r := &roster{list: []wire.PersonDetail{}, logins: map[string]int{}}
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
			p.b.Options().Log.Warn("people: no tracker", "project", s.Summary.Identifier, "err", err)
			continue
		}
		reader, ok := t.(provider.SettingsReader)
		if !ok {
			continue
		}
		set, err := reader.Settings(ctx, ref)
		if err != nil {
			p.b.Options().Log.Warn("people: no members", "project", s.Summary.Identifier, "err", err)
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
		lister, ok := h.(provider.CollaboratorLister)
		if !ok {
			continue
		}
		found, err := lister.Collaborators(ctx, h.RepoRef(repo))
		if err != nil {
			p.b.Options().Log.Warn("people: no collaborators", "repo", repo, "err", err)
		}
		for _, c := range found {
			r.add(c, h.Account())
		}
	}
}

// roster is a list of people. One login from many sources is one person.
type roster struct {
	list   []wire.PersonDetail
	logins map[string]int // the place in list of each login, in lower case
}

// add joins a person of a source. The first entry gives the id and the name.
func (r *roster) add(p wire.PersonRef, account wire.AccountID) {
	login, source := strings.ToLower(strings.TrimSpace(p.Login)), account.Provider+":"+account.ID
	n, ok := r.logins[login]
	if !ok || login == "" {
		r.logins[login] = len(r.list)
		r.list = append(r.list, wire.PersonDetail{ID: p.ID, Name: p.Name, Login: p.Login, Sources: []string{source}})
	} else if !slices.Contains(r.list[n].Sources, source) {
		r.list[n].Sources = append(r.list[n].Sources, source)
	}
}

// machines adds the group machines: they are the machines of the developer, whose name the projects give.
func (r *roster) machines(members []wire.GroupMember, projects []twork.Snap) {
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
	if n := slices.IndexFunc(r.list, func(d wire.PersonDetail) bool { return me != "" && strings.EqualFold(d.Name, me) }); n >= 0 {
		r.list[n].Machines, r.list[n].Sources = machines, append(r.list[n].Sources, "machines")
	} else {
		r.list = append(r.list, wire.PersonDetail{ID: "me", Name: cmp.Or(me, "You"), Sources: []string{"machines"}, Machines: machines})
	}
}
