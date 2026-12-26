package work

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

var settingsLabels = map[provider.SettingsField]string{
	"name": "name", "description": "description", "logo": "logo", "lead": "lead", "defaultAssignee": "default assignee",
	"visibility": "visibility", "features": "features", "labels": "labels",
}

var projectFeatures = []string{"iterations", "modules", "intake", "pages", "estimates", "timeTracking"}

// ProjectWrites changes the facts of loaded projects: at their tracker, or in the home store (OVERSIRE-1266).
type ProjectWrites struct{ b *Board }

func NewProjectWrites(b *Board) *ProjectWrites { return &ProjectWrites{b} }

// Actions gives the entries of the table.
func (w *ProjectWrites) Actions() []action.Spec {
	required := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help, Required: true}
	}
	project := required("project", action.String, "The project identifier, for example OVERSIRE.")
	spec := func(id, title, command, help string, run itemRun, args ...action.Arg) action.Spec {
		return action.Spec{ID: id, Title: title, Kind: action.Change, Command: command, Help: help,
			Args: append([]action.Arg{project}, args...), Run: w.b.whole("", run)}
	}
	return []action.Spec{
		spec("project.setNorthStar", "Set north star", "project north-star",
			fmt.Sprintf("Sets the north star of a project: 1 to %d characters.", maxMemoryText), w.setNorthStar,
			required("text", action.String, "The north star text.")),
		spec("project.updateSettings", "Update project settings", "project settings", "Changes the settings of a project in its tracker: "+
			"name, description, logo, lead, default assignee, visibility, features or new labels.", w.updateSettings,
			required("patch", action.Object, "The change: ProjectSettingsPatch. A missing key stays as it is. A null clears the logo, the lead or the default assignee.")),
		spec("project.addLabel", "Add label", "project labels", "Makes a label in the tracker project. Returns {id}.", w.addLabel,
			required("name", action.String, "The label name."),
			action.Arg{Name: "color", Type: action.String, Help: "The color. Default #3B82F6."}),
		spec("project.addStatus", "Add status", "project statuses", "Makes a status in a project.", w.addStatus,
			required("name", action.String, "The status name."),
			required("group", action.String, "backlog, unstarted, started, completed or cancelled.")),
		spec("project.refresh", "Refresh project", "project refresh", "Loads a project again from the tracker.", w.refresh),
		{ID: "project.trackerSettings", Title: "Project settings in the tracker", Kind: action.Read, Command: "project settings",
			Help: "Gives the settings of a project in its tracker, and the fields that OverSire can change.",
			Args: []action.Arg{project}, Run: w.trackerSettings},
		{ID: "project.memory", Title: "Project memory", Kind: action.Read, Command: "project memory",
			Help: "Gives the facts of a project that the AI jobs read.", Args: []action.Arg{project}, Run: w.memory},
		spec("project.setMemory", "Set a fact", "project memory",
			fmt.Sprintf("Adds a fact of a project, or changes the fact of id: 1 to %d characters.", maxMemoryText), w.setMemory,
			required("text", action.String, "The fact."), action.Arg{Name: "id", Type: action.String, Help: "The id of the fact to change."}),
		spec("project.removeMemory", "Delete a fact", "project memory", "Deletes a fact of a project.", w.removeMemory,
			required("id", action.String, "The id of the fact.")),
	}
}

// open decodes the args into in and finds the project of the name.
func (w *ProjectWrites) open(c action.Call, in any, name *string) (Snap, error) {
	if err := c.Decode(in); err != nil {
		return Snap{}, err
	}
	return w.b.Project(*name)
}

// changed writes the row of a change of the settings of a project.
func (w *ProjectWrites) changed(ctx context.Context, who server.Who, s Snap, payload map[string]any, fields []string, r wire.VendorRefresh) {
	id := s.Summary.Identifier
	payload["project"], payload["fields"] = id, fields
	row := &wire.EventDraft{Kind: wire.KindProjectSettingsChanged, Project: strings.ToLower(id),
		Summary: "Settings of " + id + " changed: " + strings.Join(fields, ", ")}
	row.Payload, _ = json.Marshal(payload) // strings only
	w.b.Wrote(ctx, who, "settings", row, r)
}

func (w *ProjectWrites) setNorthStar(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project, Text string }
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	text := strings.TrimSpace(in.Text)
	length := utf8.RuneCountInString(text)
	switch {
	case length > maxMemoryText:
		return action.Answer{}, fmt.Errorf("A north star has at most %d characters. This one has %d.", maxMemoryText, length)
	case text == "":
		return action.Answer{}, action.NotAllowed("Give a text.")
	}
	ref, _ := json.Marshal(s.Summary.Ref) // strings only
	// The vision entry of the project memory has a fixed id.
	id := "vision-" + s.Summary.Ref.StoreKey()
	entries := fleet.NewCollection[map[string]any](w.b.o.Store, "memory", w.b.o.Machine)
	for again := true; ; again = false {
		v, ok, err := entries.Get(id)
		if err != nil {
			return action.Answer{}, err
		}
		if !ok {
			v = map[string]any{}
		}
		maps.Copy(v, map[string]any{"id": id, "scope": "project", "scopeRef": wire.SubjectRef{Kind: "project", Ref: ref},
			"text": text, "kind": "vision", "source": "user", "updatedAt": w.b.o.Now().UTC().Format(time.RFC3339)})
		delete(v, "suggestion")
		if err = entries.Put(id, v); err == nil {
			break
		}
		if !again || !errors.Is(err, fleet.ErrStale) {
			return action.Answer{}, err
		}
	}
	project := s.Summary.Identifier
	row := &wire.EventDraft{Kind: "project.north_star_set", Project: strings.ToLower(project),
		Summary: fmt.Sprintf("North star of %s set (%d characters)", project, length)}
	row.Payload, _ = json.Marshal(map[string]any{"project": project, "length": length}) // strings and numbers only
	w.b.Wrote(ctx, c.Who, "north-star", row, wire.VendorRefresh{})
	return action.Answer{Summary: "The north star of " + project + " is set."}, nil
}

