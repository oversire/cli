package providertest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// FakeTracker is an in-memory tracker with one project "FAKE" and two items. FAKE-1 is done.
type FakeTracker struct {
	fake
	project     provider.Project
	items       []provider.Item
	comments    map[string][]provider.Comment
	history     map[string][]provider.ActivityEntry
	intake      []provider.IntakeItem
	drafts      map[string]provider.ItemDraft // of the intake items, by work item id
	attachments map[string][]provider.Attachment
	links       map[string][]string
	labels      []provider.StatusOption
	relations   map[string][]wire.ItemRelation
	epics       []provider.Epic
	name, about string
	next        int
}

func NewFakeTracker() *FakeTracker {
	account := wire.AccountID{Provider: "fake-tracker", ID: "fake"}
	t := &FakeTracker{
		fake: fake{account: account, Caps: []provider.Capability{provider.CapDates, provider.CapEstimate, provider.CapPriority, provider.CapSubItems}},
		project: provider.Project{
			Ref: wire.ProjectRef{Account: account, ID: "p1", Key: "FAKE"}, Identifier: "FAKE", Title: "Fake project", URL: "https://tracker.fake/FAKE",
		},
		comments: map[string][]provider.Comment{}, history: map[string][]provider.ActivityEntry{},
		drafts: map[string]provider.ItemDraft{}, attachments: map[string][]provider.Attachment{},
		links: map[string][]string{}, relations: map[string][]wire.ItemRelation{}, name: "Fake project",
	}
	t.add(provider.ItemDraft{Title: "Ship the fake", Status: "done"})
	t.add(provider.ItemDraft{Title: "Add the fake"})
	return t
}

var fakeStatuses = []provider.StatusOption{
	{ID: "todo", Name: "Todo", Color: "#9CA3AF", Group: "unstarted"},
	{ID: "doing", Name: "In Progress", Color: "#3B82F6", Group: "started"},
	{ID: "done", Name: "Done", Color: "#22C55E", Group: "completed"},
}

func (t *FakeTracker) newID(kind string) string {
	t.next++
	return kind + strconv.Itoa(t.next)
}

// add makes an item. The caller holds mu, or is the constructor.
func (t *FakeTracker) add(d provider.ItemDraft) wire.ItemRef {
	id := t.newID("i")
	key := "FAKE-" + id[1:]
	at := t.tick()
	i := provider.Item{
		ID: id, Key: key, Title: d.Title, URL: "https://tracker.fake/" + key, StatusOptionID: d.Status, Body: d.BodyMarkdown,
		ParentID: d.Parent, Fields: map[string]string{}, Assignees: []string{}, Labels: append([]string{}, d.Labels...),
		Author: fakePerson.ID, CreatedAt: at, UpdatedAt: at, ActivityAt: at,
	}
	if i.StatusOptionID == "" {
		i.StatusOptionID = "todo"
	}
	for k, v := range map[string]string{provider.FieldPriority: d.Priority, provider.FieldStart: d.StartDate, provider.FieldDue: d.DueDate, provider.FieldEstimate: d.Estimate} {
		if v != "" {
			i.Fields[k] = v
		}
	}
	t.items = append(t.items, i)
	t.log(i, provider.ItemChange{Kind: "added"}, at)
	return i.Ref(t.project.Ref)
}

func (t *FakeTracker) log(i provider.Item, c provider.ItemChange, at time.Time) {
	t.history[i.ID] = append(t.history[i.ID], provider.NewActivityEntry("", i.ID, c, fakePerson.ID, i.URL, at))
}

// item gives the stored item. The caller holds mu.
func (t *FakeTracker) item(id string) (*provider.Item, error) {
	n := slices.IndexFunc(t.items, func(i provider.Item) bool { return i.ID == id })
	if n < 0 {
		return nil, notFound()
	}
	return &t.items[n], nil
}

