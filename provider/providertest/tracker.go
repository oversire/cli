package providertest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// report adds the checks of a tracker to the report of a suite.
type report struct{ adaptertest.Report }

func (r *report) items(list ...provider.Item) {
	for _, i := range list {
		r.Expect(i.Fields != nil && i.Assignees != nil && i.Labels != nil, "item %s has a null list or map", i.Key)
	}
}

func find(list []provider.Item, id string) (provider.Item, bool) {
	n := slices.IndexFunc(list, func(i provider.Item) bool { return i.ID == id })
	if n < 0 {
		return provider.Item{}, false
	}
	return list[n], true
}

func unique[T any](list []T, id func(T) string) bool {
	seen := map[string]bool{}
	for _, v := range list {
		seen[id(v)] = true
	}
	return len(seen) == len(list)
}

func openProject(ctx context.Context, r *report, t provider.Tracker) (wire.ProjectRef, bool) {
	projects, err := t.Projects(ctx)
	if !r.Step("projects", err) {
		return wire.ProjectRef{}, false
	}
	n := slices.IndexFunc(projects, func(p provider.Project) bool { return !p.Closed })
	r.Expect(n >= 0, "no open project")
	if n < 0 {
		return wire.ProjectRef{}, false
	}
	return projects[n].Ref, true
}

// TrackerReads checks the reads of the first open project. It writes nothing.
func TrackerReads(ctx context.Context, t provider.Tracker) error {
	r := &report{}
	r.Add(provider.CheckFlags(t))
	p, ok := openProject(ctx, r, t)
	if !ok {
		return r.Err()
	}
	done := map[string]bool{}
	statuses, err := t.Statuses(ctx, p)
	if r.Step("statuses", err) {
		for _, s := range statuses {
			done[s.ID] = s.Category() == provider.StatusDone
		}
		closed := 0
		for _, v := range done {
			if v {
				closed++
			}
		}
		r.Expect(closed > 0 && closed < len(done), "the statuses have no done and open split")
	}
	if m, ok := t.(provider.MemberLister); ok {
		people, err := m.Members(ctx)
		if r.Step("members", err) {
			r.Expect(!slices.ContainsFunc(people, func(p wire.PersonDetail) bool { return p.ID == "" }), "a member has no id")
		}
	}
	list, err := t.Items(ctx, p, time.Time{}, 50)
	if r.Step("items", err) {
		r.items(list...)
		r.Expect(slices.IsSortedFunc(list, func(a, b provider.Item) int { return b.ActivityAt.Compare(a.ActivityAt) }), "items are not newest first")
		r.Expect(unique(list, func(i provider.Item) string { return i.ID }), "items gives one id more than one time")
	}
	one, err := t.Items(ctx, p, time.Time{}, 1)
	if r.Step("items with limit 1", err) {
		// Open items can go over the limit.
		n := 0
		for _, i := range one {
			if done[i.StatusOptionID] {
				n++
			}
		}
		r.Expect(n <= 1, "items gave %d closed items for limit 1", n)
	}
	stubs, err := t.Index(ctx, p)
	if r.Step("index", err) {
		r.Expect(unique(stubs, func(s provider.ItemStub) string { return s.ID }), "index gives one id more than one time")
	}
	if len(list) == 0 {
		return r.Err()
	}
	ref := list[0].Ref(p)
	got, err := t.Item(ctx, ref)
	if r.Step("item", err) {
		r.items(got)
		r.Expect(got.Title == list[0].Title && got.Key == list[0].Key, "item gave %s %q", got.Key, got.Title)
	}
	comments, err := t.Comments(ctx, ref)
	if r.Step("comments", err) {
		r.Expect(slices.IsSortedFunc(comments, func(a, b provider.Comment) int { return a.CreatedAt.Compare(b.CreatedAt) }), "comments are not oldest first")
	}
	return r.Err()
}

const itemTitle = "Conformance item"