// settingsPatch reads a ProjectSettingsPatch. It gives the fields that it changes, sorted.
func settingsPatch(raw json.RawMessage) (provider.SettingsPatch, []provider.SettingsField, bool) {
	var p provider.SettingsPatch
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &p) != nil || json.Unmarshal(raw, &keys) != nil {
		return p, nil, false
	}
	// A null clears the value.
	null := func(key string) bool { return string(keys[key]) == "null" }
	if null("logo") {
		p.Logo = &provider.ProjectLogo{}
	}
	if null("lead") {
		p.Lead = new(string)
	}
	if null("defaultAssignee") {
		p.DefaultAssignee = new(string)
	}
	// An adapter takes an unknown word as a value of its own, for example a visibility as private.
	bad := p.Visibility != nil && *p.Visibility != "public" && *p.Visibility != "private" ||
		p.Logo != nil && !slices.Contains([]string{"", "emoji", "icon", "image"}, p.Logo.Kind)
	for feature := range p.Features {
		bad = bad || !slices.Contains(projectFeatures, feature)
	}
	var fields []provider.SettingsField
	for _, f := range []struct {
		field provider.SettingsField
		given bool
	}{{"defaultAssignee", p.DefaultAssignee != nil}, {"description", p.Description != nil}, {"features", p.Features != nil},
		{"labels", p.NewLabels != nil}, {"lead", p.Lead != nil}, {"logo", p.Logo != nil}, {"name", p.Name != nil},
		{"visibility", p.Visibility != nil}} {
		if f.given {
			fields = append(fields, f.field)
		}
	}
	return p, fields, !bad && len(fields) > 0
}

func (w *ProjectWrites) updateSettings(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string
		Patch   json.RawMessage
	}
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	patch, fields, ok := settingsPatch(in.Patch)
	if !ok {
		return action.Answer{}, action.NotAllowed("Give a change.")
	}
	t, err := w.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return action.Answer{}, err
	}
	editor, err := Need[provider.SettingsEditor](w.b, t, "project settings editing")
	if err != nil {
		return action.Answer{}, err
	}
	names := make([]string, len(fields))
	for n, f := range fields {
		if !slices.Contains(editor.EditableSettings(), f) {
			return action.Answer{}, action.NotAllowed("%s cannot change %s.", w.b.o.Vendors.Name(t.ID()), settingsLabels[f])
		}
		names[n] = string(f)
	}
	if err := editor.UpdateSettings(ctx, s.Summary.Ref, patch); err != nil {
		return action.Answer{}, err
	}
	w.changed(ctx, c.Who, s, map[string]any{}, names, wire.VendorRefresh{Projects: []wire.ProjectRef{s.Summary.Ref}})
	return action.Answer{Summary: fmt.Sprintf("Changed %s of %s in %s.", strings.Join(names, ", "), s.Summary.Identifier, w.b.o.Vendors.Name(t.ID()))}, nil
}

// labelColor is the color of a new label with no color.
const labelColor = "#3B82F6"

func (w *ProjectWrites) addLabel(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project, Name, Color string }
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return action.Answer{}, action.NotAllowed("Give a name.")
	}
	t, err := w.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return action.Answer{}, err
	}
	labels, ok := t.(provider.LabelManager)
	if !ok || !provider.Has(t, provider.CapLabels) {
		return action.Answer{}, action.NotAllowed("%s has no labels.", w.b.o.Vendors.Name(t.ID()))
	}
	id, err := labels.CreateLabel(ctx, s.Summary.Ref, name, cmp.Or(in.Color, labelColor))
	if err != nil {
		return action.Answer{}, err
	}
	w.changed(ctx, c.Who, s, map[string]any{"label": name}, []string{"labels"}, wire.VendorRefresh{})
	return action.Answer{Summary: fmt.Sprintf("Label %s is in %s.", name, s.Summary.Identifier), Data: map[string]any{"id": id}}, nil
}

func (w *ProjectWrites) addStatus(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project, Name, Group string }
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return action.Answer{}, action.NotAllowed("Give a name.")
	}
	t, err := w.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return action.Answer{}, err
	}
	maker, err := Need[provider.ProjectMaker](w.b, t, "new statuses")
	if err != nil {
		return action.Answer{}, err
	}
	if err := maker.AddStatus(ctx, s.Summary.Ref, name, in.Group); err != nil {
		return action.Answer{}, err
	}
	w.changed(ctx, c.Who, s, map[string]any{"status": name}, []string{"statuses"},
		wire.VendorRefresh{Projects: []wire.ProjectRef{s.Summary.Ref}})
	return action.Answer{Summary: fmt.Sprintf("Status %s is in %s.", name, s.Summary.Identifier)}, nil
}

func (w *ProjectWrites) refresh(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project string }
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	a, err := w.b.o.Refresh(ctx, wire.VendorRefresh{Projects: []wire.ProjectRef{s.Summary.Ref}, Wait: 60})
	switch {
	case err != nil:
		return action.Answer{}, err
	case len(a.Failed) > 0:
		return action.Answer{}, errors.New(a.Failed[0].Error)
	case !a.Done:
		return action.Answer{}, fmt.Errorf("The read of %s did not end in 60 seconds. It goes on.", s.Summary.Identifier)
	}
	return action.Answer{Summary: s.Summary.Identifier + " is loaded again."}, nil
}
