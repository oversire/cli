package work

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// triageWords are the words of the failure of each triage.
var triageWords = map[provider.IntakeActionKind]string{
	"accept": "accept", "decline": "decline", "snooze": "snooze", "duplicate": "mark as duplicate", "delete": "delete",
	"pending": "put the item back in the intake", "update": "write the changes",
}

// IntakeWrites makes and triages intake items (OVERSIRE-1266).
type IntakeWrites struct {
	b      *Board
	binder folderBinder
}

func NewIntakeWrites(b *Board, binder *binding.Binder) *IntakeWrites { return &IntakeWrites{b, binder} }

// intakeChange makes the triage of one call from its args.
type intakeChange func(context.Context, action.Call, Snap, IntakeHit) (provider.IntakeAction, error)

// Actions gives the entries of the table.
func (x *IntakeWrites) Actions() []action.Spec {
	arg := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help}
	}
	required := func(name string, help string) action.Arg {
		return action.Arg{Name: name, Type: action.String, Help: help, Required: true}
	}
	project := required("project", "The project identifier, for example OVERSIRE.")
	spec := func(id, title, command, help string, change intakeChange, args ...action.Arg) action.Spec {
		return action.Spec{ID: id, Title: title, Kind: action.Change, Command: command, Help: help, Run: x.b.whole(id, x.run(title, change)),
			Args: append([]action.Arg{project, required("id", "The intake item id, the work item id or the key, for example OVERSIRE-12."),
				arg("comment", action.String, "A comment for the work item, in Markdown. It goes first. When it fails, the item stays as it is.")}, args...)}
	}
	plain := func(kind provider.IntakeActionKind) intakeChange {
		return func(context.Context, action.Call, Snap, IntakeHit) (provider.IntakeAction, error) {
			return provider.IntakeAction{Kind: kind}, nil
		}
	}
	remove := spec("intake.delete", "Delete", "intake delete", "Deletes an intake item and its work item. This cannot be undone.", plain("delete"))
	remove.Kind, remove.HumanOnly = action.Outward, true
	return []action.Spec{
		{ID: "intake.create", Title: "New intake item", Kind: action.Change, Command: "intake create",
			Help: "Makes an intake item in a project. Returns the key, the work item id, the url and the intake item.", Run: x.b.whole("intake.create", x.create),
			Args: []action.Arg{project, required("title", "The title."), arg("body", action.String, "The Markdown description."),
				arg("priority", action.String, "A priority name.")}},
		spec("intake.accept", "Accept", "intake accept", "Accepts an intake item: it becomes a work item.", plain("accept"),
			arg("queue", action.Bool, "True also sets the start label of the settings, so the work queue takes the item.")),
		spec("intake.decline", "Decline", "intake decline", "Declines an intake item.", plain("decline")),
		spec("intake.snooze", "Snooze", "intake snooze", "Hides an intake item until a day at 9:00.", x.snooze,
			arg("days", action.Int, "Days from today. Default 1."),
			arg("until", action.String, "A day as YYYY-MM-DD (9:00 local time), or an ISO 8601 time, in place of days.")),
		spec("intake.merge", "Mark as duplicate", "intake duplicate", "Marks an intake item as a duplicate of a work item.", x.merge,
			required("of", "The key or id of the work item that it duplicates. An intake key also works.")),
		remove,
		spec("intake.edit", "Edit", "intake edit",
			"Writes the description, the priority, other fields or relations of an intake item. The item stays in the intake.", x.edit,
			arg("body", action.String, "The new description, in Markdown."), arg("priority", action.String, "The priority: urgent, high, medium, low or none."),
			arg("patch", action.Object, "The change: ItemPatch. `body` and `priority` replace the same fields of it."),
			arg("relations", action.Objects, "The relations to add: [ItemRelation]."),
			arg("parent", action.String, "The key of the parent item, or none to remove the parent."),
			arg("kind", action.String, "With other: the relation to add: blockedBy, blocks, relatesTo or duplicate."),
			arg("other", action.String, "With kind: the key of the other item.")),
	}
}