// Tracker runs TrackerReads, then the writes and each optional part. It writes items into the first open project.
func Tracker(ctx context.Context, t provider.Tracker) error {
	r := &report{}
	if err := TrackerReads(ctx, t); err != nil {
		r.Add(err)
	}
	p, ok := openProject(ctx, r, t)
	if !ok {
		return r.Err()
	}
	ref, err := t.Create(ctx, p, provider.ItemDraft{Title: itemTitle, BodyMarkdown: "Made by the conformance suite."})
	if !r.Step("create", err) {
		return r.Err()
	}
	list, err := t.Items(ctx, p, time.Time{}, 50)
	if r.Step("items after create", err) {
		_, ok := find(list, ref.ID)
		r.Expect(ok, "items does not list the new item")
	}
	if s, ok := t.(provider.ItemSearcher); ok {
		hits, err := s.SearchItems(ctx, itemTitle, []wire.ProjectRef{p}, 10)
		if r.Step("search", err) {
			r.items(hits...)
			r.Expect(len(hits) <= 10, "search gave %d items for limit 10", len(hits))
			_, ok := find(hits, ref.ID)
			r.Expect(ok, "search for %q does not find %s", itemTitle, ref.Key)
		}
		none, err := s.SearchItems(ctx, "", nil, 10)
		if r.Step("search with no query", err) {
			r.Expect(len(none) == 0, "an empty query gave %d items", len(none))
		}
	}
	created, err := t.Item(ctx, ref)
	if r.Step("item after create", err) {
		r.Expect(created.Title == itemTitle && created.Key == ref.Key, "item gave %s %q", created.Key, created.Title)
	}
	if k, ok := t.(provider.ItemKeyResolver); ok {
		found, err := k.ItemByKey(ctx, ref.Key)
		if r.Step("item by key", err) {
			r.Expect(found.ID == ref.ID && found.Project.ID == p.ID, "item by key gave %v", found)
		}
		prefix := ref.Key[:max(strings.LastIndex(ref.Key, "-"), 0)]
		_, err = k.ItemByKey(ctx, prefix+"-999999")
		r.Expect(errors.Is(err, provider.ErrNotFound), "item by an unknown key gave %v", err)
	}

	title := itemTitle + " 2"
	r.Step("update", t.Update(ctx, ref, wire.ItemPatch{Title: &title}))
	updated, err := t.Item(ctx, ref)
	if r.Step("item after update", err) {
		r.Expect(updated.Title == title, "update did not change the title")
		r.Expect(updated.Body == created.Body, "update of the title changed the body")
	}
	const comment = "Conformance comment"
	r.Step("comment", t.Comment(ctx, ref, comment))
	comments, err := t.Comments(ctx, ref)
	if r.Step("comments after comment", err) {
		r.Expect(slices.ContainsFunc(comments, func(c provider.Comment) bool { return strings.Contains(c.Body, comment) }),
			"comments does not list the new comment")
	}
	if provider.Has(t, provider.CapDates) {
		for _, due := range []string{"2026-12-01", ""} {
			r.Step("update the due date", t.Update(ctx, ref, wire.ItemPatch{DueDate: &due}))
			i, err := t.Item(ctx, ref)
			if r.Step("item after the due date", err) {
				r.Expect(i.Fields[provider.FieldDue] == due, "the due date is %q, not %q", i.Fields[provider.FieldDue], due)
			}
		}
	}
	if w, ok := t.(provider.BlockWriter); ok {
		for _, want := range []bool{true, false} {
			changed, err := w.SetBlock(ctx, ref, "- Session: done")
			r.Step("block", err)
			r.Expect(changed == want, "block changed %t, not %t", changed, want)
		}
	}
	r.timeline(ctx, t, ref)
	for _, err := range []error{Settings(ctx, t, p), Relations(ctx, t, ref), Epics(ctx, t, ref)} {
		if err != nil {
			r.Add(err)
		}
	}
	r.attachments(ctx, t, ref)
	r.intake(ctx, t, p)
	return r.Err()
}

func (r *report) timeline(ctx context.Context, t provider.Tracker, ref wire.ItemRef) {
	reader, ok := t.(provider.TimelineReader)
	if !ok {
		return
	}
	title := "Conformance timeline"
	r.Step("update the title for the timeline", t.Update(ctx, ref, wire.ItemPatch{Title: &title}))
	statuses, err := t.Statuses(ctx, ref.Project)
	r.Step("statuses", err)
	list, err := reader.Timeline(ctx, ref, statuses, "")
	if !r.Step("timeline", err) {
		return
	}
	r.Expect(slices.IsSortedFunc(list, func(a, b provider.ActivityEntry) int { return a.At.Compare(b.At) }), "the timeline is not oldest first")
	n := 0
	for _, e := range list {
		if e.Change.Kind == "field" && e.Change.Name == "Title" && e.Change.To == title {
			n++
		}
	}
	r.Expect(n == 1, "the timeline has %d entries for the new title, not 1", n)
}

