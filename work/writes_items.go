package work

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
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

// maxAttach is the largest file, in bytes, of the data form of item.attach and at a linked tracker.
const maxAttach = 10 << 20

// storedFile is a file of item.attach whose bytes the home has (PUT /v1/item-files/{sha256}).
type storedFile struct {
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
	SHA256   string `json:"sha256"`
}

var (
	relationKinds = []wire.RelationKind{wire.RelBlockedBy, wire.RelBlocks, wire.RelRelatesTo, wire.RelDuplicate}
	areaTag       = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

// ItemWrites changes loaded items: at their tracker, or in the home store (OVERSIRE-1264).
type ItemWrites struct {
	b   *Board
	rel *Relations
}

func NewItemWrites(b *Board, rel *Relations) *ItemWrites { return &ItemWrites{b, rel} }

type itemRun = func(context.Context, action.Call) (action.Answer, error)

// Actions gives the entries of the table.
func (w *ItemWrites) Actions() []action.Spec {
	arg := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help}
	}
	required := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help, Required: true}
	}
	key := required("key", action.String, "The item key, for example OVERSIRE-12.")
	start := arg("startDate", action.String, "The start day as YYYY-MM-DD. `none` or an empty text removes it.")
	due := arg("dueDate", action.String, "The due day as YYYY-MM-DD. `none` or an empty text removes it.")
	estimate := arg("estimate", action.String, "The estimate in the units of the tracker, for example M for Big Timer. `none` or an empty text removes it.")
	revision := arg("revision", action.Int, "The revision that you read. The write fails when the title or the body changed after it.")
	spec := func(id, title, command, help string, run itemRun, args ...action.Arg) action.Spec {
		return action.Spec{ID: id, Title: title, Kind: action.Change, Command: command, Help: help,
			Args: append([]action.Arg{key}, args...), Run: w.b.whole("", run)}
	}
	// once makes a repeat of a call that did not get its answer write no second time.
	once := func(s action.Spec, run itemRun) action.Spec {
		s.Run = w.b.whole(s.ID, run)
		return s
	}
	closeSub := spec("item.closeSubItems", "Close sub-items", "item close-sub-items",
		"Sets the open sub-items of an item to done, each with a comment. `keys` limits the list: keys or item ids.", w.closeSubItems,
		arg("keys", action.Strings, "The sub-item keys to close. Empty: all open sub-items."))
	closeSub.Kind, closeSub.HumanOnly = action.Outward, true
	markRead := spec("item.markRead", "Mark as read", "item read", "Clears the unread mark of an item.", w.markRead)
	markRead.HumanOnly = true
	return []action.Spec{
		spec("item.setStatus", "Set status", "item status", "Sets the status of an item. Give the status name or id, "+
			"or a category word: todo, progress, review, blocked or done. A parent with open sub-items does not close without `force`.", w.setStatus,
			required("status", action.String, "The status name, for example In Progress."),
			arg("force", action.Bool, "True closes a parent that has open sub-items."),
			arg("subItems", action.Bool, "True sets the open sub-items at all levels to the same status.")),
		spec("item.setPriority", "Set priority", "item priority", "Sets the priority of an item. Give the priority name or id.", w.setPriority,
			required("priority", action.String, "The priority name, for example high.")),
		spec("item.setLabels", "Set labels", "item label", "Sets the labels of an item. Give `labels` (ids or names) to set all of them, "+
			"or give `add` and `remove` to change some. An empty `labels` list removes all labels.", w.setLabels,
			arg("labels", action.Strings, "The label ids or names. They replace the labels of the item."),
			arg("add", action.Strings, "The label ids or names to add."), arg("remove", action.Strings, "The label ids or names to remove.")),
		spec("item.update", "Update item", "item parent",
			"Changes the title, the parent or other fields of an item, then adds relations. The parent `none` removes the parent.", w.update,
			arg("title", action.String, "The new title."),
			arg("parent", action.String, "The key of the new parent item. `none` or an empty text removes the parent."), start, due, estimate,
			arg("patch", action.Object, "The change: ItemPatch. `title`, `parent`, `startDate`, `dueDate` and `estimate` replace the same fields of it."),
			arg("relations", action.Objects, "The relations to add: [ItemRelation]."), revision),
		spec("item.edit", "Edit item", "item edit",
			"Sets the title, the Markdown description, the dates and the estimate of an item in one write. Only the given fields change.", w.edit,
			arg("title", action.String, "The title. Empty keeps it."), arg("body", action.String, "The Markdown description."), start, due, estimate,
			revision),
		once(spec("item.comment", "Comment", "item comment", "Adds a Markdown comment to an item.", nil,
			required("body", action.String, "The Markdown comment.")), w.comment),
		spec("item.assignMe", "Assign to me", "item assign", "Assigns the item to the developer.", w.assignMe),
		spec("item.assign", "Assign", "item assign", "Sets the assignees of an item. Give person ids or names from project.people, or `me`.", w.assign,
			required("people", action.Strings, "Person ids, names or `me`. An empty list removes all assignees.")),
		spec("item.start", "Start", "item start",
			"Sets the item to the first in-progress state and assigns it to the developer. It does not start an agent.", w.start),
		spec("item.reopen", "Reopen", "item reopen", "Moves a done item back to in progress.", w.reopen),
		closeSub,
		spec("item.relate", "Relate items", "item relate",
			"Adds or removes a relation: blockedBy, blocks, relatesTo or duplicate. Both items must be in one tracker workspace.", w.relate,
			required("kind", action.String, "blockedBy, blocks, relatesTo or duplicate."),
			required("other", action.String, "The key of the other item. It can be in a project that OverSire does not watch, in the same tracker workspace."),
			arg("remove", action.Bool, "True removes the relation.")),
		spec("item.link", "Add link", "item link", "Adds a web link to an item.", w.link,
			required("url", action.String, "An http or https URL."), arg("title", action.String, "The link title. Default: the URL.")),
		once(spec("item.attach", "Attach file", "item attach", fmt.Sprintf("Uploads files to an item. Give `name` and `data` for one file of "+
			"at most %d MB, or `files` for bytes that the home has. For an item that is not loaded yet, give `project`, `id` and `url` too.",
			maxAttach>>20), nil,
			arg("name", action.String, "The file name."), arg("data", action.String, "The file bytes as base64."),
			arg("mimeType", action.String, "The media type. Default application/octet-stream."),
			action.Arg{Name: "files", Type: action.Objects, Help: "Files in place of name and data. Upload each with PUT /v1/item-files/{sha256} first.",
				Fields: []action.Arg{required("name", action.String, "The file name."),
					required("sha256", action.String, "The SHA-256 hash of the bytes, in lower case hex."),
					arg("mimeType", action.String, "The media type. Default application/octet-stream.")}},
			arg("project", action.String, "The project identifier, for example OVERSIRE."),
			arg("id", action.String, "The work item id. For an item that is not loaded."),
			arg("url", action.String, "The item URL. For an item that is not loaded.")), w.attach),
		spec("item.setAreas", "Set code areas", "item areas",
			"Sets the code areas of an item. The queue does not start two items with the same area at a time.", w.setAreas,
			required("areas", action.Strings, "Area names: lower-case letters, digits and hyphens.")),
		spec("item.favorite", "Favorite", "item favorite",
			"Adds the item to Favorites, or removes it. Favorites show first in each list.", w.favorite,
			arg("on", action.Bool, "False removes the item from Favorites. Default true.")),
		markRead,
	}
}

