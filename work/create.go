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
	in, err := c.check(ctx, &write{b: c.b, who: w, s: s, t: t}, d)
	if err != nil {
		return Made{}, err
	}

	ref, err := t.Create(ctx, project, in.draft)
	if err != nil {
		return Made{}, err
	}
	made := Made{Ref: ref}
	tail, epicID := "", ""
	if in.parent != "" {
		tail = " under " + in.parent
	}
	if in.epics != nil {
		if err := in.epics.SetEpic(ctx, ref, in.epic.ID); err != nil {
			tail += ". It is not in " + in.epic.Title + ": " + err.Error()
		} else {
			tail, epicID = tail+" in "+in.epic.Title, in.epic.ID
		}
	}
	c.show(s, in.draft, ref, in.labels, epicID)
	b, err := c.binder.Bind(ctx, w, twork.Subject{Key: ref.Key, Title: d.Title, Parent: in.parent, Project: project}, d.request(), "create")
	if err != nil {
		tail += ". No worktree binding: " + strings.TrimSuffix(err.Error(), ".")
	} else {
		made.Binding = &b
	}
	made.Summary = ref.Key + " is made" + tail + "."
	c.b.Wrote(ctx, w, "", nil, vendors.VendorRefresh{Projects: []session.ProjectRef{project}, Marks: []vendors.VendorMark{mark(w, ref.ID, "")}})
	return made, nil
}

// checked is a new item that passed all checks.
type checked struct {
	draft  source.ItemDraft
	parent string             // the key of the parent
	epics  source.EpicTracker // nil: no epic
	epic   source.Epic
	labels []string // the names of the labels
}

// check does all checks of d, in one order. It writes nothing.
func (c *Creates) check(ctx context.Context, wr *write, d NewItem) (checked, error) {
	out := checked{draft: source.ItemDraft{Title: d.Title, BodyMarkdown: strings.TrimSpace(d.Body)}}
	if err := wr.options(d.Status, d.Priority, &out.draft); err != nil {
		return out, err
	}
	if d.Parent != "" {
		if err := wr.needs(source.CapSubItems, "sub-items"); err != nil {
			return out, err
		}
		it, err := c.b.Item(d.Parent)
		if err != nil {
			return out, err
		}
		out.parent, out.draft.Parent = it.Item.Key, it.Item.ID
	}
	if d.Epic != "" {
		var ok bool
		if out.epics, ok = wr.t.(source.EpicTracker); !ok || !source.Has(wr.t, source.CapEpics) {
			return out, app.NotAllowed("%s has no epics.", wr.s.Summary.Identifier)
		}
		hit, err := c.b.Epic(d.Epic, wr.s.Summary.Identifier)
		if err != nil {
			return out, err
		}
		out.epic = hit.Epic
	}
	if len(d.Labels) > 0 {
		var err error
		if out.draft.Labels, out.labels, err = wr.newLabels(ctx, d.Labels); err != nil {
			return out, err
		}
	}
	var dates source.ItemPatch
	if err := d.apply(wr, &dates); err != nil {
		return out, err
	}
	set := func(to, from *string) {
		if from != nil {
			*to = *from
		}
	}
	set(&out.draft.StartDate, dates.StartDate)
	set(&out.draft.DueDate, dates.DueDate)
	set(&out.draft.Estimate, dates.Estimate)
	return out, nil
}

// options puts the status and the priority of the names into d. An empty name sets none.
func (w *write) options(status, priority string, d *source.ItemDraft) error {
	if status != "" {
		o, ok := w.s.named(status)
		if !ok {
			return app.NotAllowed("No status %s. Use: %s.", status, optionNames(w.s.StatusOptions))
		}
		d.Status = o.ID
	}
	if priority != "" {
		if err := w.needs(source.CapPriority, "priority"); err != nil {
			return err
		}
		o, ok := findOption(source.Priorities, priority)
		if !ok {
			return app.NotAllowed("No priority %s. Use: %s.", priority, optionNames(source.Priorities))
		}
		d.Priority = o.ID
	}
	return nil
}

// newLabels gives the ids and the names of the labels of a new item, each one time.
func (w *write) newLabels(ctx context.Context, words []string) (ids, names []string, err error) {
	lm, err := Need[source.LabelManager](w.b, w.t, "labels")
	if err != nil {
		return nil, nil, err
	}
	all, err := lm.Labels(ctx, w.s.Summary.Ref)
	if err != nil {
		return nil, nil, err
	}
	for _, word := range words {
		l, ok := findOption(all, word)
		if !ok {
			return nil, nil, app.NotAllowed("No label %s. Use: %s.", word, optionNames(all))
		}
		if !slices.Contains(ids, l.ID) {
			ids, names = append(ids, l.ID), append(names, l.Name)
		}
	}
	return ids, names, nil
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
