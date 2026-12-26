package adaptertest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// FakeTracker is an in-memory tracker with one project "FAKE" and two items. FAKE-1 is done.
type FakeTracker struct {
	fake
	project     source.Project
	items       []source.Item
	comments    map[string][]source.Comment
	history     map[string][]source.ActivityEntry
	intake      []source.IntakeItem
	drafts      map[string]source.ItemDraft // of the intake items, by work item id
	attachments map[string][]source.Attachment
	links       map[string][]string
	labels      []source.StatusOption
	relations   map[string][]source.ItemRelation
	epics       []source.Epic
	name, about string
	next        int
}

func NewFakeTracker() *FakeTracker {
	account := vendors.AccountID{Provider: "fake-tracker", ID: "fake"}
	t := &FakeTracker{
		fake: fake{account: account, Caps: []vendors.Capability{source.CapDates, source.CapEstimate, source.CapPriority, source.CapSubItems}},
		project: source.Project{
			Ref: vendors.ProjectRef{Account: account, ID: "p1", Key: "FAKE"}, Identifier: "FAKE", Title: "Fake project", URL: "https://tracker.fake/FAKE",
		},
		comments: map[string][]source.Comment{}, history: map[string][]source.ActivityEntry{},
		drafts: map[string]source.ItemDraft{}, attachments: map[string][]source.Attachment{},
		links: map[string][]string{}, relations: map[string][]source.ItemRelation{}, name: "Fake project",
	}
	t.add(source.ItemDraft{Title: "Ship the fake", Status: "done"})
	t.add(source.ItemDraft{Title: "Add the fake"})
	return t
}

var fakeStatuses = []source.StatusOption{ //nolint:gochecknoglobals // a fixed table that no code changes
	{ID: "todo", Name: "Todo", Color: "#9CA3AF", Group: "unstarted"},
	{ID: "doing", Name: "In Progress", Color: "#3B82F6", Group: "started"},
	{ID: "done", Name: "Done", Color: "#22C55E", Group: "completed"},
}

func (t *FakeTracker) newID(kind string) string {
	t.next++
	return kind + strconv.Itoa(t.next)
}

// add makes an item. The caller holds mu, or is the constructor.
func (t *FakeTracker) add(d source.ItemDraft) vendors.ItemRef {
	id := t.newID("i")
	key := "FAKE-" + id[1:]
	at := t.tick()
	i := source.Item{
		ID: id, Key: key, Title: d.Title, URL: "https://tracker.fake/" + key, StatusOptionID: d.Status, Body: d.BodyMarkdown,
		ParentID: d.Parent, Fields: map[string]string{}, Assignees: []string{}, Labels: append([]string{}, d.Labels...),
		Author: fakePerson.ID, CreatedAt: at, UpdatedAt: at, ActivityAt: at,
	}
	if i.StatusOptionID == "" {
		i.StatusOptionID = "todo"
	}
	for k, v := range map[string]string{source.FieldPriority: d.Priority, source.FieldStart: d.StartDate, source.FieldDue: d.DueDate, source.FieldEstimate: d.Estimate} {
		if v != "" {
			i.Fields[k] = v
		}
	}
	t.items = append(t.items, i)
	t.log(i, source.ItemChange{Kind: "added"}, at)
	return i.Ref(t.project.Ref)
}

func (t *FakeTracker) log(i source.Item, c source.ItemChange, at time.Time) {
	t.history[i.ID] = append(t.history[i.ID], source.NewActivityEntry("", i.ID, c, fakePerson.ID, i.URL, at))
}

// item gives the stored item. The caller holds mu.
func (t *FakeTracker) item(id string) (*source.Item, error) {
	n := slices.IndexFunc(t.items, func(i source.Item) bool { return i.ID == id })
	if n < 0 {
		return nil, notFound()
	}
	return &t.items[n], nil
}

func (t *FakeTracker) touch(i *source.Item) time.Time {
	at := t.tick()
	i.UpdatedAt, i.ActivityAt, i.UpdatedBy = at, at, fakePerson.ID
	return at
}

// newest gives the items, newest activity first. The caller holds mu.
func (t *FakeTracker) newest() []source.Item {
	out := slices.Clone(t.items)
	slices.SortFunc(out, func(a, b source.Item) int { return b.ActivityAt.Compare(a.ActivityAt) })
	return out
}

