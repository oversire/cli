package work

import (
	"cmp"
	"context"
	"encoding/json"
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

func epicStates() []source.EpicState {
	return []source.EpicState{source.EpicPlanned, source.EpicActive, source.EpicPaused, source.EpicDone, source.EpicCanceled}
}

// healthLabel is "" for a word that is no health.
func healthLabel(h source.EpicHealth) string {
	switch h {
	case "on_track":
		return "On track"
	case "at_risk":
		return "At risk"
	case "off_track":
		return "Off track"
	}
	return ""
}

// EpicWrites changes the epics of loaded projects at their tracker (OVERSIRE-1266).
type EpicWrites struct{ b *Board }

func NewEpicWrites(b *Board) *EpicWrites { return &EpicWrites{b} }

// Actions gives the entries of the table.
func (w *EpicWrites) Actions() []app.Action {
	arg := func(name string, t app.ActionArgType, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: t, Help: help}
	}
	required := func(name string, t app.ActionArgType, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: t, Help: help, Required: true}
	}
	project := required("project", app.ArgString, "The project identifier, for example OVERSIRE.")
	optional := arg("project", app.ArgString, "The project identifier, for example OVERSIRE. Without it, the search covers all projects.")
	epic := required("epic", app.ArgString, "The short ID, the id, the key or the title of the epic.")
	keys := required("keys", app.ArgStrings, "The item keys.")
	day := func(name string) app.ActionArg {
		return arg(name, app.ArgString, "A date as YYYY-MM-DD. `none` removes it.")
	}
	spec := func(id, title, command, help string, run itemRun, args ...app.ActionArg) app.Action {
		return app.Action{ID: id, Title: title, Kind: app.ActionChange, Command: command, Help: help, Args: args, Run: w.b.whole("", run)}
	}
	create := spec("epic.create", "New epic", "epic create", "Makes an epic in a project. Returns {id, shortId}.", nil,
		project, required("title", app.ArgString, "The title."), arg("goal", app.ArgString, "The goal, in Markdown."),
		day("targetDate"), day("startDate"), arg("lead", app.ArgString, "A person id from people.list."))
	create.Run = w.b.whole(create.ID, w.create)
	update := spec("epic.update", "Update epic", "epic update", "Changes the title, the goal, the state, the dates or the lead of an epic, "+
		"or posts an epic update with a health. State: planned, active, paused, done or canceled.", nil,
		optional, epic, arg("title", app.ArgString, "The new title."), arg("goal", app.ArgString, "The new goal, in Markdown."),
		arg("state", app.ArgString, "planned, active, paused, done or canceled."), day("targetDate"), day("startDate"),
		arg("lead", app.ArgString, "A person id. `none` removes the lead."),
		arg("health", app.ArgString, "on_track, at_risk or off_track. Posts an epic update."),
		arg("note", app.ArgString, "The Markdown text of the epic update."))
	// An epic update is a POST: a repeat of the call must not post it again.
	plain, once := w.b.whole("", w.update), w.b.whole(update.ID, w.update)
	update.Run = func(ctx context.Context, c app.Call) (app.Answer, error) {
		var in struct{ Health, Note *string }
		if err := c.Decode(&in); err != nil {
			return app.Answer{}, err
		}
		if in.Health != nil || in.Note != nil {
			return once(ctx, c)
		}
		return plain(ctx, c)
	}
	return []app.Action{
		spec("item.setEpic", "Set epic", "item epic", "Puts an item in an epic of its project, or takes it out. "+
			"Give the short ID, the id, the key or the title of the epic, or `none`.", w.setEpic,
			required("key", app.ArgString, "The item key, for example OVERSIRE-12."),
			required("epic", app.ArgString, "The short ID, the id, the key or the title of the epic. `none` takes the item out of its epic.")),
		create,
		update,
		spec("epic.close", "Close epic", "epic close", "Sets an epic to done. An epic with open items does not close.", w.close, optional, epic),
		spec("epic.autoClose", "Epic auto-close", "epic auto-close", "Reads or sets the Epic auto-close setting of a project. "+
			"When it is on, OverSire sets an epic to Done when all its items are done, and opens a done epic again when an item of it "+
			"opens or an open item is added. Without `on`, it reads the setting. Returns {project, on}.",
			w.autoClose, project, arg("on", app.ArgBool, "True closes an epic when all its items are done, and opens it again "+
				"for an open item. Omit it to read the setting.")),
		spec("epic.addItems", "Add items to epic", "epic add", "Puts items in an epic of their project. An item sits in one epic only.",
			w.addItems, optional, epic, keys),
		spec("epic.removeItems", "Remove items from epic", "epic remove", "Takes items out of their epic. The items stay in their project.",
			w.removeItems, project, keys),
	}
}