// run finds the intake item of the call and triages it.
func (x *IntakeWrites) run(title string, change intakeChange) itemRun {
	return func(ctx context.Context, c action.Call) (action.Answer, error) {
		var in struct {
			Project string `json:"project"`
			ID      string `json:"id"`
			Comment string `json:"comment"`
			Queue   bool   `json:"queue"` // intake.accept only
		}
		if err := c.Decode(&in); err != nil {
			return action.Answer{}, err
		}
		p, err := x.b.Project(in.Project)
		if err != nil {
			return action.Answer{}, err
		}
		hit, err := x.b.FindIntake(ctx, p, in.ID)
		switch {
		case errors.Is(err, provider.ErrNotFound):
			return action.Answer{}, action.NotAllowed("No intake item %s in %s.", in.ID, in.Project)
		case errors.Is(err, provider.ErrUnsupported):
			return action.Answer{}, action.NotAllowed("%s has no intake.", x.b.o.Vendors.Name(p.Summary.Ref.Account.Provider))
		case err != nil:
			return action.Answer{}, err
		}
		a, err := change(ctx, c, p, hit)
		if err != nil {
			return action.Answer{}, err
		}
		comment := in.Comment
		if a.Kind == "accept" && in.Queue {
			// The label goes first, with the comment: the accept is the last write.
			if err := x.label(ctx, c.Who, p, hit, comment); err != nil {
				return action.Answer{}, err
			}
			comment = ""
		}
		if err := x.Triage(ctx, c.Who, p, hit, a, comment); err != nil {
			return action.Answer{}, err
		}
		done := title // title is of all calls of the action
		if hit.Key != "" {
			done += " " + hit.Key
		}
		return action.Answer{Summary: done + ": " + hit.Item.Name + "."}, nil
	}
}

// label adds the start label to the labels of an intake item. It makes the label when the project has none.
func (x *IntakeWrites) label(ctx context.Context, w server.Who, p Snap, i IntakeHit, comment string) error {
	name := x.b.o.Settings.Now().Agents.StartLabel
	if name == "" {
		return action.NotAllowed("No start label is set.")
	}
	project := p.Summary.Ref
	t, err := x.b.Tracker(ctx, project.Account)
	if err != nil {
		return err
	}
	labels, err := Need[provider.LabelManager](x.b, t, "labels")
	if err != nil {
		return err
	}
	d, _, err := x.b.IntakeText(provider.WithUser(ctx), p, i.Item)
	if err != nil {
		return err
	}
	all, err := labels.Labels(provider.WithUser(ctx), project)
	if err != nil {
		return err
	}
	ids := []string{}
	for _, word := range d.Labels {
		if l, ok := findOption(all, word); ok {
			ids = append(ids, l.ID)
		}
	}
	start, ok := findOption(all, name)
	if !ok {
		if start.ID, err = labels.CreateLabel(provider.WithUser(ctx), project, name, labelColor); err != nil {
			return fmt.Errorf("Could not find or make the label %q in the project: %w", name, err)
		}
	}
	if !slices.Contains(ids, start.ID) {
		ids = append(ids, start.ID)
	}
	return x.Triage(ctx, w, p, i, provider.IntakeAction{Kind: "update", Patch: wire.ItemPatch{Labels: ids}}, comment)
}

// Triage changes one intake item. A comment goes to the work item first: when it fails, the item stays as it is. The
// read of the project goes on after the answer.
func (x *IntakeWrites) Triage(ctx context.Context, w server.Who, p Snap, i IntakeHit, a provider.IntakeAction, comment string) error {
	project := p.Summary.Ref
	t, err := x.b.Tracker(ctx, project.Account)
	if err != nil {
		return err
	}
	triager, err := Need[provider.IntakeTriager](x.b, t, "intake")
	if err != nil {
		return err
	}
	ctx = provider.WithUser(ctx)
	if comment = strings.TrimSpace(comment); comment != "" {
		ref := wire.ItemRef{Project: project, ID: i.Item.WorkItemID, Key: i.Key, URL: p.Summary.URL}
		if err := t.Comment(ctx, ref, comment); err != nil {
			return fmt.Errorf("Could not comment: %w", err)
		}
	}
	if err := triager.Triage(ctx, project, i.Item, a); err != nil {
		return fmt.Errorf("Could not %s: %w", triageWords[a.Kind], err)
	}
	kind, payload := "", map[string]any{"intake": i.Item.ID, "title": i.Item.Name}
	switch a.Kind {
	case "accept":
		kind, payload["commented"] = "intake.accepted", comment != ""
		if i.Key != "" {
			subject := binding.Subject{Key: i.Key, Title: i.Item.Name, Project: project}
			if _, err := x.binder.Ensure(ctx, w, subject, "intake"); err != nil {
				x.b.o.Log.Warn("work: no binding of an accepted item", "item", i.Key, "err", err)
			}
		}
	case "decline":
		kind, payload["commented"] = "intake.declined", comment != ""
	case "snooze":
		kind, payload["until"] = "intake.snoozed", a.Until.UTC().Format(time.RFC3339)
	case "duplicate":
		kind, payload["of"] = "intake.duplicated", a.DuplicateOf
	case "delete":
		kind = "intake.deleted"
	case "update":
		kind, payload["fields"] = "intake.updated", editedFields(a)
	}
	var row *wire.EventDraft
	if kind != "" { // a put back to pending writes none
		wr := &write{s: p}
		row = wr.row(kind, i.Item.Name, payload)
		row.Item = i.Key
	}
	if a.Kind != "update" && a.Kind != "pending" { // these keep the item in the intake
		x.b.HideIntake(project, i.Item.ID)
	}
	x.b.Wrote(ctx, w, "intake:"+i.Item.ID, row, wire.VendorRefresh{Projects: []wire.ProjectRef{project}})
	return nil
}

