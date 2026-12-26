package work

import (
	"context"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// folderBinder sets the worktree folders of items (binding.Binder). A draft has one that sets none.
type folderBinder interface {
	Bind(context.Context, server.Who, binding.Subject, binding.Request, string) (wire.WorktreeBinding, error)
	Ensure(context.Context, server.Who, binding.Subject, string) (wire.WorktreeBinding, error)
}

// Creates makes new items and binds their worktrees (OVERSIRE-1264).
type Creates struct {
	b      *Board
	binder folderBinder
}

func NewCreates(b *Board, binder *binding.Binder) *Creates { return &Creates{b, binder} }

// bindArgs are the folder args of a call. An empty one takes the default.
type bindArgs struct {
	Worktree         string `json:"worktree"`
	Machine          string `json:"machine"`
	Branch           string `json:"branch"`
	ShareParentGroup bool   `json:"shareParentGroup"`
}

func (a bindArgs) request() binding.Request {
	return binding.Request{Group: a.Worktree, Machine: a.Machine, Branch: a.Branch, ShareParent: a.ShareParentGroup}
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
	Ref     wire.ItemRef
	Summary string
	Binding *wire.WorktreeBinding // nil: no binding
}

// Actions gives the entries of the table.
func (c *Creates) Actions() []action.Spec {
	arg := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help}
	}
	required := func(name string, help string) action.Arg {
		return action.Arg{Name: name, Type: action.String, Help: help, Required: true}
	}
	folder := []action.Arg{
		arg("worktree", action.String, "The worktree group folder: a path relative to the workspace root, an absolute path, or a template with {key}. Default .wt/{key}."),
		arg("machine", action.String, "The machine that holds the folder. Default: the machine that runs the sessions."),
		arg("branch", action.String, "The planned branch. Default: the branch template of the project."),
		arg("shareParentGroup", action.Bool, "True: the sub-item works in the group of its parent."),
	}
	return []action.Spec{
		{ID: "item.create", Title: "New item", Kind: action.Change, Command: "item create",
			Help: "Makes a work item in a project. Returns its key, id and url.", Run: c.b.whole("item.create", c.create),
			Args: append([]action.Arg{required("project", "The project identifier, for example OVERSIRE."), required("title", "The title."),
				arg("body", action.String, "The Markdown description."), arg("status", action.String, "A status name, id or category word."),
				arg("priority", action.String, "A priority name."), arg("parent", action.String, "The key of the parent item."),
				arg("labels", action.Strings, "Label names. See project.labels."), arg("epic", action.String, "The epic id or title in the project."),
				arg("startDate", action.String, "The start day as YYYY-MM-DD."), arg("dueDate", action.String, "The due day as YYYY-MM-DD."),
				arg("estimate", action.String, "The estimate in the units of the tracker, for example M for Big Timer.")}, folder...)},
		{ID: "item.bindWorktree", Title: "Bind worktree", Kind: action.Change, Command: "item bind",
			Help: "Sets the fixed worktree folder of an item. The daemon finds its review through it.", Run: c.bindWorktree,
			Args: append([]action.Arg{required("key", "The item key, for example OVERSIRE-12.")}, folder...)},
	}
}

func (c *Creates) create(ctx context.Context, call action.Call) (action.Answer, error) {
	var in NewItem
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	made, err := c.Create(ctx, call.Who, in)
	if err != nil {
		return action.Answer{}, err
	}
	data := map[string]any{"key": made.Ref.Key, "id": made.Ref.ID, "url": made.Ref.URL}
	if made.Binding != nil {
		data["worktree"] = folderData(*made.Binding)
	}
	return action.Answer{Summary: made.Summary, Data: data}, nil
}