// epicTracker is a tracker with epics.
type epicTracker interface {
	source.Tracker
	source.EpicTracker
}

// tracker gives the epic tracker of a project.
func (w *EpicWrites) tracker(ctx context.Context, s Snap) (epicTracker, error) {
	t, err := w.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	epics, ok := t.(epicTracker)
	if !ok || !source.Has(t, source.CapEpics) {
		return nil, app.NotAllowed("%s has no epics.", w.b.o.Vendors.Name(t.ID()))
	}
	return epics, nil
}

// target decodes the args into in and finds the epic of the args with its tracker.
func (w *EpicWrites) target(ctx context.Context, c app.Call, in any, of *epicArgs) (EpicHit, epicTracker, error) {
	if err := c.Decode(in); err != nil {
		return EpicHit{}, nil, err
	}
	hit, err := w.b.Epic(of.Epic, of.Project)
	if err != nil {
		return EpicHit{}, nil, err
	}
	t, err := w.tracker(ctx, hit.Project)
	return hit, t, err
}

// CloseEpic sets an epic to done. The poll writes its row with who. why is the reason of a close with no command.
func (b *Board) CloseEpic(ctx context.Context, who event.Actor, p session.ProjectRef, t source.Tracker, e source.Epic,
	why source.Cause) error {
	ctx = source.WithCause(withCommand(b.caller(ctx, who)), why)
	done := source.EpicDone
	e, err := b.editEpic(ctx, who, p, t, e, source.EpicPatch{State: &done})
	if err != nil {
		return err
	}
	b.epicWrote(ctx, who, p, e, nil)
	return nil
}

// OpenEpic sets a done epic to active again. why tells the open item.
func (b *Board) OpenEpic(ctx context.Context, who event.Actor, p session.ProjectRef, t source.Tracker, e source.Epic,
	why source.Cause) error {
	ctx = source.WithCause(withCommand(b.caller(ctx, who)), why)
	active := source.EpicActive
	e, err := b.editEpic(ctx, who, p, t, e, source.EpicPatch{State: &active})
	if err != nil {
		return err
	}
	s, err := b.Project(p.StoreKey())
	if err != nil {
		return err
	}
	row := &event.Draft{Kind: "epic.updated", Item: e.EventKey(), Project: strings.ToLower(s.Summary.Identifier),
		Summary: e.Title + " updated: state. " + why.Text}
	row.Payload, _ = json.Marshal(map[string]any{"epic": e.ID, "title": e.Title, "fields": []string{"state"},
		"state": active, "reason": why.Reason}) // strings only
	b.epicWrote(ctx, who, p, e, row)
	return nil
}

// editEpic writes a patch of an epic, and gives the epic as it is then. At a linked tracker the write can go later.
func (b *Board) editEpic(ctx context.Context, who event.Actor, p session.ProjectRef, t source.Tracker, e source.Epic,
	patch source.EpicPatch) (source.Epic, error) {
	c := &change{Who: who, Op: source.Op{Item: session.ItemRef{Project: p, Key: e.EventKey()}, Epic: e, EditEpic: &patch}}
	held, err := b.send(ctx, t, c)
	if err != nil {
		return e, err
	}
	e = c.Op.Epic
	patchEpic(&e, patch) // a change that went through the list did not get the epic of the tracker
	if !held {
		b.showEpicChange(p, e)
	}
	return e, nil
}

// epicWrote follows a write to an epic: it writes the row, and reads the project again with the actor of the change.
func (b *Board) epicWrote(ctx context.Context, who event.Actor, p session.ProjectRef, e source.Epic, row *event.Draft) {
	m := mark(who, e.ID, "")
	m.Kind = "epic"
	b.Wrote(ctx, who, "epic-update", row, vendors.VendorRefresh{Projects: []session.ProjectRef{p}, Marks: []vendors.VendorMark{m}})
}

