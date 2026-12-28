package work

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// triageWord is the word of the failure of a triage.
func triageWord(k source.IntakeActionKind) string {
	switch k {
	case "accept", "decline", "snooze", "delete":
		return string(k)
	case "duplicate":
		return "mark as duplicate"
	case "pending":
		return "put the item back in the intake"
	case "update":
		return "write the changes"
	}
	return ""
}

// IntakeWrites makes and triages intake items (OVERSIRE-1266).
type IntakeWrites struct {
	b      *Board
	binder Branches
}

func NewIntakeWrites(b *Board, binder Branches) *IntakeWrites { return &IntakeWrites{b, binder} }

// intakeChange makes the triage of one call from its args.
type intakeChange func(context.Context, app.Call, Snap, IntakeHit) (source.IntakeAction, error)

// Actions gives the entries of the table.
func (x *IntakeWrites) Actions() []app.Action {
	arg := func(name string, t app.ActionArgType, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: t, Help: help}
	}
	required := func(name string, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: app.ArgString, Help: help, Required: true}
	}
	project := required("project", "The project identifier, for example OVERSIRE.")
	spec := func(id, title, command, help string, change intakeChange, args ...app.ActionArg) app.Action {
		return app.Action{ID: id, Title: title, Kind: app.ActionChange, Command: command, Help: help, Run: x.b.whole(id, x.run(title, change)),
			Args: append([]app.ActionArg{project, required("id", "The intake item id, the work item id or the key, for example OVERSIRE-12."),
				arg("comment", app.ArgString, "A comment for the work item, in Markdown. It goes first. When it fails, the item stays as it is.")}, args...)}
	}
	plain := func(kind source.IntakeActionKind) intakeChange {
		return func(context.Context, app.Call, Snap, IntakeHit) (source.IntakeAction, error) {
			return source.IntakeAction{Kind: kind}, nil
		}
	}
	remove := spec("intake.delete", "Delete", "intake delete", "Deletes an intake item and its work item. This cannot be undone.", plain("delete"))
	remove.Kind, remove.HumanOnly = app.ActionOutward, true
	return []app.Action{
		{ID: "intake.create", Title: "New intake item", Kind: app.ActionChange, Command: "intake create",
			Help: "Makes an intake item in a project. Returns the key, the work item id, the url and the intake item.", Run: x.b.whole("intake.create", x.create),
			Args: []app.ActionArg{project, required("title", "The title."), arg("body", app.ArgString, "The Markdown description."),
				arg("priority", app.ArgString, "A priority name.")}},
		spec("intake.accept", "Accept", "intake accept", "Accepts an intake item: it becomes a work item.", plain("accept"),
			arg("queue", app.ArgBool, "True also sets the start label of the settings, so the work queue takes the item.")),
		spec("intake.decline", "Decline", "intake decline", "Declines an intake item.", plain("decline")),
		spec("intake.snooze", "Snooze", "intake snooze", "Hides an intake item until a day at 9:00.", x.snooze,
			arg("days", app.ArgInt, "Days from today. Default 1."),
			arg("until", app.ArgString, "A day as YYYY-MM-DD (9:00 local time), or an ISO 8601 time, in place of days.")),
		spec("intake.merge", "Mark as duplicate", "intake duplicate", "Marks an intake item as a duplicate of a work item.", x.merge,
			required("of", "The key or id of the work item that it duplicates. An intake key also works.")),
		remove,
		spec("intake.edit", "Edit", "intake edit",
			"Writes the description, the priority, other fields or relations of an intake item. The item stays in the intake.", x.edit,
			arg("body", app.ArgString, "The new description, in Markdown."), arg("priority", app.ArgString, "The priority: urgent, high, medium, low or none."),
			arg("patch", app.ArgObject, "The change: ItemPatch. `body` and `priority` replace the same fields of it."),
			arg("relations", app.ArgObjects, "The relations to add: [ItemRelation]."),
			arg("parent", app.ArgString, "The key of the parent item, or none to remove the parent."),
			arg("kind", app.ArgString, "With other: the relation to add: blockedBy, blocks, relatesTo or duplicate."),
			arg("other", app.ArgString, "With kind: the key of the other item.")),
	}
}