// whole runs a write to its end, also when the caller leaves. An id makes a repeat of the call wait for the first one.
func (b *Board) whole(id string, run itemRun) itemRun {
	return func(ctx context.Context, c action.Call) (action.Answer, error) {
		once := ""
		if id != "" {
			raw, _ := json.Marshal([]any{id, c.Who, string(c.Args)})
			sum := sha256.Sum256(raw)
			once = hex.EncodeToString(sum[:])
		}
		return b.Finish(ctx, once, func(ctx context.Context) (action.Answer, error) { return run(provider.WithUser(ctx), c) })
	}
}

// write is one call that changes an item at its tracker.
type write struct {
	b    *Board
	who  server.Who
	item Item
	s    Snap // as it was before the write
	t    provider.Tracker
}

func (b *Board) write(ctx context.Context, who server.Who, it Item) (*write, error) {
	t, err := b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	return &write{b: b, who: who, item: it, s: WithCategories(it.Project, b.o.Settings.Now()), t: t}, nil
}

// target decodes the args into in and gives the write of the item of the key.
func (w *ItemWrites) target(ctx context.Context, c action.Call, in any, key *string) (*write, error) {
	it, _, err := w.b.open(ctx, c, in, key)
	if err != nil {
		return nil, err
	}
	return w.b.write(ctx, c.Who, it)
}

func (w *write) key() string              { return w.item.Item.Key }
func (w *write) ref() wire.ItemRef        { return w.item.Ref() }
func (w *write) project() wire.ProjectRef { return w.item.Project.Summary.Ref }

func (w *write) needs(c provider.Capability, what string) error {
	if !provider.Has(w.t, c) {
		return action.NotAllowed("%s has no %s.", w.b.o.Vendors.Name(w.t.ID()), what)
	}
	return nil
}

// row is an event row of the item.
func (w *write) row(kind, summary string, payload map[string]any) *wire.EventDraft {
	d := &wire.EventDraft{Kind: kind, Item: w.key(), Project: strings.ToLower(w.s.Summary.Identifier), Summary: summary}
	if p, ok := w.s.item(w.item.Item.ParentID); ok {
		d.ParentItem = p.Key
	}
	if payload != nil {
		d.Payload, _ = json.Marshal(payload) // strings and numbers only
	}
	return d
}

func (w *write) stateRow(to provider.StatusOption, why provider.Cause) *wire.EventDraft {
	payload, from := map[string]any{"to": to.Name}, "None"
	if o, ok := w.s.Option(w.item.Item.StatusOptionID); ok {
		from, payload["from"] = o.Name, o.Name
	}
	if to.Group != "" {
		payload["group"] = to.Group
	}
	summary := from + " → " + to.Name
	if why.Reason != "" {
		payload["reason"], summary = why.Reason, summary+": "+why.Text
	}
	return w.row("item.state_changed", summary, payload)
}

// kept follows a write to the item: it shows the change, writes the row, and reads the project again with the actor of
// the change.
func (w *write) kept(ctx context.Context, verb string, row *wire.EventDraft, change func(*provider.Item)) {
	if change != nil {
		w.b.Show(w.project(), w.item.Item.ID, change)
	}
	w.b.Wrote(ctx, w.who, verb, row, wire.VendorRefresh{Projects: []wire.ProjectRef{w.project()},
		Marks: []wire.VendorMark{mark(w.who, w.item.Item.ID, "")}})
}

// mark names the actor of a change for the read that sees it. With a status, the read writes no state row.
func mark(who server.Who, id, status string) wire.VendorMark {
	return wire.VendorMark{Kind: "item", ID: id, Status: status, ActorType: who.Type, Actor: who.Name, Via: who.Via}
}

// setState writes the status of one item with t, then shows it and keeps its mark. follow is that of Atomic. The
// caller reads the project at the end.
func (w *write) setState(ctx context.Context, t provider.Tracker, follow func(func()), ref wire.ItemRef, statusID, marked string) error {
	if err := t.Update(ctx, ref, wire.ItemPatch{Status: &statusID}); err != nil {
		return err
	}
	follow(func() {
		w.b.marked(ctx, w.project(), ref.Key, mark(w.who, ref.ID, marked), func(i *provider.Item) { i.StatusOptionID = statusID })
	})
	return nil
}