// folderData is the `worktree` of an answer.
func folderData(b wire.WorktreeBinding) map[string]any {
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
	lm, err := Need[provider.LabelManager](c.b, t, "labels")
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
func (c *Creates) Create(ctx context.Context, w server.Who, d NewItem) (Made, error) {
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
	draft := provider.ItemDraft{Title: d.Title, BodyMarkdown: strings.TrimSpace(d.Body)}
	if d.Status != "" {
		o, ok := s.named(d.Status)
		if !ok {
			return Made{}, action.NotAllowed("No status %s. Use: %s.", d.Status, optionNames(s.StatusOptions))
		}
		draft.Status = o.ID
	}
	if d.Priority != "" {
		if err := wr.needs(provider.CapPriority, "priority"); err != nil {
			return Made{}, err
		}
		o, ok := findOption(provider.Priorities, d.Priority)
		if !ok {
			return Made{}, action.NotAllowed("No priority %s. Use: %s.", d.Priority, optionNames(provider.Priorities))
		}
		draft.Priority = o.ID
	}
	parent := ""
	if d.Parent != "" {
		if err := wr.needs(provider.CapSubItems, "sub-items"); err != nil {
			return Made{}, err
		}
		it, err := c.b.Item(d.Parent)
		if err != nil {
			return Made{}, err
		}
		parent, draft.Parent = it.Item.Key, it.Item.ID
	}
	var epics provider.EpicTracker
	var epic provider.Epic
	if d.Epic != "" {
		var ok bool
		if epics, ok = t.(provider.EpicTracker); !ok || !provider.Has(t, provider.CapEpics) {
			return Made{}, action.NotAllowed("%s has no epics.", s.Summary.Identifier)
		}
		hit, err := c.b.Epic(d.Epic, s.Summary.Identifier)
		if err != nil {
			return Made{}, err
		}
		epic = hit.Epic
	}
	var labels []string
	if len(d.Labels) > 0 {
		lm, err := Need[provider.LabelManager](c.b, t, "labels")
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
				return Made{}, action.NotAllowed("No label %s. Use: %s.", word, optionNames(all))
			}
			if !slices.Contains(draft.Labels, l.ID) {
				draft.Labels, labels = append(draft.Labels, l.ID), append(labels, l.Name)
			}
		}
	}
	var dates wire.ItemPatch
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
	b, err := c.binder.Bind(ctx, w, binding.Subject{Key: ref.Key, Title: d.Title, Parent: parent, Project: project}, d.request(), "create")
	if err != nil {
		tail += ". No worktree binding: " + strings.TrimSuffix(err.Error(), ".")
	} else {
		made.Binding = &b
	}
	made.Summary = ref.Key + " is made" + tail + "."
	c.b.Wrote(ctx, w, "", nil, wire.VendorRefresh{Projects: []wire.ProjectRef{project}, Marks: []wire.VendorMark{mark(w, ref.ID, "")}})
	return made, nil
}

// show keeps the made item in view until a read has it, so the next command finds it.
func (c *Creates) show(s Snap, d provider.ItemDraft, ref wire.ItemRef, labels []string, epicID string) {
	at := c.b.o.Now()
	item := provider.Item{ID: ref.ID, Key: ref.Key, URL: ref.URL, Title: d.Title, Body: d.BodyMarkdown, StatusOptionID: d.Status,
		Fields: map[string]string{}, Assignees: []string{}, Labels: append([]string{}, labels...), Author: s.Me, ParentID: d.Parent,
		EpicID: epicID, CreatedAt: at, UpdatedAt: at, ActivityAt: at}
	patched(wire.ItemPatch{Priority: &d.Priority, StartDate: &d.StartDate, DueDate: &d.DueDate, Estimate: &d.Estimate})(&item)
	c.b.ShowItem(s.Summary.Ref, item)
}

func (c *Creates) bindWorktree(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
		bindArgs
	}
	it, _, err := c.b.open(ctx, call, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	b, err := c.binder.Bind(ctx, call.Who, it.Subject(), in.request(), "link")
	if err != nil {
		return action.Answer{}, action.NotAllowed("No worktree binding for %s: %s", it.Item.Key, err)
	}
	return action.Answer{Summary: it.Item.Key + " works in " + b.Group + " on " + b.Machine + ".",
		Data: map[string]any{"key": it.Item.Key, "worktree": folderData(b)}}, nil
}

// Subject gives the item as the binder takes it, with the key of its loaded parent.
func (i Item) Subject() binding.Subject {
	p, _ := Snap{ProjectSnapshot: i.Project}.item(i.Item.ParentID)
	return binding.Subject{Key: i.Item.Key, Title: i.Item.Title, Parent: p.Key, Project: i.Project.Summary.Ref}
}