func (t *FakeTracker) Projects(context.Context) ([]source.Project, error) {
	return []source.Project{t.project}, nil
}

func (t *FakeTracker) Statuses(context.Context, vendors.ProjectRef) ([]source.StatusOption, error) {
	return slices.Clone(fakeStatuses), nil
}

func (t *FakeTracker) Members(context.Context) ([]vendors.PersonDetail, error) {
	return []vendors.PersonDetail{{ID: fakePerson.ID, Name: fakePerson.Name, Login: fakePerson.Login}}, nil
}

func (t *FakeTracker) Items(_ context.Context, _ vendors.ProjectRef, since time.Time, limit int) ([]source.Item, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []source.Item
	for _, i := range t.newest() {
		if i.StatusOptionID != "done" || len(out) < limit && !i.ActivityAt.Before(since) {
			out = append(out, i)
		}
	}
	return out, nil
}

func (t *FakeTracker) Index(context.Context, vendors.ProjectRef) ([]source.ItemStub, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []source.ItemStub
	for _, i := range t.items {
		out = append(out, source.ItemStub{ID: i.ID, Key: i.Key, ParentID: i.ParentID, StateID: i.StatusOptionID, ActivityAt: i.ActivityAt, EpicID: i.EpicID})
	}
	return out, nil
}

func (t *FakeTracker) Item(_ context.Context, ref vendors.ItemRef) (source.Item, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil {
		return source.Item{}, err
	}
	return *i, nil
}

func (t *FakeTracker) Comments(_ context.Context, ref vendors.ItemRef) ([]source.Comment, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.comments[ref.ID]), nil
}

func (t *FakeTracker) Create(_ context.Context, _ vendors.ProjectRef, d source.ItemDraft) (vendors.ItemRef, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.add(d), nil
}

func (t *FakeTracker) Update(_ context.Context, ref vendors.ItemRef, p source.ItemPatch) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil {
		return err
	}
	at := t.touch(i)
	if p.Title != nil {
		t.log(*i, source.ItemChange{Kind: "field", Name: "Title", From: i.Title, To: *p.Title}, at)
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
	for k, v := range map[string]*string{source.FieldPriority: p.Priority, source.FieldStart: p.StartDate, source.FieldDue: p.DueDate, source.FieldEstimate: p.Estimate} {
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
func (t *FakeTracker) SetBlock(_ context.Context, ref vendors.ItemRef, markdown string) (bool, error) {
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

func (t *FakeTracker) Comment(_ context.Context, ref vendors.ItemRef, markdown string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, err := t.item(ref.ID)
	if err != nil {
		return err
	}
	c := source.Comment{ID: t.newID("c"), Author: fakePerson.ID, CreatedAt: t.touch(i), URL: i.URL, Body: markdown}
	t.comments[i.ID] = append(t.comments[i.ID], c)
	i.CommentCount, i.LastComment = len(t.comments[i.ID]), &c
	return nil
}

func (t *FakeTracker) Timeline(_ context.Context, ref vendors.ItemRef, _ []source.StatusOption, _ string) ([]source.ActivityEntry, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.history[ref.ID]), nil
}

func (t *FakeTracker) SearchItems(_ context.Context, query string, _ []vendors.ProjectRef, limit int) ([]source.Item, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []source.Item
	for _, i := range t.newest() {
		if query != "" && len(out) < limit && strings.Contains(strings.ToLower(i.Title), strings.ToLower(query)) {
			out = append(out, i)
		}
	}
	return out, nil
}

func (t *FakeTracker) ItemByKey(_ context.Context, key string) (vendors.ItemRef, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, i := range t.items {
		if strings.EqualFold(i.Key, key) {
			return i.Ref(t.project.Ref), nil
		}
	}
	return vendors.ItemRef{}, notFound()
}

func (t *FakeTracker) Intake(_ context.Context, _ vendors.ProjectRef, statuses ...source.IntakeStatus) ([]source.IntakeItem, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(statuses) == 0 {
		statuses = []source.IntakeStatus{source.IntakePending}
	}
	var out []source.IntakeItem
	for _, i := range t.intake {
		if slices.Contains(statuses, i.Status) {
			out = append(out, i)
		}
	}
	return out, nil
}

func (t *FakeTracker) IntakeDetail(_ context.Context, _ vendors.ProjectRef, i source.IntakeItem) (source.IntakeDetail, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	d, ok := t.drafts[i.WorkItemID]
	if !ok {
		return source.IntakeDetail{}, notFound()
	}
	return source.IntakeDetail{Body: d.BodyMarkdown, Labels: append([]string{}, d.Labels...)}, nil
}

func (t *FakeTracker) IntakeDetails(ctx context.Context, p vendors.ProjectRef) (map[string]source.IntakeDetail, error) {
	pending, err := t.Intake(ctx, p)
	out := map[string]source.IntakeDetail{}
	for _, i := range pending {
		if out[i.WorkItemID], err = t.IntakeDetail(ctx, p, i); err != nil {
			break
		}
	}
	return out, err
}

// IntakeNumbers takes the number from the id of the work item: w3 has FAKE-3.
func (t *FakeTracker) IntakeNumbers(context.Context, vendors.ProjectRef) (map[string]int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]int{}
	for _, i := range t.intake {
		out[i.WorkItemID], _ = strconv.Atoi(i.WorkItemID[1:])
	}
	return out, nil
}

func (t *FakeTracker) IntakeURL(vendors.ProjectRef) string { return t.project.URL + "/intake" }

// Triage changes the status. accept also makes the item, delete removes the entry.
func (t *FakeTracker) Triage(_ context.Context, _ vendors.ProjectRef, item source.IntakeItem, a source.IntakeAction) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := slices.IndexFunc(t.intake, func(i source.IntakeItem) bool { return i.ID == item.ID })
	if n < 0 {
		return notFound()
	}
	entry := &t.intake[n]
	switch a.Kind {
	case "delete":
		delete(t.drafts, entry.WorkItemID)
		t.intake = slices.Delete(t.intake, n, n+1)
	case "accept":
		entry.Status = source.IntakeAccepted
		t.add(t.drafts[entry.WorkItemID])
	case "decline":
		entry.Status = source.IntakeDeclined
	case "snooze":
		entry.Status, entry.SnoozedUntil = source.IntakeSnoozed, a.Until
	case "duplicate":
		entry.Status = source.IntakeDuplicate
	case "pending":
		entry.Status = source.IntakePending
	default:
		return vendors.Vendor("400", fmt.Sprintf("The fake has no intake action %q.", a.Kind))
	}
	return nil
}