func (t *FakeTracker) touch(i *provider.Item) time.Time {
	at := t.tick()
	i.UpdatedAt, i.ActivityAt, i.UpdatedBy = at, at, fakePerson.ID
	return at
}

// newest gives the items, newest activity first. The caller holds mu.
func (t *FakeTracker) newest() []provider.Item {
	out := slices.Clone(t.items)
	slices.SortFunc(out, func(a, b provider.Item) int { return b.ActivityAt.Compare(a.ActivityAt) })
	return out
}

func (t *FakeTracker) Projects(context.Context) ([]provider.Project, error) {
	return []provider.Project{t.project}, nil
}

func (t *FakeTracker) Statuses(context.Context, wire.ProjectRef) ([]provider.StatusOption, error) {
	return slices.Clone(fakeStatuses), nil
}

func (t *FakeTracker) Members(context.Context) ([]wire.PersonDetail, error) {
	return []wire.PersonDetail{{ID: fakePerson.ID, Name: fakePerson.Name, Login: fakePerson.Login}}, nil
}

func (t *FakeTracker) Items(_ context.Context, _ wire.ProjectRef, since time.Time, limit int) ([]provider.Item, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []provider.Item
	for _, i := range t.newest() {
		if i.StatusOptionID != "done" || len(out) < limit && !i.ActivityAt.Before(since) {
			out = append(out, i)
		}
	}
	return out, nil
}

func (t *FakeTracker) Index(context.Context, wire.ProjectRef) ([]provider.ItemStub, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []provider.ItemStub
	for _, i := range t.items {
		out = append(out, provider.ItemStub{ID: i.ID, Key: i.Key, ParentID: i.ParentID, StateID: i.StatusOptionID, ActivityAt: i.ActivityAt, EpicID: i.EpicID})
	}
	return out, nil
}

func (t *FakeTracker) Item(_ context.Context, ref wire.ItemRef) (provider.Item, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil {
		return provider.Item{}, err
	}
	return *i, nil
}

func (t *FakeTracker) Comments(_ context.Context, ref wire.ItemRef) ([]provider.Comment, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.comments[ref.ID]), nil
}

func (t *FakeTracker) Create(_ context.Context, _ wire.ProjectRef, d provider.ItemDraft) (wire.ItemRef, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.add(d), nil
}

func (t *FakeTracker) Update(_ context.Context, ref wire.ItemRef, p wire.ItemPatch) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil {
		return err
	}
	at := t.touch(i)
	if p.Title != nil {
		t.log(*i, provider.ItemChange{Kind: "field", Name: "Title", From: i.Title, To: *p.Title}, at)
	}
	set := func(to, from *string) {
		if from != nil {
			*to = *from
		}
	}
	set(&i.Title, p.Title)
	set(&i.StatusOptionID, p.Status)
	set(&i.ParentID, p.Parent)
	set(&i.Body, p.BodyMarkdown)
	for k, v := range map[string]*string{provider.FieldPriority: p.Priority, provider.FieldStart: p.StartDate, provider.FieldDue: p.DueDate, provider.FieldEstimate: p.Estimate} {
		switch {
		case v == nil:
		case *v == "":
			delete(i.Fields, k)
		default:
			i.Fields[k] = *v
		}
	}
	if p.Assignees != nil {
		i.Assignees = slices.Clone(p.Assignees)
	}
	if p.Labels != nil {
		i.Labels = slices.Clone(p.Labels)
	}
	return nil
}

// SetBlock keeps the block between two marker lines at the end of the body.
func (t *FakeTracker) SetBlock(_ context.Context, ref wire.ItemRef, markdown string) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil {
		return false, err
	}
	text, _, _ := strings.Cut(i.Body, fakeBlockStart)
	body := text + fakeBlockStart + markdown
	if body == i.Body {
		return false, nil
	}
	i.Body = body
	return true, nil
}

const fakeBlockStart = "\n\nOverSire block\n"

