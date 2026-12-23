package plane

import (
	"cmp"
	"context"
	"slices"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

func role(m memberRow) string {
	switch {
	case m.RoleSlug != "":
		return m.RoleSlug
	case m.Role >= 20:
		return "admin"
	case m.Role >= 15:
		return "member"
	case m.Role > 0:
		return "guest"
	}
	return ""
}

// projectMembers gives the members of one project, without bots.
func (t *tracker) projectMembers(ctx context.Context, p wire.ProjectRef) ([]provider.ProjectMember, error) {
	list, err := t.api.list(ctx, t.projectPath(p)+"members/", nil, 1000, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[memberRow](list)
	if err != nil {
		return nil, err
	}
	out := []provider.ProjectMember{}
	for _, m := range found {
		if u := m.user(); u.ID != "" && !u.IsBot {
			person := wire.PersonRef{ID: string(u.ID), Name: u.name(), Login: u.DisplayName}
			out = append(out, provider.ProjectMember{Person: person, Role: role(m)})
		}
	}
	return out, nil
}

func (t *tracker) Settings(ctx context.Context, p wire.ProjectRef) (provider.ProjectSettings, error) {
	none := provider.ProjectSettings{}
	r, err := t.projectRow(ctx, p)
	if err != nil {
		return none, err
	}
	statuses, err := t.Statuses(ctx, p)
	if err != nil {
		return none, err
	}
	labels, err := t.Labels(ctx, p)
	if err != nil {
		return none, err
	}
	members, err := t.projectMembers(ctx, p)
	if err != nil {
		return none, err
	}
	var names map[string]string
	if len(members) == 0 {
		d, err := t.directory(ctx)
		if err != nil {
			return none, err
		}
		names = d.names
	}
	person := func(id ref) *wire.PersonRef {
		if id == "" {
			return nil
		}
		i := slices.IndexFunc(members, func(m provider.ProjectMember) bool { return m.Person.ID == string(id) })
		if i >= 0 {
			return &members[i].Person
		}
		return &wire.PersonRef{ID: string(id), Name: cmp.Or(names[string(id)], string(id))}
	}
	out := provider.ProjectSettings{
		Key: r.Identifier, Description: r.Description, Logo: r.logo(), Lead: person(r.Lead),
		DefaultAssignee: person(r.DefaultAssignee), Statuses: statuses, Labels: labels, Members: members,
		Features: map[string]bool{
			"iterations": r.CycleView, "modules": r.ModuleView != nil && *r.ModuleView, "intake": r.IntakeView,
			"pages": r.PageView, "timeTracking": r.TimeTracking, "estimates": r.Estimate != "",
		},
		ReadOnlyFeatures: []string{"estimates"},
	}
	if r.Name != nil {
		out.Name = *r.Name
	}
	if r.DescriptionHTML != "" {
		out.Description = markdown(r.DescriptionHTML, func(string) string { return "" })
	}
	if r.Network != nil {
		out.Visibility = "private"
		if *r.Network == 2 {
			out.Visibility = "public"
		}
	}
	for _, o := range provider.Priorities {
		out.Priorities = append(out.Priorities, o.ID)
	}
	return out, nil
}