// move puts the items in the epic, or takes them out with an empty epic. A built-in project moves all of them or none.
// Each item gets its mark. The project is read one time, also after a failure.
func (w *EpicWrites) move(ctx context.Context, who event.Actor, s Snap, t epicTracker, items []source.Item, epic source.Epic) error {
	p := s.Summary.Ref
	var failed error
	err := Atomic(ctx, t, func(at source.Tracker, follow func(func())) error {
		for n, i := range items {
			held, err := w.b.send(ctx, at, &change{Who: who, Op: source.Op{Item: i.Ref(p), SetEpic: true, Epic: epic}})
			if err != nil {
				failed = fmt.Errorf("%s did not move. %w", i.Key, err)
				if n > 0 {
					failed = fmt.Errorf("%w %d before it moved.", failed, n) //nolint:staticcheck // a person reads the text
				}
				break
			}
			if !held {
				follow(func() { w.b.marked(ctx, p, i.Key, mark(who, i.ID, ""), func(i *source.Item) { i.EpicID = epic.ID }) })
			}
		}
		return nil
	})
	w.b.Wrote(ctx, who, "", nil, vendors.VendorRefresh{Projects: []session.ProjectRef{p}})
	return cmp.Or(failed, err)
}

func (w *EpicWrites) setEpic(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Key, Epic string }
	it, s, err := w.b.open(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	t, err := w.tracker(ctx, s)
	if err != nil {
		return app.Answer{}, err
	}
	epic, summary := source.Epic{}, it.Item.Key+" is in no epic."
	if !strings.EqualFold(in.Epic, "none") {
		hit, err := w.b.Epic(in.Epic, s.Summary.Ref.StoreKey())
		if err != nil {
			return app.Answer{}, err
		}
		epic, summary = hit.Epic, fmt.Sprintf("%s is in %s.", it.Item.Key, hit.Epic.Title)
	}
	if err := w.move(ctx, c.Who, s, t, []source.Item{it.Item}, epic); err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: summary}, nil
}

// epicDay reads a day of an epic as YYYY-MM-DD, in the time zone of the machine.
func epicDay(name, text string) (time.Time, error) {
	d, err := time.ParseInLocation(time.DateOnly, text, time.Local)
	if err != nil {
		return d, app.NotAllowed("%s must be a date as YYYY-MM-DD.", name)
	}
	return d, nil
}