func (t *FakeTracker) Comment(_ context.Context, ref wire.ItemRef, markdown string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil {
		return err
	}
	c := provider.Comment{ID: t.newID("c"), Author: fakePerson.ID, CreatedAt: t.touch(i), URL: i.URL, Body: markdown}
	t.comments[i.ID] = append(t.comments[i.ID], c)
	i.CommentCount, i.LastComment = len(t.comments[i.ID]), &c
	return nil
}

func (t *FakeTracker) Timeline(_ context.Context, ref wire.ItemRef, _ []provider.StatusOption, _ string) ([]provider.ActivityEntry, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.history[ref.ID]), nil
}

func (t *FakeTracker) SearchItems(_ context.Context, query string, _ []wire.ProjectRef, limit int) ([]provider.Item, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []provider.Item
	for _, i := range t.newest() {
		if query != "" && len(out) < limit && strings.Contains(strings.ToLower(i.Title), strings.ToLower(query)) {
			out = append(out, i)
		}
	}
	return out, nil
}

func (t *FakeTracker) ItemByKey(_ context.Context, key string) (wire.ItemRef, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, i := range t.items {
		if strings.EqualFold(i.Key, key) {
			return i.Ref(t.project.Ref), nil
		}
	}
	return wire.ItemRef{}, notFound()
}

func (t *FakeTracker) Intake(_ context.Context, _ wire.ProjectRef, statuses ...provider.IntakeStatus) ([]provider.IntakeItem, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(statuses) == 0 {
		statuses = []provider.IntakeStatus{provider.IntakePending}
	}
	var out []provider.IntakeItem
	for _, i := range t.intake {
		if slices.Contains(statuses, i.Status) {
			out = append(out, i)
		}
	}
	return out, nil
}

func (t *FakeTracker) IntakeDetail(_ context.Context, _ wire.ProjectRef, i provider.IntakeItem) (provider.IntakeDetail, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	d, ok := t.drafts[i.WorkItemID]
	if !ok {
		return provider.IntakeDetail{}, notFound()
	}
	return provider.IntakeDetail{Body: d.BodyMarkdown, Labels: append([]string{}, d.Labels...)}, nil
}

func (t *FakeTracker) IntakeDetails(ctx context.Context, p wire.ProjectRef) (map[string]provider.IntakeDetail, error) {
	pending, err := t.Intake(ctx, p)
	out := map[string]provider.IntakeDetail{}
	for _, i := range pending {
		if out[i.WorkItemID], err = t.IntakeDetail(ctx, p, i); err != nil {
			break
		}
	}
	return out, err
}

// IntakeNumbers takes the number from the id of the work item: w3 has FAKE-3.
func (t *FakeTracker) IntakeNumbers(context.Context, wire.ProjectRef) (map[string]int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]int{}
	for _, i := range t.intake {
		out[i.WorkItemID], _ = strconv.Atoi(i.WorkItemID[1:])
	}
	return out, nil
}

func (t *FakeTracker) IntakeURL(wire.ProjectRef) string { return t.project.URL + "/intake" }

// Triage changes the status. accept also makes the item, delete removes the entry.
func (t *FakeTracker) Triage(_ context.Context, _ wire.ProjectRef, item provider.IntakeItem, a provider.IntakeAction) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := slices.IndexFunc(t.intake, func(i provider.IntakeItem) bool { return i.ID == item.ID })
	if n < 0 {
		return notFound()
	}
	entry := &t.intake[n]
	switch a.Kind {
	case "delete":
		delete(t.drafts, entry.WorkItemID)
		t.intake = slices.Delete(t.intake, n, n+1)
	case "accept":
		entry.Status = provider.IntakeAccepted
		t.add(t.drafts[entry.WorkItemID])
	case "decline":
		entry.Status = provider.IntakeDeclined
	case "snooze":
		entry.Status, entry.SnoozedUntil = provider.IntakeSnoozed, a.Until
	case "duplicate":
		entry.Status = provider.IntakeDuplicate
	case "pending":
		entry.Status = provider.IntakePending
	default:
		return provider.Vendor("400", fmt.Sprintf("The fake has no intake action %q.", a.Kind))
	}
	return nil
}

