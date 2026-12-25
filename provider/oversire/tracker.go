// Package oversire is the adapter of the built-in tracker. It converts the types of the ticket store and maps its
// errors. The rules are in the store.
package oversire

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	id = provider.BuiltinID
	// The signals of the live feed come from the process, so a silent feed is not a fault.
	silence = 24 * time.Hour
)

var assetRE = regexp.MustCompile(`!\[[^\]]*\]\(([0-9a-fA-F]{8}-[0-9a-fA-F-]{27})\)`)

// Descriptor tells what the built-in tracker is. web gives the base address of the browser UI.
func Descriptor(s *tracker.Store, web func() string) provider.Descriptor {
	return provider.Descriptor{
		ID: id, Layer: provider.LayerTracker, Name: "OverSire",
		Auth: []string{provider.AuthBuiltin}, Emits: tracker.Kinds(),
		Make: func(a provider.Account, _ provider.Env) (provider.Provider, error) {
			return &adapter{s: s, web: web, account: a.ID}, nil
		},
	}
}

type adapter struct {
	s       *tracker.Store
	web     func() string
	account wire.AccountID
}

func (a *adapter) ID() string              { return id }
func (a *adapter) Account() wire.AccountID { return a.account }

func (a *adapter) Flags() []provider.Capability {
	return []provider.Capability{provider.CapPriority, provider.CapSubItems, provider.CapDates, provider.CapEstimate}
}

func (a *adapter) PollPolicy() provider.PollPolicy {
	return provider.PollPolicy{MinInterval: time.Second, RequestsPerHour: 3600}
}

// failure gives the provider error of a store error.
func failure(err error) error {
	var op *tracker.OpError
	if errors.As(err, &op) {
		err = op.Err
	}
	var kind error
	switch {
	case err == nil, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, tracker.ErrNotFound):
		kind = provider.ErrNotFound
	case errors.Is(err, tracker.ErrStale), errors.Is(err, tracker.ErrFrozen): // a conflict
		kind = provider.ErrStale
	case errors.Is(err, tracker.ErrTooLarge):
		kind = provider.ErrTooLarge
	case errors.Is(err, tracker.ErrOtherBatch):
		kind = provider.ErrOtherBatch
	default:
		kind = provider.ErrVendor
	}
	// A person reads the text. The reason of the state follows the sentinel.
	return &provider.Error{Kind: kind, Message: strings.TrimPrefix(err.Error(), tracker.ErrState.Error()+": ")}
}

// apply writes one operation as the agent of ctx.
func (a *adapter) apply(ctx context.Context, op tracker.Op) (tracker.Result, error) {
	out, err := a.s.Apply(ctx, tracker.Batch{Ops: []tracker.Op{op}, Agent: provider.AgentOf(ctx)})
	if err != nil {
		return tracker.Result{}, failure(err)
	}
	return out[0], nil
}

func (a *adapter) Probe(ctx context.Context) (provider.Identity, error) {
	p, err := a.s.EnsureUser(ctx, "")
	if err != nil {
		return provider.Identity{}, failure(err)
	}
	return provider.Identity{Person: person(p)}, nil
}

// Poll gives one event for each project that changed. The cursor is the number of the newest change.
func (a *adapter) Poll(ctx context.Context, since provider.Cursor) (provider.EventPage, error) {
	seq, bad := strconv.ParseInt(string(since), 10, 64)
	changes, head, err := a.s.ChangedSince(ctx, seq)
	if err != nil {
		return provider.EventPage{}, failure(err)
	}
	out := provider.EventPage{Events: []wire.ProviderEvent{}, Cursor: provider.Cursor(strconv.FormatInt(head, 10)),
		Baseline: bad != nil || seq > head} // a number above head is of another file
	if out.Baseline {
		return out, nil
	}
	for _, c := range changes {
		ref, _ := json.Marshal(a.projectRef(c.Project, "")) // a ref of strings always marshals
		out.Events = append(out.Events, wire.ProviderEvent{
			ID: fmt.Sprintf("%s-%s-%d", id, c.Project, c.Seq), Schema: 1, Provider: id, Account: a.account,
			Kind: "item", Action: "updated", Subject: wire.SubjectRef{Kind: "project", Ref: ref}, At: time.Now().UTC(),
		})
	}
	return out, nil
}

func (a *adapter) LiveFeedTimeout() time.Duration { return silence }

func (a *adapter) LiveFeed(ctx context.Context, _ string, got func(provider.LiveSignal)) error {
	changes := a.s.Changes(ctx) // before the first signal: its poll then misses no change
	got(provider.LiveSignal{Kind: provider.LiveAlive})
	for range changes {
		got(provider.LiveSignal{Kind: provider.LiveChanged})
	}
	return ctx.Err()
}

func (a *adapter) projectRef(projectID, key string) wire.ProjectRef {
	return wire.ProjectRef{Account: a.account, ID: projectID, Key: key}
}

func (a *adapter) itemURL(key string) string { return a.web() + "/ui/item/" + key }

// ref is the ref of an item of the key "ENG-1".
func (a *adapter) ref(projectID, itemID, key string) wire.ItemRef {
	prefix, _, _ := strings.Cut(key, "-")
	return wire.ItemRef{Project: a.projectRef(projectID, prefix), ID: itemID, Key: key, URL: a.itemURL(key)}
}