// marked shows a written change of one item and keeps its mark. The caller reads the project at the end.
func (b *Board) marked(ctx context.Context, p wire.ProjectRef, key string, m wire.VendorMark, change func(*provider.Item)) {
	b.Show(p, m.ID, change)
	r := wire.VendorRefresh{Projects: []wire.ProjectRef{p}, Marks: []wire.VendorMark{m}, Hint: true}
	if _, err := b.o.Refresh(ctx, r); err != nil {
		b.o.Log.Warn("work: no mark of a write", "item", key, "err", err)
	}
}

func (w *write) read(ctx context.Context) {
	w.b.Wrote(ctx, w.who, "", nil, wire.VendorRefresh{Projects: []wire.ProjectRef{w.project()}})
}

// SetStatus sets the status of a loaded item, and with subItems of each open sub-item at all levels, parents first. A
// built-in project changes all of them or none. At a linked tracker a failure stops no other write. It does not refuse a
// parent with open sub-items: see Snap.CloseRefusal.
func (b *Board) SetStatus(ctx context.Context, who server.Who, i Item, to provider.StatusOption, subItems bool) error {
	return b.SetStatusFor(ctx, who, i, to, subItems, provider.Cause{})
}

// SetStatusFor is SetStatus with a cause.
func (b *Board) SetStatusFor(ctx context.Context, who server.Who, i Item, to provider.StatusOption, subItems bool, why provider.Cause) error {
	ctx = b.caller(ctx, who)
	w, err := b.write(ctx, who, i)
	if err != nil {
		return err
	}
	ids := []string{i.Item.ID}
	if subItems {
		ids = append(ids, w.s.OpenDescendants(i.Item.ID)...)
	}
	failed := 0
	var last error
	err = Atomic(ctx, w.t, func(t provider.Tracker, follow func(func())) error {
		for n, id := range ids {
			// The daemon writes the row of the item. The read writes the row of each sub-item.
			marked, call := "", ctx
			if n == 0 {
				marked, call = to.ID, provider.WithCause(ctx, why)
			}
			if err := w.setState(call, t, follow, w.s.ref(id, i.Item.URL), to.ID, marked); err != nil {
				failed, last = failed+1, err
				continue
			}
			if n == 0 {
				follow(func() { b.Wrote(ctx, who, cmp.Or(why.Reason, "state"), w.stateRow(to, why), wire.VendorRefresh{}) })
			}
		}
		return nil
	})
	w.read(ctx)
	if err != nil {
		return err
	}
	if failed > 0 && subItems {
		return fmt.Errorf("Could not set %d of %d items to %s", failed, len(ids), to.Name)
	}
	return last
}

func findOption(list []provider.StatusOption, word string) (provider.StatusOption, bool) {
	n := slices.IndexFunc(list, func(o provider.StatusOption) bool { return o.ID == word })
	if n < 0 {
		n = slices.IndexFunc(list, func(o provider.StatusOption) bool { return strings.EqualFold(o.Name, word) })
	}
	if n < 0 {
		return provider.StatusOption{}, false
	}
	return list[n], true
}

func optionNames(list []provider.StatusOption) string {
	names := make([]string, len(list))
	for n, o := range list {
		names[n] = o.Name
	}
	return strings.Join(names, ", ")
}

func (w *ItemWrites) setStatus(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key      string `json:"key"`
		Status   string `json:"status"`
		Force    bool   `json:"force"`
		SubItems bool   `json:"subItems"`
	}
	it, s, err := w.b.open(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	to, ok := s.named(in.Status)
	if !ok {
		return action.Answer{}, action.NotAllowed("%s has no status %s. It has: %s.", s.Summary.Identifier, in.Status, optionNames(s.StatusOptions))
	}
	if why := s.CloseRefusal(it.Item.ID, to.ID); why != "" && !in.Force && !in.SubItems {
		return action.Answer{}, action.NotAllowed("%s Set subItems to true (CLI: --sub-items), or set force to true.", why)
	}
	if err := w.b.SetStatus(ctx, c.Who, it, to, in.SubItems); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: it.Item.Key + " is " + to.Name + "."}, nil
}