func (t *FakeTracker) CreateIntake(_ context.Context, _ wire.ProjectRef, d provider.ItemDraft) (wire.ItemRef, provider.IntakeItem, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := t.newID("w")
	key := "FAKE-" + id[1:]
	ref := wire.ItemRef{Project: t.project.Ref, ID: id, Key: key, URL: "https://tracker.fake/" + key}
	entry := provider.IntakeItem{ID: t.newID("in"), WorkItemID: id, Name: d.Title, Priority: d.Priority, CreatedAt: t.tick(), Author: fakePerson.ID, Status: provider.IntakePending}
	t.intake, t.drafts[id] = append(t.intake, entry), d
	return ref, entry, nil
}

func (t *FakeTracker) AssignMe(_ context.Context, ref wire.ItemRef) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil || slices.Contains(i.Assignees, fakePerson.ID) {
		return err
	}
	t.touch(i)
	i.Assignees = append(slices.Clone(i.Assignees), fakePerson.ID)
	return nil
}

func (t *FakeTracker) Attach(_ context.Context, ref wire.ItemRef, f provider.Upload) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := t.newID("a")
	t.attachments[ref.ID] = append(t.attachments[ref.ID], provider.Attachment{ID: id, Name: f.Name, Size: len(f.Data), MimeType: f.MimeType, CreatedAt: t.tick()})
	return id, nil
}

func (t *FakeTracker) Attachments(_ context.Context, ref wire.ItemRef) ([]provider.Attachment, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.attachments[ref.ID]), nil
}

func (t *FakeTracker) AttachmentURL(_ context.Context, _ wire.ItemRef, a provider.Attachment) (string, error) {
	return "https://tracker.fake/files/" + a.ID, nil
}

func (t *FakeTracker) Labels(context.Context, wire.ProjectRef) ([]provider.StatusOption, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]provider.StatusOption{}, t.labels...), nil
}

func (t *FakeTracker) ItemLabelIDs(ctx context.Context, ref wire.ItemRef) ([]string, error) {
	i, err := t.Item(ctx, ref)
	return i.Labels, err
}

func (t *FakeTracker) CreateLabel(_ context.Context, _ wire.ProjectRef, name, color string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := t.newID("l")
	t.labels = append(t.labels, provider.StatusOption{ID: id, Name: name, Color: color})
	return id, nil
}

func (t *FakeTracker) Links(_ context.Context, ref wire.ItemRef) ([]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.links[ref.ID]), nil
}

func (t *FakeTracker) AddLink(_ context.Context, ref wire.ItemRef, url, _ string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.links[ref.ID] = append(t.links[ref.ID], url)
	return nil
}

func (t *FakeTracker) Relations(_ context.Context, ref wire.ItemRef) ([]wire.ItemRelation, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.relations[ref.ID]), nil
}

// Relate also writes the other side of each relation.
func (t *FakeTracker) Relate(_ context.Context, ref wire.ItemRef, p wire.RelationPatch) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	back := func(k wire.RelationKind) wire.RelationKind {
		switch k {
		case wire.RelBlockedBy:
			return wire.RelBlocks
		case wire.RelBlocks:
			return wire.RelBlockedBy
		}
		return k
	}
	drop := func(of string, kind wire.RelationKind, id string) {
		t.relations[of] = slices.DeleteFunc(t.relations[of], func(x wire.ItemRelation) bool { return x.Kind == kind && x.Item.ID == id })
	}
	for _, r := range p.Add {
		t.relations[ref.ID] = append(t.relations[ref.ID], r)
		t.relations[r.Item.ID] = append(t.relations[r.Item.ID], wire.ItemRelation{Kind: back(r.Kind), Item: ref})
	}
	for _, r := range p.Remove {
		drop(ref.ID, r.Kind, r.Item.ID)
		drop(r.Item.ID, back(r.Kind), ref.ID)
	}
	return nil
}