// run finds the intake item of the call and triages it.
func (x *IntakeWrites) run(title string, change intakeChange) itemRun {
	return func(ctx context.Context, c app.Call) (app.Answer, error) {
		var in struct {
			Project string `json:"project"`
			ID      string `json:"id"`
			Comment string `json:"comment"`
			Queue   bool   `json:"queue"` // intake.accept only
		}
		if err := c.Decode(&in); err != nil {
			return app.Answer{}, err
		}
		p, err := x.b.Project(in.Project)
		if err != nil {
			return app.Answer{}, err
		}
		hit, err := x.b.FindIntake(ctx, p, in.ID)
		switch {
		case errors.Is(err, vendors.ErrNotFound):
			return app.Answer{}, app.NotAllowed("No intake item %s in %s.", in.ID, in.Project)
		case errors.Is(err, vendors.ErrUnsupported):
			return app.Answer{}, app.NotAllowed("%s has no intake.", x.b.o.Vendors.Name(p.Summary.Ref.Account.Provider))
		case err != nil:
			return app.Answer{}, err
		}
		a, err := change(ctx, c, p, hit)
		if err != nil {
			return app.Answer{}, err
		}
		var start *source.ItemPatch
		if a.Kind == "accept" && in.Queue {
			if start, err = x.startLabel(ctx, p, hit); err != nil {
				return app.Answer{}, err
			}
		}
		if err := x.triage(ctx, c.Who, p, hit, a, in.Comment, start); err != nil {
			return app.Answer{}, err
		}
		done := title // title is of all calls of the action
		if hit.Key != "" {
			done += " " + hit.Key
		}
		return app.Answer{Summary: done + ": " + hit.Item.Name + "."}, nil
	}
}

// startLabel gives the patch that adds the start label to the labels of an intake item. It makes the label when the
// project has none.
func (x *IntakeWrites) startLabel(ctx context.Context, p Snap, i IntakeHit) (*source.ItemPatch, error) {
	name := x.b.o.Settings.Now().Agents.StartLabel
	if name == "" {
		return nil, app.NotAllowed("No start label is set.")
	}
	project := p.Summary.Ref
	labels, all, err := x.labels(ctx, p)
	if err != nil {
		return nil, err
	}
	d, _, err := x.b.IntakeText(vendors.WithUser(ctx), p, i.Item)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, word := range d.Labels {
		if l, ok := findOption(all, word); ok {
			ids = append(ids, l.ID)
		}
	}
	start, ok := findOption(all, name)
	if !ok {
		if start.ID, err = labels.CreateLabel(vendors.WithUser(ctx), project, name, labelColor); err != nil {
			return nil, fmt.Errorf("Could not find or make the label %q in the project: %w", name, err) //nolint:staticcheck // a person reads the text
		}
	}
	if !slices.Contains(ids, start.ID) {
		ids = append(ids, start.ID)
	}
	return &source.ItemPatch{Labels: ids}, nil
}

// triage changes one intake item. A comment goes to the work item first: when it fails, the item stays as it is. start
// is the patch of a queued accept, which goes before the accept. At a linked tracker the triage can go later, but not a
// delete. The read of the project goes on after the answer.
func (x *IntakeWrites) triage(ctx context.Context, w event.Actor, p Snap, i IntakeHit, a source.IntakeAction, comment string,
	start *source.ItemPatch) error {
	project := p.Summary.Ref
	t, err := x.b.Tracker(ctx, project.Account)
	if err != nil {
		return err
	}
	if _, err := Need[source.IntakeTriager](x.b, t, "intake"); err != nil {
		return err
	}
	ctx = vendors.WithUser(withCommand(ctx))
	ref := session.ItemRef{Project: project, ID: i.Item.WorkItemID, Key: cmp.Or(i.Key, i.Item.ID), URL: p.Summary.URL}
	c := &change{Who: w, Op: source.Op{Item: ref, Intake: i.Item, Triage: &a, Patch: start}}
	if comment = strings.TrimSpace(comment); comment != "" {
		c.Op.Comment = &comment
	}
	isHeld := false
	if a.Kind == "delete" { // it cannot be undone, so it does not wait in the list
		_, err = apply(ctx, t, &c.Op)
	} else {
		isHeld, err = x.b.send(ctx, t, c)
	}
	if err != nil {
		return err
	}
	if a.Kind == "accept" && i.Key != "" {
		subject := Subject{Key: i.Key, Title: i.Item.Name, Project: project}
		if _, err := x.binder.Ensure(ctx, w, subject, "intake"); err != nil {
			x.b.o.Log.Warn("work: no binding of an accepted item", "item", i.Key, "err", err) //nolint:sloglint // the line stays as it was
		}
	}
	if !isHeld && c.triaged() {
		x.b.HideIntake(project, i.Item.ID)
	}
	wrote := func(a source.IntakeAction, commented bool, verb string) {
		var row *event.Draft
		if kind, payload := triageEvent(i, a, commented); kind != "" { // a put back to pending writes none
			row = (&write{s: p}).row(kind, i.Item.Name, payload)
			row.Item = i.Key
		}
		x.b.Wrote(ctx, w, verb, row, vendors.VendorRefresh{Projects: []session.ProjectRef{project}})
	}
	commented := comment != ""
	if start != nil { // the label has its own row, and the comment counts there
		wrote(source.IntakeAction{Kind: "update", Patch: *start}, commented, "intake:"+i.Item.ID+":labels")
		commented = false
	}
	wrote(a, commented, "intake:"+i.Item.ID)
	return nil
}

