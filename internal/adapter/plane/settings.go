package plane

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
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
func (t *tracker) projectMembers(ctx context.Context, p vendors.ProjectRef) ([]source.ProjectMember, error) {
	list, err := t.api.list(ctx, t.projectPath(p)+"members/", nil, 1000, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[memberRow](list)
	if err != nil {
		return nil, err
	}
	out := []source.ProjectMember{}
	for _, m := range found {
		if u := m.user(); u.ID != "" && !u.IsBot {
			person := vendors.PersonRef{ID: string(u.ID), Name: u.name(), Login: u.DisplayName}
			out = append(out, source.ProjectMember{Person: person, Role: role(m)})
		}
	}
	return out, nil
}

func (t *tracker) Settings(ctx context.Context, p vendors.ProjectRef) (source.ProjectSettings, error) {
	none := source.ProjectSettings{}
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
	person := func(id ref) *vendors.PersonRef {
		if id == "" {
			return nil
		}
		i := slices.IndexFunc(members, func(m source.ProjectMember) bool { return m.Person.ID == string(id) })
		if i >= 0 {
			return &members[i].Person
		}
		return &vendors.PersonRef{ID: string(id), Name: cmp.Or(names[string(id)], string(id))}
	}
	out := source.ProjectSettings{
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
	for _, o := range source.Priorities {
		out.Priorities = append(out.Priorities, o.ID)
	}
	return out, nil
}

// The estimate is a scheme id, not a switch, so it has no key here.
var featureKeys = map[string]string{ //nolint:gochecknoglobals // a fixed table that no code changes
	"iterations": "cycle_view", "modules": "module_view", "intake": "intake_view",
	"pages": "page_view", "timeTracking": "is_time_tracking_enabled",
}

func (t *tracker) EditableSettings() []source.SettingsField {
	return []source.SettingsField{"name", "description", "logo", "lead", "defaultAssignee", "visibility", "features", "labels"}
}

// logoProps is the reverse of projectRow.logo. Plane has no image logos.
func logoProps(l source.ProjectLogo) (map[string]any, error) {
	switch l.Kind {
	case "":
		return map[string]any{}, nil
	case "emoji":
		var points []string
		for _, r := range l.Value {
			points = append(points, strconv.Itoa(int(r)))
		}
		return map[string]any{"in_use": "emoji", "emoji": map[string]string{"value": strings.Join(points, "-")}}, nil
	case "icon":
		icon := map[string]string{"name": l.Value}
		if l.Color != "" {
			icon["color"] = l.Color
		}
		return map[string]any{"in_use": "icon", "icon": icon}, nil
	}
	return nil, vendors.Unsupported(source.CapProjectSettingsEdit)
}

func settingsBody(patch source.SettingsPatch) (map[string]any, error) {
	body := map[string]any{}
	if patch.Name != nil {
		body["name"] = *patch.Name
	}
	if patch.Description != nil {
		body["description_html"] = html(*patch.Description)
	}
	if patch.Logo != nil {
		props, err := logoProps(*patch.Logo)
		if err != nil {
			return nil, err
		}
		body["logo_props"] = props
	}
	if patch.Lead != nil {
		body["project_lead"] = orNull(*patch.Lead)
	}
	if patch.DefaultAssignee != nil {
		body["default_assignee"] = orNull(*patch.DefaultAssignee)
	}
	if patch.Visibility != nil {
		network := 0
		if *patch.Visibility == "public" {
			network = 2
		}
		body["network"] = network
	}
	for feature, on := range patch.Features {
		if key, ok := featureKeys[feature]; ok {
			body[key] = on
		} else if feature == "estimates" && !on {
			body["estimate"] = nil
		}
	}
	return body, nil
}

func (t *tracker) UpdateSettings(ctx context.Context, p vendors.ProjectRef, patch source.SettingsPatch) error {
	body, err := settingsBody(patch)
	if err != nil {
		return err
	}
	if len(body) > 0 {
		defer func() {
			t.dropIndex(p.ID)
			t.with(p.ID, func(s *project) { s.modulesOn = cached[bool]{} }) // the patch can switch Modules
		}()
		if err := t.patch(ctx, t.projectPath(p), body); err != nil {
			return err
		}
	}
	for _, l := range patch.NewLabels {
		if _, err := t.CreateLabel(ctx, p, l.Name, l.Color); err != nil {
			return err
		}
	}
	return nil
}

// hookScopes: Plane takes exact event names, not patterns.
var hookScopes = []string{"project.created", "project.updated", "project.archived", "project.deleted", //nolint:gochecknoglobals // a fixed table that no code changes
	"workitem.created", "workitem.updated", "workitem.archived", "workitem.deleted",
	"workitem.comment.created", "workitem.comment.updated", "workitem.comment.deleted"}

// Only an admin of the workspace can use the webhooks.
func (t *tracker) hooksPath() string { return t.api.v2() + "/webhooks/" }

func (t *tracker) Webhooks(ctx context.Context) ([]vendors.Webhook, error) {
	page, err := t.api.page(ctx, t.hooksPath(), nil)
	if err != nil {
		return nil, err
	}
	out := []vendors.Webhook{}
	for _, data := range page.Results {
		var r struct {
			ID     ref    `json:"id"`
			URL    string `json:"url"`
			Active bool   `json:"is_active"`
		}
		if json.Unmarshal(data, &r) != nil {
			return nil, vendors.Decoding("a Plane webhook has a wrong type")
		}
		if r.ID != "" && r.URL != "" {
			out = append(out, vendors.Webhook{ID: string(r.ID), URL: r.URL, Active: r.Active})
		}
	}
	return out, nil
}

// RegisterWebhook: Plane shows the secret only in this answer.
func (t *tracker) RegisterWebhook(ctx context.Context, address string) (vendors.Webhook, error) {
	body := map[string]any{"name": "OverSire relay", "url": address, "is_active": true,
		"content_type": "application/json", "scopes": hookScopes}
	var r struct {
		ID     ref    `json:"id"`
		Secret string `json:"secret_key"`
	}
	if err := t.api.send(ctx, http.MethodPost, t.hooksPath(), url.Values{"fields": {"all"}}, body, &r); err != nil {
		return vendors.Webhook{}, err
	}
	if r.ID == "" || r.Secret == "" {
		return vendors.Webhook{}, vendors.Decoding("Plane gave no secret for the new webhook")
	}
	return vendors.Webhook{ID: string(r.ID), URL: address, Secret: r.Secret, Active: true}, nil
}

func (t *tracker) UnregisterWebhook(ctx context.Context, id string) error {
	err := t.delete(ctx, t.hooksPath()+id+"/")
	if errors.Is(err, vendors.ErrNotFound) {
		return nil
	}
	return err
}