func (a *adapter) stored(ctx context.Context, projectID string) (tracker.Project, error) {
	all, err := a.s.Projects(ctx)
	if err != nil {
		return tracker.Project{}, failure(err)
	}
	i := slices.IndexFunc(all, func(p tracker.Project) bool { return p.ID == projectID })
	if i < 0 {
		return tracker.Project{}, &provider.Error{Kind: provider.ErrNotFound, Message: "OverSire has no project with that id."}
	}
	return all[i], nil
}

func (a *adapter) project(p tracker.Project) provider.Project {
	return provider.Project{Ref: a.projectRef(p.ID, p.Key), Identifier: p.Key, Title: p.Name,
		URL: a.web() + "/ui/project/" + p.Key, Closed: !p.ArchivedAt.IsZero(), Logo: logo(p.Logo)}
}

func logo(l tracker.Logo) *provider.ProjectLogo {
	if l.Kind == "" {
		return nil
	}
	out := provider.ProjectLogo(l)
	return &out
}

func (a *adapter) Projects(ctx context.Context) ([]provider.Project, error) {
	all, err := a.s.Projects(ctx)
	if err != nil {
		return nil, failure(err)
	}
	out := []provider.Project{}
	for _, p := range all {
		out = append(out, a.project(p))
	}
	slices.SortStableFunc(out, func(a, b provider.Project) int {
		return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	})
	return out, nil
}

func (a *adapter) CreateProject(ctx context.Context, d provider.ProjectDraft) (provider.Project, error) {
	res, err := a.apply(ctx, tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{
		Key: d.Key, Name: d.Name, Description: d.Description}})
	if err != nil {
		return provider.Project{}, err
	}
	p, err := a.stored(ctx, res.ID)
	return a.project(p), err
}

func (a *adapter) ArchiveProject(ctx context.Context, p wire.ProjectRef, on bool) error {
	_, err := a.apply(ctx, tracker.ArchiveProject{ID: p.ID, On: on})
	return err
}

func (a *adapter) AddStatus(ctx context.Context, p wire.ProjectRef, name, group string) error {
	_, err := a.apply(ctx, tracker.AddStatus{Project: p.ID, Name: name, Group: group})
	return err
}

func (a *adapter) Statuses(ctx context.Context, p wire.ProjectRef) ([]provider.StatusOption, error) {
	list, err := a.s.Statuses(ctx, p.ID)
	if err != nil {
		return nil, failure(err)
	}
	out := []provider.StatusOption{}
	for _, s := range list {
		out = append(out, provider.StatusOption(s))
	}
	return out, nil
}

func person(p tracker.Person) wire.PersonRef {
	return wire.PersonRef{ID: p.ID, Name: p.Name, Login: p.Name}
}

func (a *adapter) Members(ctx context.Context) ([]wire.PersonDetail, error) {
	list, err := a.s.People(ctx)
	if err != nil {
		return nil, failure(err)
	}
	out := []wire.PersonDetail{}
	for _, p := range list {
		out = append(out, wire.PersonDetail{ID: p.ID, Name: p.Name, Login: p.Name, Sources: []string{id + ":" + a.account.ID}})
	}
	return out, nil
}