func (t *FakeTracker) CreateIntake(_ context.Context, _ vendors.ProjectRef, d source.ItemDraft) (vendors.ItemRef, source.IntakeItem, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := t.newID("w")
	key := "FAKE-" + id[1:]
	ref := vendors.ItemRef{Project: t.project.Ref, ID: id, Key: key, URL: "https://tracker.fake/" + key}
	entry := source.IntakeItem{ID: t.newID("in"), WorkItemID: id, Name: d.Title, Priority: d.Priority, CreatedAt: t.tick(), Author: fakePerson.ID, Status: source.IntakePending}
	t.intake, t.drafts[id] = append(t.intake, entry), d
	return ref, entry, nil
}

func (t *FakeTracker) AssignMe(_ context.Context, ref vendors.ItemRef) error {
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

func (t *FakeTracker) Attach(_ context.Context, ref vendors.ItemRef, f source.Upload) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := t.newID("a")
	t.attachments[ref.ID] = append(t.attachments[ref.ID], source.Attachment{ID: id, Name: f.Name, Size: len(f.Data), MimeType: f.MimeType, CreatedAt: t.tick()})
	return id, nil
}

func (t *FakeTracker) Attachments(_ context.Context, ref vendors.ItemRef) ([]source.Attachment, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.attachments[ref.ID]), nil
}

func (t *FakeTracker) AttachmentURL(_ context.Context, _ vendors.ItemRef, a source.Attachment) (string, error) {
	return "https://tracker.fake/files/" + a.ID, nil
}

func (t *FakeTracker) Labels(context.Context, vendors.ProjectRef) ([]source.StatusOption, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]source.StatusOption{}, t.labels...), nil
}

func (t *FakeTracker) ItemLabelIDs(ctx context.Context, ref vendors.ItemRef) ([]string, error) {
	i, err := t.Item(ctx, ref)
	return i.Labels, err
}

func (t *FakeTracker) CreateLabel(_ context.Context, _ vendors.ProjectRef, name, color string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := t.newID("l")
	t.labels = append(t.labels, source.StatusOption{ID: id, Name: name, Color: color})
	return id, nil
}