func (w *EpicWrites) create(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project, Title, Goal, Lead string
		TargetDate, StartDate      *string
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s, err := w.b.Project(in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	t, err := w.tracker(ctx, s)
	if err != nil {
		return app.Answer{}, err
	}
	if strings.TrimSpace(in.Title) == "" {
		return app.Answer{}, app.NotAllowed("Give a title.")
	}
	draft := source.EpicDraft{Title: in.Title, Goal: in.Goal, Lead: in.Lead}
	for _, d := range []struct {
		name  string
		given *string
		to    *time.Time
	}{{"targetDate", in.TargetDate, &draft.TargetDate}, {"startDate", in.StartDate, &draft.StartDate}} {
		if d.given == nil {
			continue
		}
		if *d.to, err = epicDay(d.name, *d.given); err != nil {
			return app.Answer{}, err
		}
	}
	e, err := t.CreateEpic(ctx, s.Summary.Ref, draft)
	if err != nil {
		return app.Answer{}, err
	}
	w.b.ShowEpic(s.Summary.Ref, e)
	w.b.epicWrote(ctx, c.Who, s.Summary.Ref, e, nil)
	return app.Answer{Summary: "Epic " + e.Title + " is made.",
		Data: map[string]any{"id": e.ID, "shortId": w.b.shortIDs()[epicSlot(e)]}}, nil
}

// epicUpdate is the args of epic.update. A nil field stays as it is.
type epicUpdate struct {
	epicArgs
	Title, Goal, State, TargetDate, StartDate, Lead, Health, Note *string
}

// posts tells that the call posts an epic update.
func (u epicUpdate) posts() bool { return u.Health != nil || u.Note != nil }

func (u epicUpdate) patch() (source.EpicPatch, error) {
	patch := source.EpicPatch{Title: u.Title, Goal: u.Goal, Lead: u.Lead}
	if u.Lead != nil && strings.EqualFold(*u.Lead, "none") {
		patch.Lead = new(string)
	}
	if u.State != nil {
		state := source.EpicState(strings.ToLower(*u.State))
		if !slices.Contains(epicStates(), state) {
			return patch, app.NotAllowed("No state %s. Use: planned, active, paused, done, canceled.", *u.State)
		}
		patch.State = &state
	}
	for _, d := range []struct {
		name  string
		given *string
		to    **time.Time
	}{{"targetDate", u.TargetDate, &patch.TargetDate}, {"startDate", u.StartDate, &patch.StartDate}} {
		if d.given == nil {
			continue
		}
		day := time.Time{}
		if !strings.EqualFold(*d.given, "none") {
			var err error
			if day, err = epicDay(d.name, *d.given); err != nil {
				return patch, err
			}
		}
		*d.to = &day
	}
	return patch, nil
}

// row is the event row of the update of hit. e is the epic after the writes, title its new title.
func (u epicUpdate) row(hit EpicHit, e source.Epic, patch source.EpicPatch, health source.EpicHealth) (row *event.Draft, title string) {
	title = hit.Epic.Title
	if u.Title != nil {
		title = *u.Title
	}
	fields := []string{}
	for _, f := range []struct {
		name  string
		given *string
	}{{"title", u.Title}, {"goal", u.Goal}, {"state", u.State}, {"targetDate", u.TargetDate}, {"startDate", u.StartDate},
		{"lead", u.Lead}, {"health", u.Health}, {"note", u.Note}} {
		if f.given != nil {
			fields = append(fields, f.name)
		}
	}
	payload := map[string]any{"epic": e.ID, "title": title, "fields": fields}
	if patch.State != nil {
		payload["state"] = *patch.State
	}
	if health != "" {
		payload["health"] = health
	}
	row = &event.Draft{Kind: "epic.updated", Item: hit.Epic.EventKey(), Project: strings.ToLower(hit.Project.Summary.Identifier),
		Summary: title + " updated: " + strings.Join(fields, ", ")}
	row.Payload, _ = json.Marshal(payload) // strings only
	return row, title
}

// health gives the health of the args. A call that posts an update needs a tracker that takes it.
func (w *EpicWrites) health(t epicTracker, u epicUpdate) (health source.EpicHealth, err error) {
	if !u.posts() {
		return "", nil
	}
	if _, ok := t.(source.EpicUpdater); !ok || !source.Has(t, source.CapEpicHealth) {
		return "", app.NotAllowed("%s has no epic health.", w.b.o.Vendors.Name(t.ID()))
	}
	if u.Health != nil {
		health = source.EpicHealth(strings.ToLower(*u.Health))
		if healthLabel(health) == "" {
			return "", app.NotAllowed("No health %s. Use: on_track, at_risk, off_track.", *u.Health)
		}
	}
	return health, nil
}

func (w *EpicWrites) update(ctx context.Context, c app.Call) (app.Answer, error) {
	var in epicUpdate
	hit, t, err := w.target(ctx, c, &in, &in.epicArgs)
	if err != nil {
		return app.Answer{}, err
	}
	health, err := w.health(t, in)
	if err != nil {
		return app.Answer{}, err
	}
	patch, err := in.patch()
	if err != nil {
		return app.Answer{}, err
	}
	edits, posts := patch != (source.EpicPatch{}), in.posts()
	if !edits && !posts {
		return app.Answer{}, app.NotAllowed("Give a field to change.")
	}
	p, e := hit.Project.Summary.Ref, hit.Epic
	if edits {
		if e, err = w.b.editEpic(ctx, c.Who, p, t, e, patch); err != nil {
			return app.Answer{}, err
		}
	}
	if posts {
		post := source.EpicPost{Health: health}
		if in.Note != nil {
			post.Body = *in.Note
		}
		held, err := w.b.send(ctx, t, &change{Who: c.Who,
			Op: source.Op{Item: session.ItemRef{Project: p, Key: e.EventKey()}, Epic: e, Post: &post}})
		if err != nil {
			if edits {
				w.b.epicWrote(ctx, c.Who, p, e, nil)
			}
			return app.Answer{}, err
		}
		if health != "" && !held {
			e.Health = health
			w.b.showEpicChange(p, e)
		}
	}
	row, title := in.row(hit, e, patch, health)
	w.b.epicWrote(ctx, c.Who, p, e, row)
	return app.Answer{Summary: "Epic " + title + " is updated."}, nil
}

func (w *EpicWrites) close(ctx context.Context, c app.Call) (app.Answer, error) {
	var in epicArgs
	hit, t, err := w.target(ctx, c, &in, &in)
	if err != nil {
		return app.Answer{}, err
	}
	if hit.Epic.State.Closed() {
		return app.Answer{}, app.NotAllowed("%s is %s already.", hit.Epic.Title, hit.Epic.State)
	}
	switch open := hit.Project.rollup(hit.Epic, civilDay(w.b.o.Now())).open; {
	case open == 1:
		return app.Answer{}, app.NotAllowed("1 item is open.")
	case open > 1:
		return app.Answer{}, app.NotAllowed("%d items are open.", open)
	}
	if err := w.b.CloseEpic(ctx, c.Who, hit.Project.Summary.Ref, t, hit.Epic, source.Cause{}); err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: "Epic " + hit.Epic.Title + " is done."}, nil
}