// priority gives the text of Item.Fields: "urgent" is "Urgent", and "none" is "".
func priority(s string) string {
	if s == "" || s == "none" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// storedPriority is the priority that the store keeps: it has no "none".
func storedPriority(s *string) *string {
	if s != nil && *s == "none" {
		return new(string)
	}
	return s
}

func (a *adapter) comment(key string, c tracker.Comment) provider.Comment {
	return provider.Comment{ID: c.ID, Author: c.Author, Agent: c.Agent, CreatedAt: c.CreatedAt, Edited: !c.EditedAt.IsZero(), Body: c.Body, URL: a.itemURL(key)}
}

func (a *adapter) item(i tracker.Item) provider.Item {
	out := provider.Item{
		ID: i.ID, Key: i.Key, Title: i.Title, Body: i.Body, URL: a.itemURL(i.Key), StatusOptionID: i.Status,
		Fields: map[string]string{}, Assignees: []string{}, Labels: []string{},
		Author: i.Author, UpdatedBy: i.UpdatedBy, Agent: i.Agent, Revision: i.Revision,
		UpdatedAt: i.UpdatedAt, ActivityAt: i.ActivityAt, CreatedAt: i.CreatedAt,
		CommentCount: i.Comments, ParentID: i.Parent, EpicID: i.Epic,
	}
	for k, v := range map[string]string{provider.FieldPriority: priority(i.Priority), provider.FieldStart: i.StartDay,
		provider.FieldDue: i.DueDay, provider.FieldEstimate: i.Estimate} {
		if v != "" {
			out.Fields[k] = v
		}
	}
	for _, p := range i.Assignees {
		out.Assignees = append(out.Assignees, p.Name)
	}
	for _, l := range i.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	if i.LastComment != nil {
		c := a.comment(i.Key, *i.LastComment)
		out.LastComment = &c
	}
	return out
}

func (a *adapter) listed(list []tracker.Item) []provider.Item {
	out := []provider.Item{}
	for _, i := range list {
		out = append(out, a.item(i))
	}
	return out
}

func (a *adapter) Items(ctx context.Context, p wire.ProjectRef, since time.Time, limit int) ([]provider.Item, error) {
	list, err := a.s.Items(ctx, tracker.ItemFilter{Project: p.ID, Since: since, Limit: limit})
	if err != nil {
		return nil, failure(err)
	}
	return a.listed(list), nil
}

func (a *adapter) Index(ctx context.Context, p wire.ProjectRef) ([]provider.ItemStub, error) {
	list, err := a.s.Items(ctx, tracker.ItemFilter{Project: p.ID, Short: true})
	if err != nil {
		return nil, failure(err)
	}
	out := []provider.ItemStub{}
	for _, i := range list {
		out = append(out, provider.ItemStub{ID: i.ID, Key: i.Key, ParentID: i.Parent, StateID: i.Status, EpicID: i.Epic,
			ActivityAt: i.ActivityAt})
	}
	return out, nil
}

// ItemsByID gives the items of the ids that are not deleted and not in triage, in one read. The board uses it for the
// items that it did not load.
func (a *adapter) ItemsByID(ctx context.Context, ids []string) ([]provider.Item, error) {
	list, err := a.s.Items(ctx, tracker.ItemFilter{IDs: ids, Archived: true})
	if err != nil {
		return nil, failure(err)
	}
	return a.listed(list), nil
}

func (a *adapter) Item(ctx context.Context, i wire.ItemRef) (provider.Item, error) {
	it, err := a.s.Item(ctx, i.ID)
	if err != nil {
		return provider.Item{}, failure(err)
	}
	return a.item(it), nil
}

func (a *adapter) Comments(ctx context.Context, i wire.ItemRef) ([]provider.Comment, error) {
	list, err := a.s.Comments(ctx, []string{i.ID})
	if err != nil {
		return nil, failure(err)
	}
	out := []provider.Comment{}
	for _, c := range list[i.ID] {
		out = append(out, a.comment(i.Key, c))
	}
	return out, nil
}

func (a *adapter) Details(ctx context.Context, items []wire.ItemRef) (map[string]provider.ItemDetail, error) {
	ids := make([]string, len(items))
	for n, i := range items {
		ids[n] = i.ID
	}
	comments, err := a.s.Comments(ctx, ids)
	if err != nil {
		return nil, failure(err)
	}
	links, err := a.s.Links(ctx, ids)
	if err != nil {
		return nil, failure(err)
	}
	files, err := a.s.Files(ctx, ids)
	if err != nil {
		return nil, failure(err)
	}
	out := map[string]provider.ItemDetail{}
	for _, i := range items {
		d := provider.ItemDetail{Comments: []provider.Comment{}, Links: []string{}, Files: a.attachments(i.Key, files[i.ID])}
		for _, c := range comments[i.ID] {
			d.Comments = append(d.Comments, a.comment(i.Key, c))
		}
		for _, l := range links[i.ID] {
			d.Links = append(d.Links, l.URL)
		}
		out[i.Key] = d
	}
	return out, nil
}

func draft(d provider.ItemDraft) tracker.ItemDraft {
	return tracker.ItemDraft{Title: d.Title, Body: d.BodyMarkdown, Status: d.Status, Priority: *storedPriority(&d.Priority),
		Estimate: d.Estimate, StartDay: d.StartDate, DueDay: d.DueDate, Parent: d.Parent, Labels: d.Labels}
}

func (a *adapter) Create(ctx context.Context, p wire.ProjectRef, d provider.ItemDraft) (wire.ItemRef, error) {
	res, err := a.apply(ctx, tracker.CreateItem{Project: p.ID, ItemDraft: draft(d)})
	if err != nil {
		return wire.ItemRef{}, err
	}
	return a.ref(p.ID, res.ID, res.Key), nil
}

func (a *adapter) Update(ctx context.Context, i wire.ItemRef, patch wire.ItemPatch) error {
	_, err := a.apply(ctx, tracker.EditItem{Item: i.ID, ItemPatch: itemPatch(patch, provider.CauseOf(ctx))})
	return err
}

func itemPatch(p wire.ItemPatch, why provider.Cause) tracker.ItemPatch {
	return tracker.ItemPatch{Title: p.Title, Body: p.BodyMarkdown, Status: p.Status, Priority: storedPriority(p.Priority),
		Estimate: p.Estimate, StartDay: p.StartDate, DueDay: p.DueDate, Parent: p.Parent, Labels: p.Labels,
		Assignees: p.Assignees, Revision: p.Revision, Cause: tracker.Cause(why)}
}

func (a *adapter) AssignMe(ctx context.Context, i wire.ItemRef) error {
	_, err := a.apply(ctx, tracker.AssignMe{Item: i.ID})
	return err
}

func (a *adapter) Comment(ctx context.Context, i wire.ItemRef, markdown string) error {
	_, err := a.apply(ctx, tracker.AddComment{Item: i.ID, Body: markdown})
	return err
}

// ownComment refuses a comment of another item.
func (a *adapter) ownComment(ctx context.Context, i wire.ItemRef, commentID string) error {
	list, err := a.Comments(ctx, i)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(list, func(c provider.Comment) bool { return c.ID == commentID }) {
		return &provider.Error{Kind: provider.ErrNotFound, Message: i.Key + " has no comment with that id."}
	}
	return nil
}

func (a *adapter) EditComment(ctx context.Context, i wire.ItemRef, commentID, markdown string) error {
	if err := a.ownComment(ctx, i, commentID); err != nil {
		return err
	}
	_, err := a.apply(ctx, tracker.EditComment{ID: commentID, Body: markdown})
	return err
}

func (a *adapter) DeleteComment(ctx context.Context, i wire.ItemRef, commentID string) error {
	if err := a.ownComment(ctx, i, commentID); err != nil {
		return err
	}
	_, err := a.apply(ctx, tracker.DeleteComment{ID: commentID})
	return err
}

func (a *adapter) ArchiveItem(ctx context.Context, i wire.ItemRef, on bool) error {
	_, err := a.apply(ctx, tracker.ArchiveItem{Item: i.ID, On: on})
	return err
}

func (a *adapter) DeleteItem(ctx context.Context, i wire.ItemRef) error {
	_, err := a.apply(ctx, tracker.DeleteItem{Item: i.ID})
	return err
}

func (a *adapter) DeletedItem(ctx context.Context, i wire.ItemRef) (provider.Item, error) {
	it, err := a.s.DeletedItem(ctx, i.Key)
	if err == nil && time.Since(it.DeletedAt) > tracker.Retention {
		err = tracker.ErrNotFound
	}
	if err != nil {
		return provider.Item{}, failure(err)
	}
	out := a.item(it)
	out.DeletedAt, out.RestoreBy = it.DeletedAt, it.DeletedAt.Add(tracker.Retention)
	return out, nil
}

// RestoreItem takes a ref with no ID too: no other read gives the id of a deleted item.
func (a *adapter) RestoreItem(ctx context.Context, i wire.ItemRef) error {
	if i.ID == "" {
		it, err := a.s.DeletedItem(ctx, i.Key)
		if err != nil {
			return failure(err)
		}
		i.ID = it.ID
	}
	_, err := a.apply(ctx, tracker.RestoreItem{Item: i.ID})
	return err
}

func (a *adapter) SearchItems(ctx context.Context, query string, projects []wire.ProjectRef, limit int) ([]provider.Item, error) {
	ids := []string{""} // all projects
	if projects != nil {
		ids = ids[:0]
		for _, p := range projects {
			ids = append(ids, p.ID)
		}
	}
	out := []provider.Item{}
	for _, projectID := range ids {
		list, err := a.s.Search(ctx, query, projectID, limit-len(out))
		if err != nil {
			return nil, failure(err)
		}
		out = append(out, a.listed(list)...)
	}
	return out, nil
}

func (a *adapter) ItemByKey(ctx context.Context, key string) (wire.ItemRef, error) {
	it, err := a.s.ItemByRef(ctx, key)
	if err != nil {
		return wire.ItemRef{}, failure(err)
	}
	return a.ref(it.Project, it.ID, it.Key), nil
}

func (a *adapter) Labels(ctx context.Context, p wire.ProjectRef) ([]provider.StatusOption, error) {
	list, err := a.s.Labels(ctx, p.ID)
	if err != nil {
		return nil, failure(err)
	}
	out := []provider.StatusOption{}
	for _, l := range list {
		out = append(out, provider.StatusOption{ID: l.ID, Name: l.Name, Color: l.Color})
	}
	return out, nil
}

func (a *adapter) ItemLabelIDs(ctx context.Context, i wire.ItemRef) ([]string, error) {
	it, err := a.s.Item(ctx, i.ID)
	if err != nil {
		return nil, failure(err)
	}
	out := []string{}
	for _, l := range it.Labels {
		out = append(out, l.ID)
	}
	return out, nil
}

func (a *adapter) CreateLabel(ctx context.Context, p wire.ProjectRef, name, color string) (string, error) {
	res, err := a.apply(ctx, tracker.AddLabel{Project: p.ID, Name: name, Color: color})
	return res.ID, err
}

func (a *adapter) Links(ctx context.Context, i wire.ItemRef) ([]string, error) {
	list, err := a.s.Links(ctx, []string{i.ID})
	if err != nil {
		return nil, failure(err)
	}
	out := []string{}
	for _, l := range list[i.ID] {
		out = append(out, l.URL)
	}
	return out, nil
}

func (a *adapter) AddLink(ctx context.Context, i wire.ItemRef, link, title string) error {
	_, err := a.apply(ctx, tracker.AddLink{Item: i.ID, URL: link, Title: title})
	return err
}

func (a *adapter) RemoveLink(ctx context.Context, i wire.ItemRef, link string) error {
	_, err := a.apply(ctx, tracker.RemoveLink{Item: i.ID, URL: link})
	return err
}

// related is the other item of a relation. A linked one keeps the account of its tracker, as "plane:acme".
func (a *adapter) related(r tracker.Relation) wire.ItemRelation {
	out := wire.ItemRelation{Kind: wire.RelationKind(r.Kind)}
	if !r.Linked {
		out.Item = a.ref(r.Other.Project, r.Other.ID, r.Other.Key)
		return out
	}
	vendor, account, _ := strings.Cut(r.Other.Account, ":")
	prefix, _, _ := strings.Cut(r.Other.Key, "-")
	out.Item = wire.ItemRef{ID: r.Other.ID, Key: r.Other.Key, URL: r.Other.URL,
		Project: wire.ProjectRef{Account: wire.AccountID{Provider: vendor, ID: account}, ID: r.Other.Project, Key: prefix}}
	return out
}

func stored(r wire.ItemRelation) tracker.Relation {
	out := tracker.Relation{Kind: string(r.Kind), Other: tracker.Ref{ID: r.Item.ID}}
	if account := r.Item.Project.Account; account.Provider != id {
		out.Linked = true
		out.Other = tracker.Ref{ID: r.Item.ID, Key: r.Item.Key, Project: r.Item.Project.ID,
			Account: account.Provider + ":" + account.ID, URL: r.Item.URL}
	}
	return out
}

func (a *adapter) Relations(ctx context.Context, i wire.ItemRef) ([]wire.ItemRelation, error) {
	list, err := a.s.Relations(ctx, []string{i.ID})
	if err != nil {
		return nil, failure(err)
	}
	out := []wire.ItemRelation{}
	for _, r := range list[i.ID] {
		out = append(out, a.related(r))
	}
	return out, nil
}

func (a *adapter) Relate(ctx context.Context, i wire.ItemRef, p wire.RelationPatch) error {
	_, err := a.apply(ctx, relate(i.ID, p))
	return err
}

func relate(item string, p wire.RelationPatch) tracker.Relate {
	op := tracker.Relate{Item: item}
	for _, r := range p.Add {
		op.Add = append(op.Add, stored(r))
	}
	for _, r := range p.Remove {
		op.Remove = append(op.Remove, stored(r))
	}
	return op
}

func (a *adapter) ProjectRelations(ctx context.Context, p wire.ProjectRef) (map[string][]wire.ItemRelation, error) {
	items, err := a.s.Items(ctx, tracker.ItemFilter{Project: p.ID, Archived: true, Triage: true, Short: true})
	if err != nil {
		return nil, failure(err)
	}
	ids, keys := make([]string, len(items)), map[string]string{}
	out := map[string][]wire.ItemRelation{} // each item has an entry, also with no relation
	for n, i := range items {
		ids[n], keys[i.ID], out[i.Key] = i.ID, i.Key, nil
	}
	list, err := a.s.Relations(ctx, ids)
	if err != nil {
		return nil, failure(err)
	}
	for itemID, relations := range list {
		for _, r := range relations {
			out[keys[itemID]] = append(out[keys[itemID]], a.related(r))
		}
	}
	return out, nil
}

// Timeline gives the history and the comments of an item. A change of the body gives no entry.
func (a *adapter) Timeline(ctx context.Context, i wire.ItemRef, _ []provider.StatusOption, _ string) ([]provider.ActivityEntry, error) {
	history, err := a.s.History(ctx, i.ID)
	if err != nil {
		return nil, failure(err)
	}
	comments, err := a.Comments(ctx, i)
	if err != nil {
		return nil, err
	}
	out := []provider.ActivityEntry{}
	add := func(c provider.ItemChange, actor string, at time.Time) {
		out = append(out, provider.NewActivityEntry("", i.ID, c, actor, a.itemURL(i.Key), at))
	}
	for _, h := range history {
		for _, c := range changes(h) {
			add(c, h.Actor, h.At)
		}
	}
	for _, c := range comments {
		add(provider.ItemChange{Kind: "comments", New: 1, Last: &c}, cmp.Or(c.Agent, c.Author), c.CreatedAt)
	}
	slices.SortStableFunc(out, func(a, b provider.ActivityEntry) int { return a.At.Compare(b.At) })
	return out, nil
}

// changes gives the changes of one entry of the history.
func changes(h tracker.Activity) []provider.ItemChange {
	switch {
	case h.ID == "": // from before a move
		return []provider.ItemChange{{Kind: "field", Name: h.Kind, To: h.Body}}
	case h.Kind == (tracker.ItemCreated{}).Kind():
		return []provider.ItemChange{{Kind: "added"}}
	case h.Kind == (tracker.ItemArchived{}).Kind():
		var p tracker.ItemArchived
		if json.Unmarshal(h.Payload, &p) == nil && !p.Archived {
			return []provider.ItemChange{{Kind: "reopened"}}
		}
		return []provider.ItemChange{{Kind: "closed"}}
	}
	var out []provider.ItemChange
	for _, c := range h.Changes {
		field := func(name, from, to string) {
			out = append(out, provider.ItemChange{Kind: "field", Name: name, From: from, To: to})
		}
		switch c.Field {
		case "body":
		case "status":
			out = append(out, provider.ItemChange{Kind: "status", From: c.From, To: c.To})
		case "title":
			field("Title", c.From, c.To)
		case "labels":
			field("Labels", c.From, c.To)
		case "parent":
			field("Parent", c.From, c.To)
		case provider.FieldPriority:
			field(c.Field, priority(c.From), priority(c.To))
		case "Assignees":
			out = append(out, assigned(c.From, c.To)...)
		default:
			field(c.Field, c.From, c.To)
		}
	}
	return out
}

// assigned gives one change for each name that is in only one of the two lists.
func assigned(from, to string) []provider.ItemChange {
	names := func(list string) []string {
		if list == "" {
			return nil
		}
		return strings.Split(list, ", ")
	}
	old, now := names(from), names(to)
	var out []provider.ItemChange
	for _, n := range now {
		if !slices.Contains(old, n) {
			out = append(out, provider.ItemChange{Kind: "assigned", User: n})
		}
	}
	for _, n := range old {
		if !slices.Contains(now, n) {
			out = append(out, provider.ItemChange{Kind: "unassigned", User: n})
		}
	}
	return out
}

func attachment(f tracker.File) provider.Attachment {
	return provider.Attachment{ID: f.ID, Name: f.Name, Size: int(f.Size), CreatedAt: f.CreatedAt,
		MimeType: cmp.Or(f.Mime, "application/octet-stream")}
}

// attachments leaves out the pictures of the bodies and the comments.
func (a *adapter) attachments(itemKey string, files []tracker.File) []provider.Attachment {
	out := []provider.Attachment{}
	for _, f := range files {
		if !f.Inline {
			listed := attachment(f)
			listed.URL = a.fileURL(itemKey, f.ID)
			out = append(out, listed)
		}
	}
	return out
}

func (a *adapter) Attachments(ctx context.Context, i wire.ItemRef) ([]provider.Attachment, error) {
	list, err := a.s.Files(ctx, []string{i.ID})
	if err != nil {
		return nil, failure(err)
	}
	return a.attachments(i.Key, list[i.ID]), nil
}

// open gives the bytes of a file of the item, or of each item when itemID is "".
func (a *adapter) open(ctx context.Context, itemID, fileID string) (io.ReadCloser, tracker.File, error) {
	r, f, err := a.s.OpenFile(ctx, fileID)
	if err != nil {
		return nil, f, failure(err)
	}
	if itemID != "" && f.Item != itemID {
		r.Close()
		return nil, f, &provider.Error{Kind: provider.ErrNotFound, Message: "The item has no file with that id."}
	}
	return r, f, nil
}

func (a *adapter) OpenFile(ctx context.Context, i wire.ItemRef, fileID string) (io.ReadCloser, provider.Attachment, error) {
	r, f, err := a.open(ctx, i.ID, fileID)
	return r, attachment(f), err
}

// fileURL is the address of the route of the daemon that sends the bytes.
func (a *adapter) fileURL(itemKey, fileID string) string {
	return a.web() + "/v1/item-files/" + url.PathEscape(fileID) + "?key=" + url.QueryEscape(itemKey)
}

func (a *adapter) AttachmentURL(_ context.Context, i wire.ItemRef, f provider.Attachment) (string, error) {
	return a.fileURL(i.Key, f.ID), nil
}

func (a *adapter) AssetURL(ctx context.Context, fileID string) (string, error) {
	r, f, err := a.open(ctx, "", fileID)
	if err != nil {
		return "", err
	}
	r.Close()
	it, err := a.s.Item(ctx, f.Item)
	if err != nil {
		return "", failure(err)
	}
	return a.fileURL(it.Key, fileID), nil
}

func (a *adapter) AssetIDs(markdown string) []string {
	out := []string{}
	for _, m := range assetRE.FindAllStringSubmatch(markdown, -1) {
		out = append(out, m[1])
	}
	return out
}

func (a *adapter) Attach(ctx context.Context, i wire.ItemRef, f provider.Upload) (string, error) {
	sha, _, err := a.s.PutBytes(ctx, bytes.NewReader(f.Data))
	if err != nil {
		return "", failure(err)
	}
	res, err := a.apply(ctx, tracker.AddFile{Item: i.ID, Name: f.Name, Mime: f.MimeType, SHA256: sha})
	return res.ID, err
}

func (a *adapter) HasBytes(ctx context.Context, sha256 string) (bool, error) {
	has, err := a.s.HasBytes(ctx, sha256)
	return has, failure(err)
}

// PutBytes keeps bytes of a different hash too: the daily clean removes them.
func (a *adapter) PutBytes(ctx context.Context, sha256 string, r io.Reader) error {
	got, _, err := a.s.PutBytes(ctx, r)
	if err != nil {
		return failure(err)
	}
	if got != sha256 {
		return &provider.Error{Kind: provider.ErrHash}
	}
	return nil
}

func (a *adapter) OpenBytes(ctx context.Context, sha256 string) (io.ReadCloser, error) {
	switch has, err := a.HasBytes(ctx, sha256); {
	case err != nil:
		return nil, err
	case !has:
		return nil, &provider.Error{Kind: provider.ErrNotFound, Message: "The store has no bytes with that hash."}
	}
	f, err := os.Open(a.s.Path(sha256))
	if err != nil {
		return nil, failure(err)
	}
	return f, nil
}

func (a *adapter) RemoveAttachment(ctx context.Context, i wire.ItemRef, fileID string) error {
	r, _, err := a.open(ctx, i.ID, fileID)
	if err != nil {
		return err
	}
	r.Close()
	_, err = a.apply(ctx, tracker.RemoveFile{ID: fileID})
	return err
}

func (a *adapter) intakeItem(i tracker.Item) provider.IntakeItem {
	out := provider.IntakeItem{ID: i.ID, WorkItemID: i.ID, Name: i.Title, Priority: priority(i.Priority),
		CreatedAt: i.CreatedAt, Author: cmp.Or(i.AuthorAgent, i.Author), Status: provider.IntakeStatus(i.Triage),
		SnoozedUntil: i.SnoozedUntil}
	if out.Status == provider.IntakePending {
		out.Status = "" // as the other trackers
	}
	if out.Status != provider.IntakeSnoozed {
		out.SnoozedUntil = time.Time{}
	}
	return out
}

// Intake gives no accepted item: an accepted item is only an item.
func (a *adapter) Intake(ctx context.Context, p wire.ProjectRef, statuses ...provider.IntakeStatus) ([]provider.IntakeItem, error) {
	if len(statuses) == 0 {
		statuses = []provider.IntakeStatus{provider.IntakePending}
	}
	list, err := a.s.Intake(ctx, p.ID)
	if err != nil {
		return nil, failure(err)
	}
	out := []provider.IntakeItem{}
	for _, i := range list {
		if slices.Contains(statuses, provider.IntakeStatus(i.Triage)) {
			out = append(out, a.intakeItem(i))
		}
	}
	return out, nil
}

func detail(i tracker.Item) provider.IntakeDetail {
	out := provider.IntakeDetail{Sequence: i.Number, Body: i.Body, Labels: []string{}, Revision: i.Revision}
	for _, l := range i.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	return out
}

func (a *adapter) IntakeDetail(ctx context.Context, _ wire.ProjectRef, i provider.IntakeItem) (provider.IntakeDetail, error) {
	it, err := a.s.Item(ctx, i.WorkItemID)
	if err != nil {
		return provider.IntakeDetail{}, failure(err)
	}
	return detail(it), nil
}

func (a *adapter) IntakeDetails(ctx context.Context, p wire.ProjectRef) (map[string]provider.IntakeDetail, error) {
	list, err := a.s.Intake(ctx, p.ID)
	if err != nil {
		return nil, failure(err)
	}
	out := map[string]provider.IntakeDetail{}
	for _, i := range list {
		if provider.IntakeStatus(i.Triage) == provider.IntakePending {
			out[i.ID] = detail(i)
		}
	}
	return out, nil
}

func (a *adapter) IntakeNumbers(ctx context.Context, p wire.ProjectRef) (map[string]int, error) {
	list, err := a.s.Items(ctx, tracker.ItemFilter{Project: p.ID, Triage: true, Short: true})
	if err != nil {
		return nil, failure(err)
	}
	out := map[string]int{}
	for _, i := range list {
		out[i.ID] = i.Number
	}
	return out, nil
}

func (a *adapter) IntakeURL(p wire.ProjectRef) string { return a.web() + "/ui/intake/" + p.Key }

func (a *adapter) CreateIntake(ctx context.Context, p wire.ProjectRef, d provider.ItemDraft) (wire.ItemRef, provider.IntakeItem, error) {
	res, err := a.apply(ctx, tracker.CreateIntake{Project: p.ID, ItemDraft: draft(d)})
	if err != nil {
		return wire.ItemRef{}, provider.IntakeItem{}, err
	}
	it, err := a.s.Item(ctx, res.ID)
	if err != nil {
		return wire.ItemRef{}, provider.IntakeItem{}, failure(err)
	}
	return a.ref(p.ID, res.ID, res.Key), a.intakeItem(it), nil
}

func (a *adapter) Triage(ctx context.Context, p wire.ProjectRef, i provider.IntakeItem, act provider.IntakeAction) error {
	if act.Kind == "update" {
		item := wire.ItemRef{Project: p, ID: i.WorkItemID}
		if err := a.Update(ctx, item, act.Patch); err != nil {
			return err
		}
		if len(act.Relations) == 0 {
			return nil
		}
		return a.Relate(ctx, item, wire.RelationPatch{Add: act.Relations})
	}
	_, err := a.apply(ctx, tracker.Triage{Item: i.WorkItemID, TriageAction: triageAction(act)})
	return err
}

func triageAction(a provider.IntakeAction) tracker.TriageAction {
	return tracker.TriageAction{Kind: string(a.Kind), Until: a.Until, DuplicateOf: a.DuplicateOf}
}

func day(s string) time.Time {
	t, _ := time.Parse(time.DateOnly, s) // the store keeps only good days; "" is the zero time
	return t
}

func dayText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}

