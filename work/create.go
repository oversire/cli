package work

import (
	"context"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// Branches sets the worktree folders of items (binding.Binder). A draft has one that sets none.
type Branches interface {
	Bind(context.Context, event.Actor, twork.Subject, twork.Request, string) (twork.WorktreeBinding, error)
	Ensure(context.Context, event.Actor, twork.Subject, string) (twork.WorktreeBinding, error)
}

// Creates makes new items and binds their worktrees (OVERSIRE-1264).
type Creates struct {
	b      *Board
	binder Branches
}

func NewCreates(b *Board, binder Branches) *Creates { return &Creates{b, binder} }

// bindArgs are the folder args of a call. An empty one takes the default.
type bindArgs struct {
	Worktree         string `json:"worktree"`
	Machine          string `json:"machine"`
	Branch           string `json:"branch"`
	ShareParentGroup bool   `json:"shareParentGroup"`
}

func (a bindArgs) request() twork.Request {
	return twork.Request{Group: a.Worktree, Machine: a.Machine, Branch: a.Branch, ShareParent: a.ShareParentGroup}
}

// NewItem is an item to make. An empty field is not set.
type NewItem struct {
	Project  string   `json:"project"` // identifier, name or store key
	Title    string   `json:"title"`
	Body     string   `json:"body"`     // Markdown
	Status   string   `json:"status"`   // a status name, id or category word
	Priority string   `json:"priority"` // a priority name or id
	Parent   string   `json:"parent"`   // an item key
	Epic     string   `json:"epic"`     // an epic id or title in the project
	Labels   []string `json:"labels"`   // label names or ids
	schedule
	bindArgs
}

// Made is a new item. Summary tells what did not work after the create.
type Made struct {
	Ref     session.ItemRef
	Summary string
	Binding *twork.WorktreeBinding // nil: no binding
}

// Actions gives the entries of the table.
func (c *Creates) Actions() []app.Action {
	arg := func(name string, t app.ActionArgType, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: t, Help: help}
	}
	required := func(name string, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: app.ArgString, Help: help, Required: true}
	}
	folder := []app.ActionArg{
		arg("worktree", app.ArgString, "The worktree group folder: a path relative to the workspace root, an absolute path, or a template with {key}. Default .wt/{key}."),
		arg("machine", app.ArgString, "The machine that holds the folder. Default: the machine that runs the sessions."),
		arg("branch", app.ArgString, "The planned branch. Default: the branch template of the project."),
		arg("shareParentGroup", app.ArgBool, "True: the sub-item works in the group of its parent."),
	}
	return []app.Action{
		{ID: "item.create", Title: "New item", Kind: app.ActionChange, Command: "item create",
			Help: "Makes a work item in a project. Returns its key, id and url.", Run: c.b.whole("item.create", c.create),
			Args: append([]app.ActionArg{required("project", "The project identifier, for example OVERSIRE."), required("title", "The title."),
				arg("body", app.ArgString, "The Markdown description."), arg("status", app.ArgString, "A status name, id or category word."),
				arg("priority", app.ArgString, "A priority name."), arg("parent", app.ArgString, "The key of the parent item."),
				arg("labels", app.ArgStrings, "Label names. See project.labels."), arg("epic", app.ArgString, "The epic id or title in the project."),
				arg("startDate", app.ArgString, "The start day as YYYY-MM-DD."), arg("dueDate", app.ArgString, "The due day as YYYY-MM-DD."),
				arg("estimate", app.ArgString, "The estimate in the units of the tracker, for example M for Big Timer.")}, folder...)},
		{ID: "item.bindWorktree", Title: "Bind worktree", Kind: app.ActionChange, Command: "item bind",
			Help: "Sets the fixed worktree folder of an item. The daemon finds its review through it.", Run: c.bindWorktree,
			Args: append([]app.ActionArg{required("key", "The item key, for example OVERSIRE-12.")}, folder...)},
	}
}

func (c *Creates) create(ctx context.Context, call app.Call) (app.Answer, error) {
	var in NewItem
	if err := call.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	made, err := c.Create(ctx, call.Who, in)
	if err != nil {
		return app.Answer{}, err
	}
	data := map[string]any{"key": made.Ref.Key, "id": made.Ref.ID, "url": made.Ref.URL}
	if made.Binding != nil {
		data["worktree"] = folderData(*made.Binding)
	}
	return app.Answer{Summary: made.Summary, Data: data}, nil
}

// folderData is the `worktree` of an answer.
func folderData(b twork.WorktreeBinding) map[string]any {
	d := map[string]any{"group": b.Group, "root": b.Root, "machine": b.Machine, "branch": b.Branch, "mode": b.Mode, "dir": b.Dir()}
	if b.Parent != "" {
		d["parent"] = b.Parent
	}
	return d
}

// Known gives the names that are labels of the project. A failed read gives none.
func (c *Creates) Known(ctx context.Context, project string, names []string) []string {
	s, err := c.b.Project(project)
	if err != nil {
		return nil
	}
	t, err := c.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return nil
	}
	lm, err := Need[source.LabelManager](c.b, t, "labels")
	if err != nil {
		return nil
	}
	all, err := lm.Labels(ctx, s.Summary.Ref)
	if err != nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool {
		_, ok := findOption(all, n)
		return !ok
	})
}