// attachments uploads one small file when it can, then checks the list.
func (r *report) attachments(ctx context.Context, t provider.Tracker, ref wire.ItemRef) {
	var id string
	if up, ok := t.(provider.AttachmentUploader); ok {
		var err error
		id, err = up.Attach(ctx, ref, provider.Upload{Name: "conformance.txt", MimeType: "text/plain", Data: []byte("conformance")})
		if r.Step("attach", err) {
			r.Expect(id != "", "attach gave no id")
		}
	}
	reader, ok := t.(provider.AttachmentReader)
	if !ok {
		return
	}
	list, err := reader.Attachments(ctx, ref)
	if !r.Step("attachments", err) {
		return
	}
	r.Expect(unique(list, func(a provider.Attachment) string { return a.ID }), "attachments gives one id more than one time")
	r.Expect(slices.IsSortedFunc(list, func(a, b provider.Attachment) int { return a.CreatedAt.Compare(b.CreatedAt) }), "attachments are not oldest first")
	for _, a := range list {
		r.Expect(a.Name != "" && a.Size >= 0 && a.MimeType != "", "an attachment has no name, size or type")
	}
	r.Expect(id == "" || slices.ContainsFunc(list, func(a provider.Attachment) bool { return a.ID == id }), "attachments does not list the new file")
	if len(list) == 0 {
		return
	}
	link, err := reader.AttachmentURL(ctx, ref, list[0])
	if r.Step("attachment url", err) {
		r.Expect(strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "file://"), "the link of %s is %q", list[0].Name, link)
	}
}

// intake makes one intake item, reads it, then deletes it.
func (r *report) intake(ctx context.Context, t provider.Tracker, p wire.ProjectRef) {
	maker, ok := t.(provider.IntakeCreator)
	if !ok {
		return
	}
	ref, made, err := maker.CreateIntake(ctx, p, provider.ItemDraft{Title: "Conformance intake"})
	if !r.Step("create intake", err) {
		return
	}
	r.Expect(ref.Key != "", "create intake gave no key")
	r.Expect(made.WorkItemID == ref.ID, "the intake item names another work item")
	triager, ok := t.(provider.IntakeTriager)
	if !ok {
		return
	}
	list, err := triager.Intake(ctx, p)
	if r.Step("intake", err) {
		r.Expect(slices.ContainsFunc(list, func(i provider.IntakeItem) bool { return i.ID == made.ID }), "intake does not list the new item")
	}
	detail, err := triager.IntakeDetail(ctx, p, made)
	if r.Step("intake detail", err) {
		r.Expect(detail.Labels != nil, "the intake detail has a null list")
	}
	all, err := triager.IntakeDetails(ctx, p)
	if r.Step("intake details", err) {
		for id, d := range all {
			r.Expect(d.Labels != nil, "the intake detail of %s has a null list", id)
		}
	}
	r.Step("delete the intake item", triager.Triage(ctx, p, made, provider.IntakeAction{Kind: "delete"}))
}

// Relations adds a blockedBy relation from i to a new item, reads it from both sides, then removes it.
// Then the same with a duplicate relation, which both sides list as duplicate.
func Relations(ctx context.Context, t provider.Tracker, i wire.ItemRef) error {
	rm, ok := t.(provider.RelationManager)
	if !ok {
		return nil
	}
	r := &report{}
	has := func(of wire.ItemRef, kind wire.RelationKind, other string) bool {
		list, err := rm.Relations(ctx, of)
		r.Step("relations", err)
		return slices.ContainsFunc(list, func(x wire.ItemRelation) bool { return x.Item.ID == other && (kind == "" || x.Kind == kind) })
	}
	for _, c := range []struct {
		title      string
		kind, back wire.RelationKind
	}{
		{"Conformance blocker", wire.RelBlockedBy, wire.RelBlocks},
		{"Conformance duplicate", wire.RelDuplicate, wire.RelDuplicate},
	} {
		other, err := t.Create(ctx, i.Project, provider.ItemDraft{Title: c.title})
		if !r.Step("create "+c.title, err) {
			return r.Err()
		}
		rel := []wire.ItemRelation{{Kind: c.kind, Item: other}}
		r.Step("relate", rm.Relate(ctx, i, wire.RelationPatch{Add: rel}))
		r.Expect(has(i, c.kind, other.ID), "relations does not list the new %s", c.kind)
		r.Expect(has(other, c.back, i.ID), "the other item does not list %s %s", c.back, i.Key)
		r.Step("remove the relation", rm.Relate(ctx, i, wire.RelationPatch{Remove: rel}))
		r.Expect(!has(i, "", other.ID), "remove did not remove the %s", c.kind)
	}
	return r.Err()
}