func (t *FakeTracker) Links(_ context.Context, ref vendors.ItemRef) ([]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.links[ref.ID]), nil
}

func (t *FakeTracker) AddLink(_ context.Context, ref vendors.ItemRef, url, _ string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.links[ref.ID] = append(t.links[ref.ID], url)
	return nil
}

func (t *FakeTracker) Relations(_ context.Context, ref vendors.ItemRef) ([]source.ItemRelation, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.relations[ref.ID]), nil
}

// Relate also writes the other side of each relation.
func (t *FakeTracker) Relate(_ context.Context, ref vendors.ItemRef, p source.RelationPatch) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	back := func(k source.RelationKind) source.RelationKind {
		switch k {
		case source.RelBlockedBy:
			return source.RelBlocks
		case source.RelBlocks:
			return source.RelBlockedBy
		}
		return k
	}
	drop := func(of string, kind source.RelationKind, id string) {
		t.relations[of] = slices.DeleteFunc(t.relations[of], func(x source.ItemRelation) bool { return x.Kind == kind && x.Item.ID == id })
	}
	for _, r := range p.Add {
		t.relations[ref.ID] = append(t.relations[ref.ID], r)
		t.relations[r.Item.ID] = append(t.relations[r.Item.ID], source.ItemRelation{Kind: back(r.Kind), Item: ref})
	}
	for _, r := range p.Remove {
		drop(ref.ID, r.Kind, r.Item.ID)
		drop(r.Item.ID, back(r.Kind), ref.ID)
	}
	return nil
}

func (t *FakeTracker) Epics(context.Context, vendors.ProjectRef) ([]source.Epic, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.epics), nil
}

func (t *FakeTracker) CreateEpic(_ context.Context, p vendors.ProjectRef, d source.EpicDraft) (source.Epic, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := t.newID("e")
	state := d.State
	if state == "" {
		state = source.EpicPlanned
	}
	e := source.Epic{
		ID: id, Title: d.Title, Goal: d.Goal, Lead: d.Lead, State: state, NativeState: string(state), StartDate: d.StartDate,
		TargetDate: d.TargetDate, URL: t.project.URL + "/epics/" + id, Project: p, CreatedAt: t.tick(),
	}
	t.epics = append(t.epics, e)
	return e, nil
}

// epic gives the stored epic. The caller holds mu.
func (t *FakeTracker) epic(id string) (*source.Epic, error) {
	n := slices.IndexFunc(t.epics, func(e source.Epic) bool { return e.ID == id })
	if n < 0 {
		return nil, notFound()
	}
	return &t.epics[n], nil
}

func (t *FakeTracker) UpdateEpic(_ context.Context, epic source.Epic, p source.EpicPatch) (source.Epic, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.epic(epic.ID)
	if err != nil {
		return source.Epic{}, err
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

func (t *FakeTracker) SetEpic(_ context.Context, ref vendors.ItemRef, epicID string) error {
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

func (t *FakeTracker) PostEpicUpdate(_ context.Context, epic source.Epic, h source.EpicHealth, _ string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.epic(epic.ID)
	if err == nil && h != "" {
		e.Health = h
	}
	return err
}

func (t *FakeTracker) Settings(context.Context, vendors.ProjectRef) (source.ProjectSettings, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return source.ProjectSettings{
		Name: t.name, Key: t.project.Identifier, Description: t.about,
		Statuses: slices.Clone(fakeStatuses), Labels: append([]source.StatusOption{}, t.labels...), Priorities: []string{"urgent", "high", "none"},
		Members:  []source.ProjectMember{{Person: fakePerson, Role: "admin"}},
		Features: map[string]bool{"intake": true, "pages": false}, ReadOnlyFeatures: []string{"intake"},
	}, nil
}

func (t *FakeTracker) EditableSettings() []source.SettingsField {
	return []source.SettingsField{"name", "description"}
}

func (t *FakeTracker) UpdateSettings(_ context.Context, _ vendors.ProjectRef, p source.SettingsPatch) error {
	if p.Lead != nil || p.DefaultAssignee != nil || p.Visibility != nil || p.Logo != nil || p.Features != nil || p.NewLabels != nil {
		return vendors.Unsupported(source.CapProjectSettingsEdit)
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