func editedFields(a provider.IntakeAction) []string {
	p, out := a.Patch, []string{}
	for _, f := range []struct {
		name string
		set  bool
	}{{"title", p.Title != nil}, {"body", p.BodyMarkdown != nil}, {"priority", p.Priority != nil}, {"status", p.Status != nil},
		{"assignees", p.Assignees != nil}, {"labels", p.Labels != nil}, {"parent", p.Parent != nil}, {"relations", len(a.Relations) > 0}} {
		if f.set {
			out = append(out, f.name)
		}
	}
	return out
}

func (x *IntakeWrites) snooze(_ context.Context, c action.Call, _ Snap, _ IntakeHit) (provider.IntakeAction, error) {
	var in struct {
		Days  int    `json:"days"`
		Until string `json:"until"`
	}
	a := provider.IntakeAction{Kind: "snooze"}
	if err := c.Decode(&in); err != nil {
		return a, err
	}
	at9 := func(d time.Time) time.Time { return time.Date(d.Year(), d.Month(), d.Day(), 9, 0, 0, 0, time.Local) }
	if in.Until == "" {
		a.Until = at9(x.b.o.Now().In(time.Local).AddDate(0, 0, max(1, in.Days)))
		return a, nil
	}
	if t, err := time.Parse(time.RFC3339, in.Until); err == nil {
		a.Until = t
		return a, nil
	}
	day, err := time.ParseInLocation(time.DateOnly, in.Until, time.Local)
	if err != nil {
		return a, action.NotAllowed("Give until as YYYY-MM-DD or an ISO 8601 time.")
	}
	a.Until = at9(day)
	return a, nil
}

func (x *IntakeWrites) merge(ctx context.Context, c action.Call, p Snap, i IntakeHit) (provider.IntakeAction, error) {
	var in struct {
		Of string `json:"of"`
	}
	a := provider.IntakeAction{Kind: "duplicate"}
	if err := c.Decode(&in); err != nil {
		return a, err
	}
	if in.Of == "" {
		return a, action.NotAllowed("Give the key of the work item.")
	}
	keep, err := x.ref(ctx, p, in.Of)
	if err != nil {
		return a, err
	}
	if keep.ID == i.Item.WorkItemID {
		return a, action.NotAllowed("An item cannot duplicate itself.")
	}
	a.DuplicateOf = keep.ID
	return a, nil
}