func (w *ItemWrites) setPriority(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key      string `json:"key"`
		Priority string `json:"priority"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	if err := wr.needs(provider.CapPriority, "priority"); err != nil {
		return action.Answer{}, err
	}
	o, ok := findOption(provider.Priorities, in.Priority)
	if !ok {
		return action.Answer{}, action.NotAllowed("%s has no priority %s. It has: %s.", wr.s.Summary.Identifier, in.Priority, optionNames(provider.Priorities))
	}
	patch := wire.ItemPatch{Priority: &o.ID}
	if err := wr.t.Update(ctx, wr.ref(), patch); err != nil {
		return action.Answer{}, err
	}
	wr.kept(ctx, "", nil, patched(patch))
	return action.Answer{Summary: wr.key() + " has priority " + o.Name + "."}, nil
}

// patched applies a written patch to a loaded item. The assignees and the labels come apart.
func patched(p wire.ItemPatch) func(*provider.Item) {
	return func(i *provider.Item) {
		set := func(to, from *string) {
			if from != nil {
				*to = *from
			}
		}
		set(&i.Title, p.Title)
		set(&i.Body, p.BodyMarkdown)
		set(&i.StatusOptionID, p.Status)
		set(&i.ParentID, p.Parent)
		field := func(name string, v *string) {
			switch {
			case v == nil:
			case *v == "":
				delete(i.Fields, name)
			default:
				i.Fields[name] = *v
			}
		}
		if p.Priority != nil {
			if o, ok := findOption(provider.Priorities, *p.Priority); ok {
				name := o.Name
				if o.ID == "none" {
					name = ""
				}
				field(provider.FieldPriority, &name)
			}
		}
		field(provider.FieldStart, p.StartDate)
		field(provider.FieldDue, p.DueDate)
		field(provider.FieldEstimate, p.Estimate)
	}
}

func (w *ItemWrites) setLabels(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key    string    `json:"key"`
		Labels *[]string `json:"labels"`
		Add    []string  `json:"add"`
		Remove []string  `json:"remove"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	lm, err := Need[provider.LabelManager](w.b, wr.t, "labels")
	if err != nil {
		return action.Answer{}, err
	}
	switch some := len(in.Add)+len(in.Remove) > 0; {
	case in.Labels == nil && !some:
		return action.Answer{}, action.NotAllowed("Give labels, or add and remove.")
	case in.Labels != nil && some:
		return action.Answer{}, action.NotAllowed("Give labels, or add and remove, not both.")
	}
	all, err := lm.Labels(ctx, wr.project())
	if err != nil {
		return action.Answer{}, err
	}
	ids := func(words []string) ([]string, error) {
		out := []string{}
		for _, word := range words {
			l, ok := findOption(all, word)
			if !ok {
				return nil, action.NotAllowed("No label %s. Use: %s.", word, optionNames(all))
			}
			if !slices.Contains(out, l.ID) {
				out = append(out, l.ID)
			}
		}
		return out, nil
	}
	var target []string
	if in.Labels != nil {
		if target, err = ids(*in.Labels); err != nil {
			return action.Answer{}, err
		}
	} else {
		add, err := ids(in.Add)
		if err != nil {
			return action.Answer{}, err
		}
		remove, err := ids(in.Remove)
		if err != nil {
			return action.Answer{}, err
		}
		current, err := lm.ItemLabelIDs(ctx, wr.ref())
		if err != nil {
			return action.Answer{}, err
		}
		for _, id := range current {
			if !slices.ContainsFunc(all, func(o provider.StatusOption) bool { return o.ID == id }) {
				return action.Answer{}, action.NotAllowed("%s has the label %s, which %s does not list. Give labels to set all.",
					wr.key(), id, wr.s.Summary.Identifier)
			}
		}
		target = append([]string{}, current...)
		for _, id := range add {
			if !slices.Contains(target, id) {
				target = append(target, id)
			}
		}
		target = slices.DeleteFunc(target, func(id string) bool { return slices.Contains(remove, id) })
	}
	if err := wr.t.Update(ctx, wr.ref(), wire.ItemPatch{Labels: target}); err != nil {
		return action.Answer{}, err
	}
	names := []string{}
	for _, id := range target {
		if l, ok := findOption(all, id); ok {
			names = append(names, l.Name)
		}
	}
	wr.kept(ctx, "", nil, func(i *provider.Item) { i.Labels = names })
	summary := wr.key() + " has no labels."
	if len(names) > 0 {
		summary = wr.key() + " labels: " + strings.Join(names, ", ") + "."
	}
	return action.Answer{Summary: summary, Data: map[string]any{"labels": names}}, nil
}

// schedule is the date and estimate args of a call. `none` and an empty text remove a value.
type schedule struct {
	StartDate *string `json:"startDate"`
	DueDate   *string `json:"dueDate"`
	Estimate  *string `json:"estimate"`
}

// apply checks the args and puts them on the patch.
func (in schedule) apply(w *write, p *wire.ItemPatch) error {
	word := func(text string) string {
		if t := strings.TrimSpace(text); !strings.EqualFold(t, "none") {
			return t
		}
		return ""
	}
	day := func(name string, given *string, to **string) error {
		if given == nil {
			return nil
		}
		d := word(*given)
		if _, err := time.Parse(time.DateOnly, d); d != "" && err != nil {
			return action.NotAllowed("%s must be a date as YYYY-MM-DD.", name)
		}
		*to = &d
		return w.needs(provider.CapDates, "dates")
	}
	if err := day("startDate", in.StartDate, &p.StartDate); err != nil {
		return err
	}
	if err := day("dueDate", in.DueDate, &p.DueDate); err != nil {
		return err
	}
	if in.Estimate == nil {
		return nil
	}
	e := word(*in.Estimate)
	p.Estimate = &e
	return w.needs(provider.CapEstimate, "estimates")
}

func emptyPatch(p wire.ItemPatch) bool {
	p.Revision = nil // a guard, not a change
	raw, _ := json.Marshal(p)
	return string(raw) == "{}"
}

// builtin tells that the account is the ticket store of the daemon.
func builtin(a wire.AccountID) bool { return a.Provider == provider.BuiltinID }

// relationRefusal tells why the items cannot relate: they are in two accounts of linked trackers.
func relationRefusal(item wire.ItemRef, add []wire.ItemRelation) error {
	a := item.Project.Account
	for _, r := range add {
		if b := r.Item.Project.Account; b != a && !builtin(a) && !builtin(b) {
			return action.NotAllowed("Relations work only inside one tracker workspace. %s is in %s:%s, %s is in %s:%s.",
				item.Key, a.Provider, a.ID, r.Item.Key, b.Provider, b.ID)
		}
	}
	return nil
}

// relationCall is the write to the relations of one item at its tracker.
type relationCall struct {
	rm    provider.RelationManager
	at    wire.ItemRef
	patch wire.RelationPatch
}