// Create makes the item at its tracker and binds its folder. It does all checks before the first write. After the item
// is there, a failure is not an error: the summary tells it.
func (c *Creates) Create(ctx context.Context, w event.Actor, d NewItem) (Made, error) {
	s, err := c.b.Project(d.Project)
	if err != nil {
		return Made{}, err
	}
	project := s.Summary.Ref
	t, err := c.b.Tracker(ctx, project.Account)
	if err != nil {
		return Made{}, err
	}
	wr := &write{b: c.b, who: w, s: s, t: t}
	draft := source.ItemDraft{Title: d.Title, BodyMarkdown: strings.TrimSpace(d.Body)}
	if d.Status != "" {
		o, ok := s.named(d.Status)
		if !ok {
			return Made{}, app.NotAllowed("No status %s. Use: %s.", d.Status, optionNames(s.StatusOptions))
		}
		draft.Status = o.ID
	}
	if d.Priority != "" {
		if err := wr.needs(source.CapPriority, "priority"); err != nil {
			return Made{}, err
		}
		o, ok := findOption(source.Priorities, d.Priority)
		if !ok {
			return Made{}, app.NotAllowed("No priority %s. Use: %s.", d.Priority, optionNames(source.Priorities))
		}
		draft.Priority = o.ID
	}
	parent := ""
	if d.Parent != "" {
		if err := wr.needs(source.CapSubItems, "sub-items"); err != nil {
			return Made{}, err
		}
		it, err := c.b.Item(d.Parent)
		if err != nil {
			return Made{}, err
		}
		parent, draft.Parent = it.Item.Key, it.Item.ID
	}
	var epics source.EpicTracker
	var epic source.Epic
	if d.Epic != "" {
		var ok bool
		if epics, ok = t.(source.EpicTracker); !ok || !source.Has(t, source.CapEpics) {
			return Made{}, app.NotAllowed("%s has no epics.", s.Summary.Identifier)
		}
		hit, err := c.b.Epic(d.Epic, s.Summary.Identifier)
		if err != nil {
			return Made{}, err
		}
		epic = hit.Epic
	}
	var labels []string
	if len(d.Labels) > 0 {
		lm, err := Need[source.LabelManager](c.b, t, "labels")
		if err != nil {
			return Made{}, err
		}
		all, err := lm.Labels(ctx, project)
		if err != nil {
			return Made{}, err
		}
		for _, word := range d.Labels {
			l, ok := findOption(all, word)
			if !ok {
				return Made{}, app.NotAllowed("No label %s. Use: %s.", word, optionNames(all))
			}
			if !slices.Contains(draft.Labels, l.ID) {
				draft.Labels, labels = append(draft.Labels, l.ID), append(labels, l.Name)
			}
		}
	}
	var dates source.ItemPatch
	if err := d.schedule.apply(wr, &dates); err != nil {
		return Made{}, err
	}
	set := func(to, from *string) {
		if from != nil {
			*to = *from
		}
	}
	set(&draft.StartDate, dates.StartDate)
	set(&draft.DueDate, dates.DueDate)
	set(&draft.Estimate, dates.Estimate)

	ref, err := t.Create(ctx, project, draft)
	if err != nil {
		return Made{}, err
	}
	made := Made{Ref: ref}
	tail, epicID := "", ""
	if parent != "" {
		tail = " under " + parent
	}
	if epics != nil {
		if err := epics.SetEpic(ctx, ref, epic.ID); err != nil {
			tail += ". It is not in " + epic.Title + ": " + err.Error()
		} else {
			tail, epicID = tail+" in "+epic.Title, epic.ID
		}
	}
	c.show(s, draft, ref, labels, epicID)
	b, err := c.binder.Bind(ctx, w, twork.Subject{Key: ref.Key, Title: d.Title, Parent: parent, Project: project}, d.request(), "create")
	if err != nil {
		tail += ". No worktree binding: " + strings.TrimSuffix(err.Error(), ".")
	} else {
		made.Binding = &b
	}
	made.Summary = ref.Key + " is made" + tail + "."
	c.b.Wrote(ctx, w, "", nil, vendors.VendorRefresh{Projects: []session.ProjectRef{project}, Marks: []vendors.VendorMark{mark(w, ref.ID, "")}})
	return made, nil
}

// show keeps the made item in view until a read has it, so the next command finds it.
func (c *Creates) show(s Snap, d source.ItemDraft, ref session.ItemRef, labels []string, epicID string) {
	at := c.b.o.Now()
	item := source.Item{ID: ref.ID, Key: ref.Key, URL: ref.URL, Title: d.Title, Body: d.BodyMarkdown, StatusOptionID: d.Status,
		Fields: map[string]string{}, Assignees: []string{}, Labels: append([]string{}, labels...), Author: s.Me, ParentID: d.Parent,
		EpicID: epicID, CreatedAt: at, UpdatedAt: at, ActivityAt: at}
	patched(source.ItemPatch{Priority: &d.Priority, StartDate: &d.StartDate, DueDate: &d.DueDate, Estimate: &d.Estimate})(&item)
	c.b.ShowItem(s.Summary.Ref, item)
}

func (c *Creates) bindWorktree(ctx context.Context, call app.Call) (app.Answer, error) {
	var in struct {
		Key string `json:"key"`
		bindArgs
	}
	it, _, err := c.b.open(ctx, call, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	b, err := c.binder.Bind(ctx, call.Who, it.Subject(), in.request(), "link")
	if err != nil {
		return app.Answer{}, app.NotAllowed("No worktree binding for %s: %s", it.Item.Key, err)
	}
	return app.Answer{Summary: it.Item.Key + " works in " + b.Group + " on " + b.Machine + ".",
		Data: map[string]any{"key": it.Item.Key, "worktree": folderData(b)}}, nil
}

// Subject gives the item as the binder takes it, with the key of its loaded parent.
func (i Item) Subject() twork.Subject {
	p, _ := Snap{ProjectSnapshot: i.Project}.item(i.Item.ParentID)
	return twork.Subject{Key: i.Item.Key, Title: i.Item.Title, Parent: p.Key, Project: i.Project.Summary.Ref}
}