// autoClose reads or sets the setting closeDoneEpics of a project. It is on when the config has no value.
func (w *EpicWrites) autoClose(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string
		On      *bool
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s, err := w.b.Project(in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	if _, err := w.tracker(ctx, s); err != nil {
		return app.Answer{}, err
	}
	on := true
	err = w.b.o.Settings.EditProject(ctx, c.Who, s.Summary.Identifier, func(project, _ map[string]any) ([]string, error) {
		if v, ok := project["closeDoneEpics"].(bool); ok {
			on = v
		}
		if in.On == nil || *in.On == on {
			return nil, nil
		}
		on = *in.On
		project["closeDoneEpics"] = on
		return []string{"epicAutoClose"}, nil
	})
	if err != nil {
		return app.Answer{}, err
	}
	word := "off"
	if on {
		word = "on"
	}
	return app.Answer{Summary: fmt.Sprintf("Epic auto-close is %s for %s.", word, s.Summary.Identifier),
		Data: map[string]any{"project": s.Summary.Identifier, "on": on}}, nil
}

// loaded gives the items of the keys in the project. It refuses the call when one is not there.
func (b *Board) loaded(s Snap, keys []string) ([]source.Item, error) {
	if len(keys) == 0 {
		return nil, app.NotAllowed("Give the item keys.")
	}
	out := make([]source.Item, len(keys))
	for n, key := range keys {
		it, err := b.Item(key)
		if err != nil && !app.Refused(err) {
			return nil, err
		}
		if err != nil || it.Project.Summary.Ref.StoreKey() != s.Summary.Ref.StoreKey() {
			return nil, app.NotAllowed("%s has no loaded item %s.", s.Summary.Identifier, strings.ToUpper(key))
		}
		out[n] = it.Item
	}
	return out, nil
}

func areIn(n int) string {
	if n == 1 {
		return "1 item is"
	}
	return fmt.Sprintf("%d items are", n)
}

func (w *EpicWrites) addItems(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		epicArgs
		Keys []string
	}
	hit, t, err := w.target(ctx, c, &in, &in.epicArgs)
	if err != nil {
		return app.Answer{}, err
	}
	items, err := w.b.loaded(hit.Project, in.Keys)
	if err != nil {
		return app.Answer{}, err
	}
	if err := w.move(ctx, c.Who, hit.Project, t, items, hit.Epic); err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: fmt.Sprintf("%s in %s.", areIn(len(items)), hit.Epic.Title)}, nil
}

func (w *EpicWrites) removeItems(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string
		Keys    []string
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s, err := w.b.Project(in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	t, err := w.tracker(ctx, s)
	if err != nil {
		return app.Answer{}, err
	}
	items, err := w.b.loaded(s, in.Keys)
	if err != nil {
		return app.Answer{}, err
	}
	all := len(items)
	items = slices.DeleteFunc(items, func(i source.Item) bool { return i.EpicID == "" })
	if err := w.move(ctx, c.Who, s, t, items, source.Epic{}); err != nil {
		return app.Answer{}, err
	}
	summary := areIn(len(items)) + " in no epic."
	if none := all - len(items); none > 0 {
		summary += fmt.Sprintf(" %d had no epic.", none)
	}
	return app.Answer{Summary: summary}, nil
}