// Epics makes or finds "Conformance epic", moves i into and out of it, then closes it.
func Epics(ctx context.Context, t provider.Tracker, i wire.ItemRef) error {
	et, ok := t.(provider.EpicTracker)
	if !ok {
		return nil
	}
	r := &report{}
	before, err := et.Epics(ctx, i.Project)
	if errors.Is(err, provider.ErrUnsupported) {
		return nil // the project has no epics
	}
	if !r.Step("epics", err) {
		return r.Err()
	}
	r.Expect(unique(before, func(e provider.Epic) string { return e.ID }), "epics gives one id more than one time")
	const name = "Conformance epic"
	var found provider.Epic
	if n := slices.IndexFunc(before, func(e provider.Epic) bool { return e.Title == name }); n >= 0 {
		found = before[n]
	} else if found, err = et.CreateEpic(ctx, i.Project, provider.EpicDraft{Title: name}); !r.Step("create epic", err) {
		return r.Err()
	}
	r.Expect(found.Title == name && found.URL != "", "the epic has the title %q and the url %q", found.Title, found.URL)
	state := provider.EpicActive
	active, err := et.UpdateEpic(ctx, found, provider.EpicPatch{State: &state})
	if !r.Step("update epic", err) {
		return r.Err()
	}
	r.Expect(active.State == provider.EpicActive, "update epic gave the state %s", active.State)
	epic := func() (provider.Epic, bool) {
		list, err := et.Epics(ctx, i.Project)
		r.Step("epics", err)
		n := slices.IndexFunc(list, func(e provider.Epic) bool { return e.ID == found.ID })
		if n < 0 {
			return provider.Epic{}, false
		}
		return list[n], true
	}
	if u, ok := t.(provider.EpicUpdater); ok {
		r.Step("post an epic update", u.PostEpicUpdate(ctx, active, "at_risk", "Conformance update"))
		// A vendor can give a health only when the epic has a target date.
		if e, ok := epic(); ok && !e.TargetDate.IsZero() {
			r.Expect(e.Health == "at_risk", "epics gave the health %q after the update", e.Health)
		}
	}
	for _, id := range []string{found.ID, ""} {
		r.Step("set epic", et.SetEpic(ctx, i, id))
		list, err := t.Items(ctx, i.Project, time.Time{}, 200)
		if r.Step("items after set epic", err) {
			got, ok := find(list, i.ID)
			r.Expect(ok && got.EpicID == id, "items shows the epic %q of %s, not %q", got.EpicID, i.Key, id)
		}
	}
	state = provider.EpicDone
	_, err = et.UpdateEpic(ctx, active, provider.EpicPatch{State: &state})
	r.Step("close the epic", err)
	e, ok := epic()
	r.Expect(ok && e.State.Closed(), "the epic is not closed")
	return r.Err()
}

// Settings reads the project settings. It sends only an empty patch and one field that the adapter cannot write.
func Settings(ctx context.Context, t provider.Tracker, p wire.ProjectRef) error {
	reader, ok := t.(provider.SettingsReader)
	if !ok {
		return nil
	}
	r := &report{}
	s, err := reader.Settings(ctx, p)
	if r.Step("settings", err) {
		r.Expect(s.Name != "", "settings gave no name")
		r.Expect(len(s.Statuses) > 0, "settings gave no statuses")
		r.Expect(s.Statuses != nil && s.Labels != nil && s.Priorities != nil && s.Members != nil && s.Features != nil && s.ReadOnlyFeatures != nil,
			"settings has a null list or map")
		for _, f := range s.ReadOnlyFeatures {
			_, ok := s.Features[f]
			r.Expect(ok, "the read-only feature %s is not in features", f)
		}
	}
	editor, ok := t.(provider.SettingsEditor)
	if !ok {
		return r.Err()
	}
	r.Step("update with an empty patch", editor.UpdateSettings(ctx, p, provider.SettingsPatch{}))
	x, none, private := "x", "", "private"
	for _, c := range []struct {
		field provider.SettingsField
		patch provider.SettingsPatch
	}{
		{"name", provider.SettingsPatch{Name: &x}},
		{"description", provider.SettingsPatch{Description: &x}},
		{"lead", provider.SettingsPatch{Lead: &none}},
		{"visibility", provider.SettingsPatch{Visibility: &private}},
		{"features", provider.SettingsPatch{Features: map[string]bool{}}},
		{"labels", provider.SettingsPatch{NewLabels: []provider.LabelDraft{}}},
	} {
		if !slices.Contains(editor.EditableSettings(), c.field) {
			r.Unsupported("update of "+string(c.field), editor.UpdateSettings(ctx, p, c.patch), provider.CapProjectSettingsEdit)
			break
		}
	}
	return r.Err()
}