func (a *adapter) epic(p wire.ProjectRef, e tracker.Epic) provider.Epic {
	return provider.Epic{ID: e.ID, Title: e.Title, Goal: e.Goal, State: provider.EpicState(e.State), NativeState: e.State,
		Lead: e.Lead.Name, StartDate: day(e.StartDay), TargetDate: day(e.TargetDay), Project: p,
		URL:       a.web() + "/ui/epic/" + p.Key + "/" + e.ID,
		CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt, LinkedAt: e.Items, Health: provider.EpicHealth(e.Health),
		EventID: e.EventKey}
}

func (a *adapter) Epics(ctx context.Context, p wire.ProjectRef) ([]provider.Epic, error) {
	stored, err := a.stored(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	list, err := a.s.Epics(ctx, p.ID)
	if err != nil {
		return nil, failure(err)
	}
	out := []provider.Epic{}
	for _, e := range list {
		out = append(out, a.epic(a.projectRef(p.ID, stored.Key), e))
	}
	return out, nil
}

// madeEpic reads an epic after a write.
func (a *adapter) madeEpic(ctx context.Context, p wire.ProjectRef, epicID string) (provider.Epic, error) {
	list, err := a.Epics(ctx, p)
	if err != nil {
		return provider.Epic{}, err
	}
	i := slices.IndexFunc(list, func(e provider.Epic) bool { return e.ID == epicID })
	if i < 0 {
		return provider.Epic{}, &provider.Error{Kind: provider.ErrNotFound}
	}
	return list[i], nil
}

func (a *adapter) CreateEpic(ctx context.Context, p wire.ProjectRef, d provider.EpicDraft) (provider.Epic, error) {
	res, err := a.apply(ctx, tracker.CreateEpic{Project: p.ID, EpicDraft: epicDraft(d)})
	if err != nil {
		return provider.Epic{}, err
	}
	return a.madeEpic(ctx, p, res.ID)
}

func epicDraft(d provider.EpicDraft) tracker.EpicDraft {
	return tracker.EpicDraft{Title: d.Title, Goal: d.Goal, Lead: d.Lead, State: string(d.State),
		StartDay: dayText(d.StartDate), TargetDay: dayText(d.TargetDate)}
}

func epicPatch(p provider.EpicPatch, why provider.Cause) tracker.EpicPatch {
	out := tracker.EpicPatch{Title: p.Title, Goal: p.Goal, Lead: p.Lead, State: (*string)(p.State), Cause: tracker.Cause(why)}
	if p.StartDate != nil {
		text := dayText(*p.StartDate)
		out.StartDay = &text
	}
	if p.TargetDate != nil {
		text := dayText(*p.TargetDate)
		out.TargetDay = &text
	}
	return out
}

func (a *adapter) UpdateEpic(ctx context.Context, e provider.Epic, patch provider.EpicPatch) (provider.Epic, error) {
	change := epicPatch(patch, provider.CauseOf(ctx))
	if _, err := a.apply(ctx, tracker.EditEpic{Epic: e.ID, EpicPatch: change}); err != nil {
		return provider.Epic{}, err
	}
	return a.madeEpic(ctx, e.Project, e.ID)
}

func (a *adapter) SetEpic(ctx context.Context, i wire.ItemRef, epicID string) error {
	_, err := a.apply(ctx, tracker.SetEpic{Item: i.ID, Epic: epicID})
	return err
}

func (a *adapter) PostEpicUpdate(ctx context.Context, e provider.Epic, h provider.EpicHealth, markdown string) error {
	_, err := a.apply(ctx, tracker.PostUpdate{Epic: e.ID, Health: string(h), Body: markdown})
	return err
}

func (a *adapter) Settings(ctx context.Context, p wire.ProjectRef) (provider.ProjectSettings, error) {
	none := provider.ProjectSettings{}
	r, err := a.stored(ctx, p.ID)
	if err != nil {
		return none, err
	}
	statuses, err := a.Statuses(ctx, p)
	if err != nil {
		return none, err
	}
	labels, err := a.Labels(ctx, p)
	if err != nil {
		return none, err
	}
	people, err := a.s.People(ctx)
	if err != nil {
		return none, failure(err)
	}
	out := provider.ProjectSettings{Name: r.Name, Key: r.Key, Description: r.Description, Logo: logo(r.Logo),
		Statuses: statuses, Labels: labels, Members: []provider.ProjectMember{},
		Features: r.Features, ReadOnlyFeatures: []string{}}
	for _, m := range people {
		out.Members = append(out.Members, provider.ProjectMember{Person: person(m)})
	}
	if r.Lead.ID != "" {
		lead := person(r.Lead)
		out.Lead = &lead
	}
	if r.DefaultAssignee.ID != "" {
		assignee := person(r.DefaultAssignee)
		out.DefaultAssignee = &assignee
	}
	for _, o := range provider.Priorities {
		out.Priorities = append(out.Priorities, o.ID)
	}
	return out, nil
}

func (a *adapter) EditableSettings() []provider.SettingsField {
	return []provider.SettingsField{"name", "description", "logo", "lead", "defaultAssignee", "features", "labels"}
}

func (a *adapter) UpdateSettings(ctx context.Context, p wire.ProjectRef, patch provider.SettingsPatch) error {
	if patch.Visibility != nil {
		return provider.Unsupported(provider.CapProjectSettingsEdit)
	}
	change := tracker.ProjectPatch{Name: patch.Name, Description: patch.Description, Lead: patch.Lead,
		DefaultAssignee: patch.DefaultAssignee, Features: patch.Features}
	if patch.Logo != nil {
		l := tracker.Logo(*patch.Logo)
		change.Logo = &l
	}
	var ops []tracker.Op
	if patch.Name != nil || patch.Description != nil || patch.Lead != nil || patch.DefaultAssignee != nil ||
		patch.Logo != nil || len(patch.Features) > 0 {
		ops = append(ops, tracker.EditProject{ID: p.ID, ProjectPatch: change})
	}
	for _, l := range patch.NewLabels {
		ops = append(ops, tracker.AddLabel{Project: p.ID, Name: l.Name, Color: l.Color})
	}
	if len(ops) == 0 {
		return nil
	}
	_, err := a.s.Apply(ctx, tracker.Batch{Ops: ops, Agent: provider.AgentOf(ctx)})
	return failure(err)
}