// relationCalls gives the writes of p, or why they cannot run. A relation of a linked item with a built-in item goes
// to the built-in item as the inverse kind: the linked tracker gets no write.
func (w *ItemWrites) relationCalls(ctx context.Context, wr *write, p wire.RelationPatch) ([]relationCall, error) {
	if err := relationRefusal(wr.ref(), p.Add); err != nil {
		return nil, err
	}
	var out []relationCall
	add := func(r wire.ItemRelation, remove bool) error {
		at, t := wr.ref(), wr.t
		if !builtin(at.Project.Account) && builtin(r.Item.Project.Account) {
			at, r = r.Item, wire.ItemRelation{Kind: r.Kind.Inverse(), Item: at}
		}
		n := slices.IndexFunc(out, func(c relationCall) bool { return c.at.ID == at.ID })
		if n < 0 {
			var err error
			if at.Project.Account != wr.ref().Project.Account {
				if t, err = w.b.Tracker(ctx, at.Project.Account); err != nil {
					return err
				}
			}
			rm, err := Need[provider.RelationManager](w.b, t, "relations")
			if err != nil {
				return err
			}
			n, out = len(out), append(out, relationCall{rm: rm, at: at})
		}
		if remove {
			out[n].patch.Remove = append(out[n].patch.Remove, r)
		} else {
			out[n].patch.Add = append(out[n].patch.Add, r)
		}
		return nil
	}
	for _, r := range p.Add {
		if err := add(r, false); err != nil {
			return nil, err
		}
	}
	for _, r := range p.Remove {
		if err := add(r, true); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// apply writes relations and drops the kept relations of each item of them.
func (w *ItemWrites) apply(ctx context.Context, wr *write, p wire.RelationPatch, calls []relationCall) error {
	keys := []string{wr.key()}
	var others []wire.ProjectRef // the other built-in projects show the change too
	for _, r := range append(slices.Clone(p.Add), p.Remove...) {
		keys = append(keys, r.Item.Key)
		if builtin(r.Item.Project.Account) && r.Item.Project.ID != wr.project().ID {
			others = append(others, r.Item.Project)
		}
	}
	var err error
	for _, c := range calls {
		if err = c.rm.Relate(ctx, c.at, c.patch); err != nil {
			break
		}
	}
	w.rel.Forget(keys...) // a failed call can leave a part of the change in the tracker
	w.b.Wrote(ctx, wr.who, "", nil, wire.VendorRefresh{Projects: others})
	return err
}

func (w *ItemWrites) update(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key    string  `json:"key"`
		Title  *string `json:"title"`
		Parent *string `json:"parent"`
		schedule
		Revision  *int64              `json:"revision"`
		Patch     wire.ItemPatch      `json:"patch"`
		Relations []wire.ItemRelation `json:"relations"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	patch := in.Patch
	if in.Title != nil {
		patch.Title = in.Title
	}
	patch.Revision = cmp.Or(in.Revision, patch.Revision)
	if err := in.schedule.apply(wr, &patch); err != nil {
		return action.Answer{}, err
	}
	if p := in.Parent; p != nil {
		if err := wr.needs(provider.CapSubItems, "sub-items"); err != nil {
			return action.Answer{}, err
		}
		id := ""
		if *p != "" && !strings.EqualFold(*p, "none") {
			parent, err := w.b.Item(*p)
			if err != nil {
				return action.Answer{}, err
			}
			id = parent.Item.ID
		}
		patch.Parent = &id
	}
	if emptyPatch(patch) && len(in.Relations) == 0 {
		return action.Answer{}, action.NotAllowed("Give a title, a parent, a start, a due day, an estimate, a patch or relations.")
	}
	if patch.Status != nil {
		if why := wr.s.CloseRefusal(wr.item.Item.ID, *patch.Status); why != "" {
			return action.Answer{}, action.NotAllowed("%s", why)
		}
	}
	relations := wire.RelationPatch{Add: in.Relations}
	calls, err := w.relationCalls(ctx, wr, relations)
	if err != nil {
		return action.Answer{}, err
	}
	if !emptyPatch(patch) {
		if err := wr.t.Update(ctx, wr.ref(), patch); err != nil {
			return action.Answer{}, err
		}
	}
	if calls != nil {
		err = w.apply(ctx, wr, relations, calls)
	}
	wr.kept(ctx, "", nil, patched(patch))
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: wr.key() + " is updated."}, nil
}

func (w *ItemWrites) edit(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key   string  `json:"key"`
		Title string  `json:"title"`
		Body  *string `json:"body"`
		schedule
		Revision *int64 `json:"revision"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	patch := wire.ItemPatch{BodyMarkdown: in.Body, Revision: in.Revision}
	if in.Title != "" {
		patch.Title = &in.Title
	}
	if err := in.schedule.apply(wr, &patch); err != nil {
		return action.Answer{}, err
	}
	if emptyPatch(patch) {
		return action.Answer{}, action.NotAllowed("Give a title, a body, a start, a due day or an estimate.")
	}
	if err := wr.t.Update(ctx, wr.ref(), patch); err != nil {
		return action.Answer{}, err
	}
	wr.kept(ctx, "edit", wr.editRow(patch), patched(patch))
	return action.Answer{Summary: wr.key() + " is edited."}, nil
}

// editRow names the title and the description when the patch changes them. It holds no body text. Nil: no change.
func (w *write) editRow(p wire.ItemPatch) *wire.EventDraft {
	var fields, parts []string
	if t := p.Title; t != nil && *t != w.item.Item.Title {
		fields, parts = append(fields, "title"), append(parts, "Title")
	}
	if b := p.BodyMarkdown; b != nil && *b != w.item.Item.Body {
		text := "Description (changed)"
		switch d := utf8.RuneCountInString(*b) - utf8.RuneCountInString(w.item.Item.Body); {
		case d > 0:
			text = fmt.Sprintf("Description (+%d characters)", d)
		case d < 0:
			text = fmt.Sprintf("Description (−%d characters)", -d)
		}
		fields, parts = append(fields, "body"), append(parts, text)
	}
	if fields == nil {
		return nil
	}
	return w.row("item.updated", strings.Join(parts, ", "), map[string]any{"fields": fields})
}

func (w *ItemWrites) comment(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key  string `json:"key"`
		Body string `json:"body"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	if in.Body == "" {
		return action.Answer{}, action.NotAllowed("The comment is empty.")
	}
	if err := wr.t.Comment(ctx, wr.ref(), in.Body); err != nil {
		return action.Answer{}, err
	}
	wr.kept(ctx, "", nil, nil) // the read writes the row
	return action.Answer{Summary: "Comment added to " + wr.key() + "."}, nil
}

// assignMeTo adds the developer to the assignees.
func (w *write) assignMeTo(ctx context.Context) error {
	sa, err := Need[provider.SelfAssigner](w.b, w.t, "assign to me")
	if err != nil {
		return err
	}
	return sa.AssignMe(ctx, w.ref())
}

func (w *ItemWrites) assignMe(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	if err := wr.assignMeTo(ctx); err != nil {
		return action.Answer{}, err
	}
	wr.kept(ctx, "", nil, nil)
	return action.Answer{Summary: wr.key() + " is assigned to you."}, nil
}

func (w *ItemWrites) assign(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key    string    `json:"key"`
		People *[]string `json:"people"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	if in.People == nil {
		return action.Answer{}, action.NotAllowed("Give people. An empty list removes all assignees.")
	}
	var members []wire.PersonDetail
	if ml, ok := wr.t.(provider.MemberLister); ok {
		if members, err = ml.Members(ctx); err != nil {
			return action.Answer{}, err
		}
	}
	ids := []string{}
	for _, word := range *in.People {
		id := word // a tracker with no member list takes the id as given
		n := slices.IndexFunc(members, func(m wire.PersonDetail) bool { return m.ID == word || strings.EqualFold(m.Name, word) })
		switch {
		case strings.EqualFold(word, "me") && wr.s.MeID != "":
			id = wr.s.MeID
		case n >= 0:
			id = members[n].ID
		case len(members) > 0:
			names := make([]string, len(members))
			for i, m := range members {
				names[i] = m.Name
			}
			return action.Answer{}, action.NotAllowed("No person %s in %s. Use: %s.", word, wr.s.Summary.Identifier, strings.Join(names, ", "))
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if err := wr.t.Update(ctx, wr.ref(), wire.ItemPatch{Assignees: ids}); err != nil {
		return action.Answer{}, err
	}
	wr.kept(ctx, "", nil, nil)
	if len(ids) == 0 {
		return action.Answer{Summary: wr.key() + " has no assignee."}, nil
	}
	return action.Answer{Summary: wr.key() + " is assigned."}, nil
}

func (w *ItemWrites) start(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	// A project with no progress status only assigns.
	if to, ok := wr.s.first("", provider.StatusProgress); ok && to.ID != wr.item.Item.StatusOptionID {
		if err := wr.setState(ctx, wr.t, atOnce, wr.ref(), to.ID, to.ID); err != nil {
			return action.Answer{}, err
		}
		w.b.Wrote(ctx, c.Who, "state", wr.stateRow(to, provider.Cause{}), wire.VendorRefresh{})
	}
	if err := wr.assignMeTo(ctx); err != nil {
		wr.read(ctx)
		return action.Answer{}, err
	}
	wr.kept(ctx, "", nil, nil)
	return action.Answer{Summary: wr.key() + " is in progress."}, nil
}

func (w *ItemWrites) reopen(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
	}
	it, s, err := w.b.open(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	to, ok := s.first("started", provider.StatusProgress)
	if !ok {
		return action.Answer{}, action.NotAllowed("%s has no status in progress.", s.Summary.Identifier)
	}
	if err := w.b.SetStatus(ctx, c.Who, it, to, false); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: it.Item.Key + " is open again."}, nil
}

func (w *ItemWrites) closeSubItems(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key  string   `json:"key"`
		Keys []string `json:"keys"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	var refs []wire.ItemRef
	for _, id := range wr.s.OpenDescendants(wr.item.Item.ID) {
		ref := wr.s.ref(id, wr.item.Item.URL)
		named := func(k string) bool { return strings.EqualFold(k, id) || strings.EqualFold(k, ref.Key) }
		if len(in.Keys) == 0 || slices.ContainsFunc(in.Keys, named) {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return action.Answer{}, action.NotAllowed("%s has no open sub-items to close.", wr.key())
	}
	to, ok := wr.s.first("completed", provider.StatusDone)
	if !ok {
		return action.Answer{}, action.NotAllowed("%s has no status done.", wr.s.Summary.Identifier)
	}
	failed := 0
	err = Atomic(ctx, wr.t, func(t provider.Tracker, follow func(func())) error {
		for _, ref := range refs {
			if err := wr.setState(ctx, t, follow, ref, to.ID, ""); err != nil {
				failed++
				continue
			}
			if err := t.Comment(ctx, ref, "OverSire closed this sub-item with its parent "+wr.key()+"."); err != nil {
				w.b.o.Log.Warn("work: no comment on a closed sub-item", "item", ref.Key, "err", err)
			}
		}
		return nil
	})
	wr.read(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	if failed > 0 {
		return action.Answer{}, fmt.Errorf("Could not close %d of %d sub-items", failed, len(refs))
	}
	noun := "sub-items"
	if len(refs) == 1 {
		noun = "sub-item"
	}
	return action.Answer{Summary: fmt.Sprintf("%d %s of %s closed.", len(refs), noun, wr.key())}, nil
}

func (w *ItemWrites) relate(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key    string `json:"key"`
		Kind   string `json:"kind"`
		Other  string `json:"other"`
		Remove bool   `json:"remove"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	n := slices.IndexFunc(relationKinds, func(k wire.RelationKind) bool { return strings.EqualFold(string(k), in.Kind) })
	if n < 0 {
		return action.Answer{}, action.NotAllowed("No relation kind %s. Use: blockedBy, blocks, relatesTo, duplicate.", in.Kind)
	}
	other, err := w.other(ctx, wr, in.Other)
	if err != nil {
		return action.Answer{}, err
	}
	rel := []wire.ItemRelation{{Kind: relationKinds[n], Item: other}}
	patch := wire.RelationPatch{Add: rel}
	if in.Remove {
		patch = wire.RelationPatch{Remove: rel}
	}
	calls, err := w.relationCalls(ctx, wr, patch)
	if err != nil {
		return action.Answer{}, err
	}
	err = w.apply(ctx, wr, patch, calls)
	wr.kept(ctx, "", nil, nil)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("%s %s %s.", wr.key(), relationKinds[n], other.Key)}, nil
}

// other finds the other item of a relation: a loaded one, or one that the tracker finds by its key.
func (w *ItemWrites) other(ctx context.Context, wr *write, key string) (wire.ItemRef, error) {
	it, err := w.b.Item(key)
	if err == nil {
		return it.Ref(), nil
	}
	resolver, ok := wr.t.(provider.ItemKeyResolver)
	if !ok || strings.TrimSpace(key) == "" {
		return wire.ItemRef{}, err
	}
	ref, err := resolver.ItemByKey(ctx, strings.ToUpper(strings.TrimSpace(key)))
	if errors.Is(err, provider.ErrNotFound) {
		return wire.ItemRef{}, action.NotAllowed("%s has no item %s.", w.b.o.Vendors.Name(wr.t.ID()), key)
	}
	return ref, err
}

func (w *ItemWrites) link(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key   string `json:"key"`
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	wr, err := w.target(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	if u, err := url.Parse(in.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return action.Answer{}, action.NotAllowed("Give an http or https URL.")
	}
	lm, err := Need[provider.LinkManager](w.b, wr.t, "links")
	if err != nil {
		return action.Answer{}, err
	}
	title := in.Title
	if title == "" {
		title = in.URL
	}
	if err := lm.AddLink(ctx, wr.ref(), in.URL, title); err != nil {
		return action.Answer{}, err
	}
	wr.kept(ctx, "link", wr.row("item.link_added", title, map[string]any{"url": in.URL, "title": title}), nil)
	return action.Answer{Summary: "Link added to " + wr.key() + "."}, nil
}

// loose finds the item of item.attach: a loaded one, or one that a new intake call just made.
func (w *ItemWrites) loose(key, project, id, link string) (Item, error) {
	it, err := w.b.Item(key)
	if err == nil || project == "" || id == "" {
		return it, err
	}
	s, err := w.b.Project(project)
	if err != nil {
		return Item{}, err
	}
	if link == "" {
		link = s.Summary.URL
	}
	return Item{Project: s.ProjectSnapshot, Item: provider.Item{ID: id, Key: strings.ToUpper(strings.TrimSpace(key)), URL: link}}, nil
}

func (w *ItemWrites) attach(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key      string       `json:"key"`
		Name     string       `json:"name"`
		Data     string       `json:"data"`
		MimeType string       `json:"mimeType"`
		Files    []storedFile `json:"files"`
		Project  string       `json:"project"`
		ID       string       `json:"id"`
		URL      string       `json:"url"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	it, err := w.loose(in.Key, in.Project, in.ID, in.URL)
	if err != nil {
		return action.Answer{}, err
	}
	wr, err := w.b.write(ctx, c.Who, it)
	if err != nil {
		return action.Answer{}, err
	}
	au, err := Need[provider.AttachmentUploader](w.b, wr.t, "attachments")
	if err != nil {
		return action.Answer{}, err
	}
	if len(in.Files) > 0 {
		if in.Name != "" || in.Data != "" {
			return action.Answer{}, action.NotAllowed("Give name and data, or files, not both.")
		}
		return w.attachStored(ctx, wr, au, in.Files)
	}
	if in.Name == "" {
		return action.Answer{}, action.NotAllowed("Give the file name.")
	}
	data, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil {
		return action.Answer{}, action.NotAllowed("The data is not base64.")
	}
	if len(data) > maxAttach {
		return action.Answer{}, action.NotAllowed("The file has %d MB. The limit is %d MB.", (len(data)+1<<20-1)>>20, maxAttach>>20)
	}
	mime := cmp.Or(in.MimeType, "application/octet-stream")
	id, err := au.Attach(ctx, wr.ref(), provider.Upload{Name: in.Name, MimeType: mime, Data: data})
	if err != nil {
		return action.Answer{}, err
	}
	wr.attached(ctx, id, in.Name, mime, len(data))
	return action.Answer{Summary: in.Name + " is attached to " + wr.key() + ".", Data: map[string]any{"id": id}}, nil
}

func tooLarge(name string, size int) error {
	return action.NotAllowed("%s has %d MB. The limit is %d MB.", name, (size+1<<20-1)>>20, maxAttach>>20)
}

// attached writes the row of one new file.
func (w *write) attached(ctx context.Context, id, name, mime string, size int) {
	row := w.row("item.attachment_added", name, map[string]any{"attachment": id, "name": name, "size": size, "mimeType": mime})
	row.ID = "app:" + w.b.o.Machine() + ":" + w.key() + ":attach:" + id // two files can come in the same millisecond
	w.b.Wrote(ctx, w.who, "attach", row, wire.VendorRefresh{})
}

// attachStored attaches files whose bytes the store of the home has: all in one step at a BatchWriter, else one upload
// for each.
func (w *ItemWrites) attachStored(ctx context.Context, wr *write, au provider.AttachmentUploader, files []storedFile) (action.Answer, error) {
	keeper, err := w.b.Keeper(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	for n, f := range files {
		if f.Name == "" || !FileHash.MatchString(f.SHA256) {
			return action.Answer{}, action.NotAllowed("Give the name and the sha256 of each file.")
		}
		has, err := keeper.HasBytes(ctx, f.SHA256)
		if err != nil {
			return action.Answer{}, err
		}
		if !has {
			return action.Answer{}, action.NotAllowed("OverSire does not have the bytes of %s. Upload them first.", f.Name)
		}
		files[n].MimeType = cmp.Or(f.MimeType, "application/octet-stream")
	}
	ids := []string{}
	if bw, ok := wr.t.(provider.BatchWriter); ok {
		ops := make([]provider.Op, len(files))
		for n, f := range files {
			ops[n] = provider.Op{Item: wr.ref(),
				File: &provider.FileDraft{Upload: provider.Upload{Name: f.Name, MimeType: f.MimeType}, SHA256: f.SHA256}}
		}
		results, _, err := bw.Apply(ctx, provider.Batch{Ops: ops})
		if err != nil {
			return action.Answer{}, err
		}
		for _, r := range results {
			ids = append(ids, r.Ref.ID)
		}
	} else {
		uploads := make([]provider.Upload, len(files))
		for n, f := range files { // all reads come first, so a large file stops the call with no upload
			data, err := readBytes(ctx, keeper, f.SHA256)
			if err != nil {
				return action.Answer{}, err
			}
			if len(data) > maxAttach {
				return action.Answer{}, tooLarge(f.Name, len(data))
			}
			uploads[n] = provider.Upload{Name: f.Name, MimeType: f.MimeType, Data: data}
		}
		for n, u := range uploads {
			id, err := au.Attach(ctx, wr.ref(), u)
			if err != nil {
				return action.Answer{}, fmt.Errorf("%s did not attach, and %d files before it did: %w", u.Name, n, err)
			}
			wr.attached(ctx, id, u.Name, u.MimeType, len(u.Data))
			ids = append(ids, id)
		}
	}
	summary := files[0].Name + " is attached to " + wr.key() + "."
	if len(files) > 1 {
		summary = fmt.Sprintf("%d files are attached to %s.", len(files), wr.key())
	}
	return action.Answer{Summary: summary, Data: map[string]any{"ids": ids}}, nil
}

// readBytes gives at most one byte more than maxAttach of the stored bytes.
func readBytes(ctx context.Context, keeper provider.BytesKeeper, sha string) ([]byte, error) {
	r, err := keeper.OpenBytes(ctx, sha)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, maxAttach+1))
}

// CleanAreas keeps the tags that are areas: at most 6, lower case, no repeats. The rules are those of ItemAreas.clean
// in the app.
func CleanAreas(tags []string) []string {
	out := []string{}
	for _, t := range tags {
		tag := strings.ReplaceAll(strings.TrimSpace(strings.ToLower(t)), " ", "-")
		if len(out) < 6 && areaTag.MatchString(tag) && !slices.Contains(out, tag) {
			out = append(out, tag)
		}
	}
	return out
}

// now is the time of a store record. The app reads no fraction of a second.
func (b *Board) now() time.Time { return b.o.Now().UTC().Truncate(time.Second) }

func (w *ItemWrites) setAreas(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key   string   `json:"key"`
		Areas []string `json:"areas"`
	}
	it, s, err := w.b.open(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	type record struct {
		ID        string       `json:"id"`
		Item      wire.ItemRef `json:"item"`
		Areas     []string     `json:"areas"`
		Source    string       `json:"source"`
		UpdatedAt time.Time    `json:"updatedAt"`
	}
	ref, areas := it.Ref(), CleanAreas(in.Areas)
	// No tags keeps a record: the user chose none.
	records := fleet.NewCollection[record](w.b.o.Store, "item-areas", w.b.o.Machine)
	if err := records.Put(ref.ItemAreasID(), record{ref.ItemAreasID(), ref, areas, "user", w.b.now()}); err != nil {
		return action.Answer{}, err
	}
	text, summary := "No areas", it.Item.Key+" has no areas."
	if len(areas) > 0 {
		text = strings.Join(areas, ", ")
		summary = it.Item.Key + " areas: " + text + "."
	}
	wr := &write{item: it, s: s}
	w.b.Wrote(ctx, c.Who, "areas", wr.row("item.areas_set", text, map[string]any{"areas": areas}), wire.VendorRefresh{})
	return action.Answer{Summary: summary, Data: areas}, nil
}

func (w *ItemWrites) favorite(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
		On  *bool  `json:"on"`
	}
	it, s, err := w.b.open(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	pins := w.b.pins()
	id := pinID(it.Item.Key)
	_, had, err := pins.Get(id)
	if err != nil && !had {
		return action.Answer{}, err
	}
	on := in.On == nil || *in.On
	if on != had {
		kind, text := "item.favorited", "Added to Favorites"
		if on {
			err = pins.Put(id, pin{id, wire.ItemSubject(it.Ref()), w.b.now()})
		} else {
			kind, text, err = "item.unfavorited", "Removed from Favorites", pins.Delete(id)
		}
		if err != nil {
			return action.Answer{}, err
		}
		// Only a person has favorites: the row names the user, also when an agent did it.
		user := server.Who{Type: wire.ActorHuman, Via: c.Who.Via, Machine: c.Who.Machine}
		wr := &write{item: it, s: s}
		w.b.Wrote(ctx, user, "favorite", wr.row(kind, text, nil), wire.VendorRefresh{})
	}
	if on {
		return action.Answer{Summary: it.Item.Key + " is in Favorites."}, nil
	}
	return action.Answer{Summary: it.Item.Key + " is not in Favorites."}, nil
}

func (w *ItemWrites) markRead(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
	}
	it, _, err := w.b.open(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	marks := fleet.NewCollection[wire.ReadMark](w.b.o.Store, wire.CollectionReadMarks, w.b.o.Machine)
	id := strings.ToUpper(it.Item.Key)
	m, _, err := marks.Get(id)
	if err != nil {
		return action.Answer{}, err
	}
	if m.ReadAt == nil {
		now := w.b.now()
		m.ID, m.ReadAt = id, &now
		if err := marks.Put(id, m); err != nil {
			return action.Answer{}, err
		}
	}
	return action.Answer{Summary: it.Item.Key + " is read."}, nil
}