func (x *IntakeWrites) edit(ctx context.Context, c action.Call, p Snap, hit IntakeHit) (provider.IntakeAction, error) {
	var in struct {
		Body      *string             `json:"body"`
		Priority  *string             `json:"priority"`
		Parent    *string             `json:"parent"`
		Kind      string              `json:"kind"`
		Other     string              `json:"other"`
		Patch     wire.ItemPatch      `json:"patch"`
		Relations []wire.ItemRelation `json:"relations"`
	}
	none := provider.IntakeAction{}
	if err := c.Decode(&in); err != nil {
		return none, err
	}
	patch := in.Patch
	if in.Body != nil {
		patch.BodyMarkdown = in.Body
	}
	if in.Priority != nil {
		patch.Priority = in.Priority
	}
	if patch.Priority != nil {
		o, ok := findOption(provider.Priorities, *patch.Priority)
		if !ok {
			return none, action.NotAllowed("No priority %s. Use: %s.", *patch.Priority, optionNames(provider.Priorities))
		}
		patch.Priority = &o.ID
	}
	if in.Parent != nil {
		id := ""
		if *in.Parent != "" && !strings.EqualFold(*in.Parent, "none") {
			parent, err := x.ref(ctx, p, *in.Parent)
			if err != nil {
				return none, err
			}
			id = parent.ID
		}
		patch.Parent = &id
	}
	if patch.Labels != nil {
		t, err := x.b.Tracker(ctx, p.Summary.Ref.Account)
		if err != nil {
			return none, err
		}
		lm, err := Need[provider.LabelManager](x.b, t, "labels")
		if err != nil {
			return none, err
		}
		all, err := lm.Labels(ctx, p.Summary.Ref)
		if err != nil {
			return none, err
		}
		ids := []string{}
		for _, word := range patch.Labels {
			l, ok := findOption(all, word)
			if !ok {
				return none, action.NotAllowed("No label %s. Use: %s.", word, optionNames(all))
			}
			ids = append(ids, l.ID)
		}
		patch.Labels = ids
	}
	relations := in.Relations
	if in.Kind != "" || in.Other != "" {
		if in.Kind == "" || in.Other == "" {
			return none, action.NotAllowed("Give kind and other together.")
		}
		other, err := x.ref(ctx, p, in.Other)
		if err != nil {
			return none, err
		}
		n := slices.IndexFunc(relationKinds, func(k wire.RelationKind) bool { return strings.EqualFold(string(k), in.Kind) })
		if n < 0 {
			return none, action.NotAllowed("No relation kind %s. Use: blockedBy, blocks, relatesTo, duplicate.", in.Kind)
		}
		relations = append(relations, wire.ItemRelation{Kind: relationKinds[n], Item: other})
	}
	at := wire.ItemRef{Project: p.Summary.Ref, ID: hit.Item.WorkItemID, Key: hit.Key}
	if err := relationRefusal(at, relations); err != nil {
		return none, err
	}
	for _, r := range relations {
		// The store of OverSire has such a relation at the built-in item. Its item.relate action writes it.
		if !builtin(at.Project.Account) && builtin(r.Item.Project.Account) {
			return none, action.NotAllowed("%s is an item of OverSire. Add this relation with oversire item relate %s.", r.Item.Key, r.Item.Key)
		}
	}
	return provider.IntakeAction{Kind: "update", Patch: patch, Relations: relations}, nil
}

// ref finds a loaded item by key or id, else an intake item of the project.
func (x *IntakeWrites) ref(ctx context.Context, p Snap, value string) (wire.ItemRef, error) {
	projects, err := x.b.Projects()
	if err != nil {
		return wire.ItemRef{}, err
	}
	for _, s := range projects {
		if n := slices.IndexFunc(s.Items, func(i provider.Item) bool { return strings.EqualFold(i.Key, value) || i.ID == value }); n >= 0 {
			return s.Items[n].Ref(s.Summary.Ref), nil
		}
	}
	if it, err := x.b.Item(value); err == nil {
		return it.Ref(), nil
	}
	hit, err := x.b.FindIntake(ctx, p, value)
	if err != nil {
		return wire.ItemRef{}, action.NotAllowed("OverSire has no loaded item %s.", value)
	}
	return wire.ItemRef{Project: p.Summary.Ref, ID: hit.Item.WorkItemID, Key: cmp.Or(hit.Key, value), URL: p.Summary.URL}, nil
}

func (x *IntakeWrites) create(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project  string `json:"project"`
		Title    string `json:"title"`
		Body     string `json:"body"`
		Priority string `json:"priority"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	p, err := x.b.Project(in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	project := p.Summary.Ref
	t, err := x.b.Tracker(ctx, project.Account)
	if err != nil {
		return action.Answer{}, err
	}
	creator, err := Need[provider.IntakeCreator](x.b, t, "intake")
	if err != nil {
		return action.Answer{}, err
	}
	draft := provider.ItemDraft{Title: in.Title, BodyMarkdown: strings.TrimSpace(in.Body)}
	if in.Priority != "" {
		o, ok := findOption(provider.Priorities, in.Priority)
		if !ok {
			return action.Answer{}, action.NotAllowed("No priority %s. Use: %s.", in.Priority, optionNames(provider.Priorities))
		}
		draft.Priority = o.ID
	}
	ref, entry, err := creator.CreateIntake(ctx, project, draft)
	if err != nil {
		return action.Answer{}, err
	}
	r := wire.VendorRefresh{Projects: []wire.ProjectRef{project}}
	if c.Who.Type != wire.ActorHuman {
		r.Marks = []wire.VendorMark{mark(c.Who, ref.ID, "")} // the read writes intake.created with this actor
	}
	x.b.Wrote(ctx, c.Who, "", nil, r)
	return action.Answer{Summary: ref.Key + " is in the intake.",
		Data: map[string]any{"key": ref.Key, "id": ref.ID, "url": ref.URL, "intake": entry}}, nil
}