// triageEvent gives the kind and the payload of the row of a done triage. A put back to pending has no kind.
func triageEvent(i IntakeHit, a source.IntakeAction, commented bool) (kind string, payload map[string]any) {
	payload = map[string]any{"intake": i.Item.ID, "title": i.Item.Name}
	switch a.Kind {
	case "accept":
		kind, payload["commented"] = "intake.accepted", commented
	case "decline":
		kind, payload["commented"] = "intake.declined", commented
	case "snooze":
		kind, payload["until"] = "intake.snoozed", a.Until.UTC().Format(time.RFC3339)
	case "duplicate":
		kind, payload["of"] = "intake.duplicated", a.DuplicateOf
	case "delete":
		kind = "intake.deleted"
	case "update":
		kind, payload["fields"] = "intake.updated", editedFields(a)
	}
	return kind, payload
}

func editedFields(a source.IntakeAction) []string {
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

func (x *IntakeWrites) snooze(_ context.Context, c app.Call, _ Snap, _ IntakeHit) (source.IntakeAction, error) {
	var in struct {
		Days  int    `json:"days"`
		Until string `json:"until"`
	}
	a := source.IntakeAction{Kind: "snooze"}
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
		return a, app.NotAllowed("Give until as YYYY-MM-DD or an ISO 8601 time.")
	}
	a.Until = at9(day)
	return a, nil
}

func (x *IntakeWrites) merge(ctx context.Context, c app.Call, p Snap, i IntakeHit) (source.IntakeAction, error) {
	var in struct {
		Of string `json:"of"`
	}
	a := source.IntakeAction{Kind: "duplicate"}
	if err := c.Decode(&in); err != nil {
		return a, err
	}
	if in.Of == "" {
		return a, app.NotAllowed("Give the key of the work item.")
	}
	keep, err := x.ref(ctx, p, in.Of)
	if err != nil {
		return a, err
	}
	if keep.ID == i.Item.WorkItemID {
		return a, app.NotAllowed("An item cannot duplicate itself.")
	}
	a.DuplicateOf = keep.ID
	return a, nil
}

// intakeEdit is the args of intake.edit. A field replaces the same field of Patch.
type intakeEdit struct {
	Body      *string               `json:"body"`
	Priority  *string               `json:"priority"`
	Parent    *string               `json:"parent"`
	Kind      string                `json:"kind"`
	Other     string                `json:"other"`
	Patch     source.ItemPatch      `json:"patch"`
	Relations []source.ItemRelation `json:"relations"`
}

func (x *IntakeWrites) edit(ctx context.Context, c app.Call, p Snap, hit IntakeHit) (source.IntakeAction, error) {
	var in intakeEdit
	none := source.IntakeAction{}
	if err := c.Decode(&in); err != nil {
		return none, err
	}
	patch, err := x.editPatch(ctx, p, in)
	if err != nil {
		return none, err
	}
	relations, err := x.editRelations(ctx, p, hit, in)
	if err != nil {
		return none, err
	}
	return source.IntakeAction{Kind: "update", Patch: patch, Relations: relations}, nil
}

// editPatch gives the patch of an edit, with the ids that the names are of.
func (x *IntakeWrites) editPatch(ctx context.Context, p Snap, in intakeEdit) (source.ItemPatch, error) {
	patch := in.Patch
	if in.Body != nil {
		patch.BodyMarkdown = in.Body
	}
	if in.Priority != nil {
		patch.Priority = in.Priority
	}
	if patch.Priority != nil {
		o, ok := findOption(source.Priorities, *patch.Priority)
		if !ok {
			return patch, app.NotAllowed("No priority %s. Use: %s.", *patch.Priority, optionNames(source.Priorities))
		}
		patch.Priority = &o.ID
	}
	if in.Parent != nil {
		id := ""
		if *in.Parent != "" && !strings.EqualFold(*in.Parent, "none") {
			parent, err := x.ref(ctx, p, *in.Parent)
			if err != nil {
				return patch, err
			}
			id = parent.ID
		}
		patch.Parent = &id
	}
	if patch.Labels == nil {
		return patch, nil
	}
	ids, err := x.labelIDs(ctx, p, patch.Labels)
	patch.Labels = ids
	return patch, err
}

// labels gives the labels of the project, and the tracker that has them.
func (x *IntakeWrites) labels(ctx context.Context, p Snap) (source.LabelManager, []source.StatusOption, error) {
	t, err := x.b.Tracker(ctx, p.Summary.Ref.Account)
	if err != nil {
		return nil, nil, err
	}
	lm, err := Need[source.LabelManager](x.b, t, "labels")
	if err != nil {
		return nil, nil, err
	}
	read := func(ctx context.Context) ([]source.StatusOption, error) { return lm.Labels(ctx, p.Summary.Ref) }
	all, err := lastList(ctx, x.b, "labels/"+p.Summary.Ref.StoreKey(), read)
	return lm, all, err
}