func (t *FakeTracker) Epics(context.Context, wire.ProjectRef) ([]provider.Epic, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.epics), nil
}

func (t *FakeTracker) CreateEpic(_ context.Context, p wire.ProjectRef, d provider.EpicDraft) (provider.Epic, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := t.newID("e")
	state := d.State
	if state == "" {
		state = provider.EpicPlanned
	}
	e := provider.Epic{
		ID: id, Title: d.Title, Goal: d.Goal, Lead: d.Lead, State: state, NativeState: string(state), StartDate: d.StartDate,
		TargetDate: d.TargetDate, URL: t.project.URL + "/epics/" + id, Project: p, CreatedAt: t.tick(),
	}
	t.epics = append(t.epics, e)
	return e, nil
}

// epic gives the stored epic. The caller holds mu.
func (t *FakeTracker) epic(id string) (*provider.Epic, error) {
	n := slices.IndexFunc(t.epics, func(e provider.Epic) bool { return e.ID == id })
	if n < 0 {
		return nil, notFound()
	}
	return &t.epics[n], nil
}

func (t *FakeTracker) UpdateEpic(_ context.Context, epic provider.Epic, p provider.EpicPatch) (provider.Epic, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.epic(epic.ID)
	if err != nil {
		return provider.Epic{}, err
	}
	if p.Title != nil {
		e.Title = *p.Title
	}
	if p.Goal != nil {
		e.Goal = *p.Goal
	}
	if p.Lead != nil {
		e.Lead = *p.Lead
	}
	if p.State != nil {
		e.State, e.NativeState = *p.State, string(*p.State)
	}
	if p.StartDate != nil {
		e.StartDate = *p.StartDate
	}
	if p.TargetDate != nil {
		e.TargetDate = *p.TargetDate
	}
	e.UpdatedAt = t.tick()
	return *e, nil
}

func (t *FakeTracker) SetEpic(_ context.Context, ref wire.ItemRef, epicID string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil {
		return err
	}
	if epicID != "" {
		if _, err := t.epic(epicID); err != nil {
			return err
		}
	}
	i.EpicID = epicID
	t.touch(i)
	return nil
}

func (t *FakeTracker) PostEpicUpdate(_ context.Context, epic provider.Epic, h provider.EpicHealth, _ string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.epic(epic.ID)
	if err == nil && h != "" {
		e.Health = h
	}
	return err
}

func (t *FakeTracker) Settings(context.Context, wire.ProjectRef) (provider.ProjectSettings, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return provider.ProjectSettings{
		Name: t.name, Key: t.project.Identifier, Description: t.about,
		Statuses: slices.Clone(fakeStatuses), Labels: append([]provider.StatusOption{}, t.labels...), Priorities: []string{"urgent", "high", "none"},
		Members:  []provider.ProjectMember{{Person: fakePerson, Role: "admin"}},
		Features: map[string]bool{"intake": true, "pages": false}, ReadOnlyFeatures: []string{"intake"},
	}, nil
}

func (t *FakeTracker) EditableSettings() []provider.SettingsField {
	return []provider.SettingsField{"name", "description"}
}

func (t *FakeTracker) UpdateSettings(_ context.Context, _ wire.ProjectRef, p provider.SettingsPatch) error {
	if p.Lead != nil || p.DefaultAssignee != nil || p.Visibility != nil || p.Logo != nil || p.Features != nil || p.NewLabels != nil {
		return provider.Unsupported(provider.CapProjectSettingsEdit)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.Name != nil {
		t.name = *p.Name
	}
	if p.Description != nil {
		t.about = *p.Description
	}
	return nil
}