// labelIDs gives the id of each label of the project.
func (x *IntakeWrites) labelIDs(ctx context.Context, p Snap, words []string) ([]string, error) {
	_, all, err := x.labels(ctx, p)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, word := range words {
		l, ok := findOption(all, word)
		if !ok {
			return nil, app.NotAllowed("No label %s. Use: %s.", word, optionNames(all))
		}
		ids = append(ids, l.ID)
	}
	return ids, nil
}

// editRelations gives the relations that an edit adds, when the tracker of the item can hold them.
func (x *IntakeWrites) editRelations(ctx context.Context, p Snap, hit IntakeHit, in intakeEdit) ([]source.ItemRelation, error) {
	relations := in.Relations
	if in.Kind != "" || in.Other != "" {
		if in.Kind == "" || in.Other == "" {
			return nil, app.NotAllowed("Give kind and other together.")
		}
		other, err := x.ref(ctx, p, in.Other)
		if err != nil {
			return nil, err
		}
		kinds := relationKinds()
		n := slices.IndexFunc(kinds, func(k source.RelationKind) bool { return strings.EqualFold(string(k), in.Kind) })
		if n < 0 {
			return nil, app.NotAllowed("No relation kind %s. Use: blockedBy, blocks, relatesTo, duplicate.", in.Kind)
		}
		relations = append(relations, source.ItemRelation{Kind: kinds[n], Item: other})
	}
	at := session.ItemRef{Project: p.Summary.Ref, ID: hit.Item.WorkItemID, Key: hit.Key}
	if err := relationRefusal(at, relations); err != nil {
		return nil, err
	}
	for _, r := range relations {
		// The store of OverSire has such a relation at the built-in item. Its item.relate action writes it.
		if !builtin(at.Project.Account) && builtin(r.Item.Project.Account) {
			return nil, app.NotAllowed("%s is an item of OverSire. Add this relation with oversire item relate %s.", r.Item.Key, r.Item.Key)
		}
	}
	return relations, nil
}

// ref finds a loaded item by key or id, else an intake item of the project.
func (x *IntakeWrites) ref(ctx context.Context, p Snap, value string) (session.ItemRef, error) {
	projects, err := x.b.Projects()
	if err != nil {
		return session.ItemRef{}, err
	}
	for _, s := range projects {
		if n := slices.IndexFunc(s.Items, func(i source.Item) bool { return strings.EqualFold(i.Key, value) || i.ID == value }); n >= 0 {
			return s.Items[n].Ref(s.Summary.Ref), nil
		}
	}
	if it, err := x.b.Item(value); err == nil {
		return it.Ref(), nil
	}
	hit, err := x.b.FindIntake(ctx, p, value)
	if err != nil {
		return session.ItemRef{}, app.NotAllowed("OverSire has no loaded item %s.", value)
	}
	return session.ItemRef{Project: p.Summary.Ref, ID: hit.Item.WorkItemID, Key: cmp.Or(hit.Key, value), URL: p.Summary.URL}, nil
}

func (x *IntakeWrites) create(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project  string `json:"project"`
		Title    string `json:"title"`
		Body     string `json:"body"`
		Priority string `json:"priority"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	p, err := x.b.Project(in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	project := p.Summary.Ref
	t, err := x.b.Tracker(ctx, project.Account)
	if err != nil {
		return app.Answer{}, err
	}
	creator, err := Need[source.IntakeCreator](x.b, t, "intake")
	if err != nil {
		return app.Answer{}, err
	}
	draft := source.ItemDraft{Title: in.Title, BodyMarkdown: strings.TrimSpace(in.Body)}
	if in.Priority != "" {
		o, ok := findOption(source.Priorities, in.Priority)
		if !ok {
			return app.Answer{}, app.NotAllowed("No priority %s. Use: %s.", in.Priority, optionNames(source.Priorities))
		}
		draft.Priority = o.ID
	}
	ref, entry, err := creator.CreateIntake(ctx, project, draft)
	if err != nil {
		return app.Answer{}, err
	}
	r := vendors.VendorRefresh{Projects: []session.ProjectRef{project}}
	if c.Who.Type != event.ActorHuman {
		r.Marks = []vendors.VendorMark{mark(c.Who, ref.ID, "")} // the read writes intake.created with this actor
	}
	x.b.Wrote(ctx, c.Who, "", nil, r)
	return app.Answer{Summary: ref.Key + " is in the intake.",
		Data: map[string]any{"key": ref.Key, "id": ref.ID, "url": ref.URL, "intake": entry}}, nil
}
