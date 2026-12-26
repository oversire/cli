package adaptertest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

func (r *Report) items(list ...source.Item) {
	for _, i := range list {
		r.Expect(i.Fields != nil && i.Assignees != nil && i.Labels != nil, "item %s has a null list or map", i.Key)
	}
}

func find(list []source.Item, id string) (source.Item, bool) {
	n := slices.IndexFunc(list, func(i source.Item) bool { return i.ID == id })
	if n < 0 {
		return source.Item{}, false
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

func openProject(ctx context.Context, r *Report, t source.Tracker) (vendors.ProjectRef, bool) {
	projects, err := t.Projects(ctx)
	if !r.Step("projects", err) {
		return vendors.ProjectRef{}, false
	}
	n := slices.IndexFunc(projects, func(p source.Project) bool { return !p.Closed })
	r.Expect(n >= 0, "no open project")
	if n < 0 {
		return vendors.ProjectRef{}, false
	}
	return projects[n].Ref, true
}

// flags refuses a flag that names a capability with an interface of a tracker.
func (r *Report) flags(t source.Tracker) {
	optional := source.Interfaces()
	for _, c := range t.Flags() {
		if _, ok := optional[c]; ok {
			r.Expect(false, "The provider %s names %s in Flags, but %s has an interface.", t.ID(), c, c)
			return
		}
	}
}

// TrackerReads checks the reads of the first open project. It writes nothing.
func TrackerReads(ctx context.Context, t source.Tracker) error {
	r := &Report{}
	r.flags(t)
	p, ok := openProject(ctx, r, t)
	if !ok {
		return r.Err()
	}
	done := r.statuses(ctx, t, p)
	r.members(ctx, t)
	list := r.lists(ctx, t, p, done)
	if len(list) > 0 {
		r.firstItem(ctx, t, list[0].Ref(p), list[0])
	}
	return r.Err()
}

// statuses gives for each status id of p if it is done.
func (r *Report) statuses(ctx context.Context, t source.Tracker, p vendors.ProjectRef) map[string]bool {
	done := map[string]bool{}
	statuses, err := t.Statuses(ctx, p)
	if r.Step("statuses", err) {
		for _, s := range statuses {
			done[s.ID] = s.Category() == source.StatusDone
		}
		closed := 0
		for _, v := range done {
			if v {
				closed++
			}
		}
		r.Expect(closed > 0 && closed < len(done), "the statuses have no done and open split")
	}
	return done
}

func (r *Report) members(ctx context.Context, t source.Tracker) {
	m, ok := t.(source.MemberLister)
	if !ok {
		return
	}
	people, err := m.Members(ctx)
	if r.Step("members", err) {
		r.Expect(!slices.ContainsFunc(people, func(p vendors.PersonDetail) bool { return p.ID == "" }), "a member has no id")
	}
}

// lists checks the item lists and the index of p. It gives the list of 50 items, also after an error.
func (r *Report) lists(ctx context.Context, t source.Tracker, p vendors.ProjectRef, done map[string]bool) []source.Item {
	list, err := t.Items(ctx, p, time.Time{}, 50)
	if r.Step("items", err) {
		r.items(list...)
		r.Expect(slices.IsSortedFunc(list, func(a, b source.Item) int { return b.ActivityAt.Compare(a.ActivityAt) }), "items are not newest first")
		r.Expect(unique(list, func(i source.Item) string { return i.ID }), "items gives one id more than one time")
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
		r.Expect(unique(stubs, func(s source.ItemStub) string { return s.ID }), "index gives one id more than one time")
	}
	return list
}

// firstItem checks the reads of one item. listed is the item as the list has it.
func (r *Report) firstItem(ctx context.Context, t source.Tracker, ref vendors.ItemRef, listed source.Item) {
	got, err := t.Item(ctx, ref)
	if r.Step("item", err) {
		r.items(got)
		r.Expect(got.Title == listed.Title && got.Key == listed.Key, "item gave %s %q", got.Key, got.Title)
	}
	comments, err := t.Comments(ctx, ref)
	if r.Step("comments", err) {
		r.Expect(slices.IsSortedFunc(comments, func(a, b source.Comment) int { return a.CreatedAt.Compare(b.CreatedAt) }), "comments are not oldest first")
	}
}

const itemTitle = "Conformance item"

// Tracker runs TrackerReads, then the writes and each optional part. It writes items into the first open project.
func Tracker(ctx context.Context, t source.Tracker) error {
	r := &Report{}
	if err := TrackerReads(ctx, t); err != nil {
		r.Add(err)
	}
	p, ok := openProject(ctx, r, t)
	if !ok {
		return r.Err()
	}
	ref, err := t.Create(ctx, p, source.ItemDraft{Title: itemTitle, BodyMarkdown: "Made by the conformance suite."})
	if !r.Step("create", err) {
		return r.Err()
	}
	list, err := t.Items(ctx, p, time.Time{}, 50)
	if r.Step("items after create", err) {
		_, ok := find(list, ref.ID)
		r.Expect(ok, "items does not list the new item")
	}
	r.search(ctx, t, ref)
	created, err := t.Item(ctx, ref)
	if r.Step("item after create", err) {
		r.Expect(created.Title == itemTitle && created.Key == ref.Key, "item gave %s %q", created.Key, created.Title)
	}
	r.byKey(ctx, t, ref)
	r.writes(ctx, t, ref, created.Body)
	r.dueDate(ctx, t, ref)
	r.block(ctx, t, ref)
	r.timeline(ctx, t, ref)
	r.settings(ctx, t, p)
	r.relations(ctx, t, ref)
	r.epics(ctx, t, ref)
	r.attachments(ctx, t, ref)
	r.intake(ctx, t, p)
	return r.Err()
}

func (r *Report) search(ctx context.Context, t source.Tracker, ref vendors.ItemRef) {
	s, ok := t.(source.ItemSearcher)
	if !ok {
		return
	}
	hits, err := s.SearchItems(ctx, itemTitle, []vendors.ProjectRef{ref.Project}, 10)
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

func (r *Report) byKey(ctx context.Context, t source.Tracker, ref vendors.ItemRef) {
	k, ok := t.(source.ItemKeyResolver)
	if !ok {
		return
	}
	found, err := k.ItemByKey(ctx, ref.Key)
	if r.Step("item by key", err) {
		r.Expect(found.ID == ref.ID && found.Project.ID == ref.Project.ID, "item by key gave %v", found)
	}
	prefix := ref.Key[:max(strings.LastIndex(ref.Key, "-"), 0)]
	_, err = k.ItemByKey(ctx, prefix+"-999999")
	r.Expect(errors.Is(err, vendors.ErrNotFound), "item by an unknown key gave %v", err)
}

// writes checks an update of the title and a comment. body is the body before the update.
func (r *Report) writes(ctx context.Context, t source.Tracker, ref vendors.ItemRef, body string) {
	title := itemTitle + " 2"
	r.Step("update", t.Update(ctx, ref, source.ItemPatch{Title: &title}))
	updated, err := t.Item(ctx, ref)
	if r.Step("item after update", err) {
		r.Expect(updated.Title == title, "update did not change the title")
		r.Expect(updated.Body == body, "update of the title changed the body")
	}
	const comment = "Conformance comment"
	r.Step("comment", t.Comment(ctx, ref, comment))
	comments, err := t.Comments(ctx, ref)
	if r.Step("comments after comment", err) {
		r.Expect(slices.ContainsFunc(comments, func(c source.Comment) bool { return strings.Contains(c.Body, comment) }),
			"comments does not list the new comment")
	}
}

func (r *Report) dueDate(ctx context.Context, t source.Tracker, ref vendors.ItemRef) {
	if !slices.Contains(t.Flags(), source.CapDates) {
		return
	}
	for _, due := range []string{"2026-12-01", ""} {
		r.Step("update the due date", t.Update(ctx, ref, source.ItemPatch{DueDate: &due}))
		i, err := t.Item(ctx, ref)
		if r.Step("item after the due date", err) {
			r.Expect(i.Fields[source.FieldDue] == due, "the due date is %q, not %q", i.Fields[source.FieldDue], due)
		}
	}
}

func (r *Report) block(ctx context.Context, t source.Tracker, ref vendors.ItemRef) {
	w, ok := t.(source.BlockWriter)
	if !ok {
		return
	}
	for _, want := range []bool{true, false} {
		changed, err := w.SetBlock(ctx, ref, "- Session: done")
		r.Step("block", err)
		r.Expect(changed == want, "block changed %t, not %t", changed, want)
	}
}

func (r *Report) timeline(ctx context.Context, t source.Tracker, ref vendors.ItemRef) {
	reader, ok := t.(source.TimelineReader)
	if !ok {
		return
	}
	title := "Conformance timeline"
	r.Step("update the title for the timeline", t.Update(ctx, ref, source.ItemPatch{Title: &title}))
	statuses, err := t.Statuses(ctx, ref.Project)
	r.Step("statuses", err)
	list, err := reader.Timeline(ctx, ref, statuses, "")
	if !r.Step("timeline", err) {
		return
	}
	r.Expect(slices.IsSortedFunc(list, func(a, b source.ActivityEntry) int { return a.At.Compare(b.At) }), "the timeline is not oldest first")
	n := 0
	for _, e := range list {
		if e.Change.Kind == "field" && e.Change.Name == "Title" && e.Change.To == title {
			n++
		}
	}
	r.Expect(n == 1, "the timeline has %d entries for the new title, not 1", n)
}

// attachments uploads one small file when it can, then checks the list.
func (r *Report) attachments(ctx context.Context, t source.Tracker, ref vendors.ItemRef) {
	var id string
	if up, ok := t.(source.AttachmentUploader); ok {
		var err error
		id, err = up.Attach(ctx, ref, source.Upload{Name: "conformance.txt", MimeType: "text/plain", Data: []byte("conformance")})
		if r.Step("attach", err) {
			r.Expect(id != "", "attach gave no id")
		}
	}
	reader, ok := t.(source.AttachmentReader)
	if !ok {
		return
	}
	list, err := reader.Attachments(ctx, ref)
	if !r.Step("attachments", err) {
		return
	}
	r.Expect(unique(list, func(a source.Attachment) string { return a.ID }), "attachments gives one id more than one time")
	r.Expect(slices.IsSortedFunc(list, func(a, b source.Attachment) int { return a.CreatedAt.Compare(b.CreatedAt) }), "attachments are not oldest first")
	for _, a := range list {
		r.Expect(a.Name != "" && a.Size >= 0 && a.MimeType != "", "an attachment has no name, size or type")
	}
	r.Expect(id == "" || slices.ContainsFunc(list, func(a source.Attachment) bool { return a.ID == id }), "attachments does not list the new file")
	if len(list) == 0 {
		return
	}
	link, err := reader.AttachmentURL(ctx, ref, list[0])
	if r.Step("attachment url", err) {
		r.Expect(strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "file://"), "the link of %s is %q", list[0].Name, link)
	}
}

// intake makes one intake item, reads it, then deletes it.
func (r *Report) intake(ctx context.Context, t source.Tracker, p vendors.ProjectRef) {
	maker, ok := t.(source.IntakeCreator)
	if !ok {
		return
	}
	ref, made, err := maker.CreateIntake(ctx, p, source.ItemDraft{Title: "Conformance intake"})
	if !r.Step("create intake", err) {
		return
	}
	r.Expect(ref.Key != "", "create intake gave no key")
	r.Expect(made.WorkItemID == ref.ID, "the intake item names another work item")
	triager, ok := t.(source.IntakeTriager)
	if !ok {
		return
	}
	list, err := triager.Intake(ctx, p)
	if r.Step("intake", err) {
		r.Expect(slices.ContainsFunc(list, func(i source.IntakeItem) bool { return i.ID == made.ID }), "intake does not list the new item")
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
	r.Step("delete the intake item", triager.Triage(ctx, p, made, source.IntakeAction{Kind: "delete"}))
}

// relations adds a blockedBy relation from i to a new item, reads it from both sides, then removes it.
// Then the same with a duplicate relation, which both sides list as duplicate.
func (r *Report) relations(ctx context.Context, t source.Tracker, i vendors.ItemRef) {
	rm, ok := t.(source.RelationManager)
	if !ok {
		return
	}
	has := func(of vendors.ItemRef, kind source.RelationKind, other string) bool {
		list, err := rm.Relations(ctx, of)
		r.Step("relations", err)
		return slices.ContainsFunc(list, func(x source.ItemRelation) bool { return x.Item.ID == other && (kind == "" || x.Kind == kind) })
	}
	for _, c := range []struct {
		title      string
		kind, back source.RelationKind
	}{
		{"Conformance blocker", source.RelBlockedBy, source.RelBlocks},
		{"Conformance duplicate", source.RelDuplicate, source.RelDuplicate},
	} {
		other, err := t.Create(ctx, i.Project, source.ItemDraft{Title: c.title})
		if !r.Step("create "+c.title, err) {
			return
		}
		rel := []source.ItemRelation{{Kind: c.kind, Item: other}}
		r.Step("relate", rm.Relate(ctx, i, source.RelationPatch{Add: rel}))
		r.Expect(has(i, c.kind, other.ID), "relations does not list the new %s", c.kind)
		r.Expect(has(other, c.back, i.ID), "the other item does not list %s %s", c.back, i.Key)
		r.Step("remove the relation", rm.Relate(ctx, i, source.RelationPatch{Remove: rel}))
		r.Expect(!has(i, "", other.ID), "remove did not remove the %s", c.kind)
	}
}

// epics makes or finds "Conformance epic", moves i into and out of it, then closes it.
func (r *Report) epics(ctx context.Context, t source.Tracker, i vendors.ItemRef) {
	et, ok := t.(source.EpicTracker)
	if !ok {
		return
	}
	before, err := et.Epics(ctx, i.Project)
	if errors.Is(err, vendors.ErrUnsupported) {
		return // the project has no epics
	}
	if !r.Step("epics", err) {
		return
	}
	r.Expect(unique(before, func(e source.Epic) string { return e.ID }), "epics gives one id more than one time")
	found, ok := r.conformanceEpic(ctx, et, i.Project, before)
	if !ok {
		return
	}
	r.Expect(found.Title == epicName && found.URL != "", "the epic has the title %q and the url %q", found.Title, found.URL)
	state := source.EpicActive
	active, err := et.UpdateEpic(ctx, found, source.EpicPatch{State: &state})
	if !r.Step("update epic", err) {
		return
	}
	r.Expect(active.State == source.EpicActive, "update epic gave the state %s", active.State)
	if u, ok := t.(source.EpicUpdater); ok {
		r.Step("post an epic update", u.PostEpicUpdate(ctx, active, "at_risk", "Conformance update"))
		// A vendor can give a health only when the epic has a target date.
		if e, ok := r.epic(ctx, et, i.Project, found.ID); ok && !e.TargetDate.IsZero() {
			r.Expect(e.Health == "at_risk", "epics gave the health %q after the update", e.Health)
		}
	}
	r.moveEpic(ctx, t, et, i, found.ID)
	state = source.EpicDone
	_, err = et.UpdateEpic(ctx, active, source.EpicPatch{State: &state})
	r.Step("close the epic", err)
	e, ok := r.epic(ctx, et, i.Project, found.ID)
	r.Expect(ok && e.State.Closed(), "the epic is not closed")
}

const epicName = "Conformance epic"

// conformanceEpic gives the epic of the suite from before, or makes it.
func (r *Report) conformanceEpic(ctx context.Context, et source.EpicTracker, p vendors.ProjectRef, before []source.Epic) (source.Epic, bool) {
	if n := slices.IndexFunc(before, func(e source.Epic) bool { return e.Title == epicName }); n >= 0 {
		return before[n], true
	}
	made, err := et.CreateEpic(ctx, p, source.EpicDraft{Title: epicName})
	return made, r.Step("create epic", err)
}

// epic reads the epics of p again and gives the one with id.
func (r *Report) epic(ctx context.Context, et source.EpicTracker, p vendors.ProjectRef, id string) (source.Epic, bool) {
	list, err := et.Epics(ctx, p)
	r.Step("epics", err)
	n := slices.IndexFunc(list, func(e source.Epic) bool { return e.ID == id })
	if n < 0 {
		return source.Epic{}, false
	}
	return list[n], true
}

// moveEpic puts i into the epic id, then takes it out.
func (r *Report) moveEpic(ctx context.Context, t source.Tracker, et source.EpicTracker, i vendors.ItemRef, id string) {
	for _, to := range []string{id, ""} {
		r.Step("set epic", et.SetEpic(ctx, i, to))
		list, err := t.Items(ctx, i.Project, time.Time{}, 200)
		if r.Step("items after set epic", err) {
			got, ok := find(list, i.ID)
			r.Expect(ok && got.EpicID == to, "items shows the epic %q of %s, not %q", got.EpicID, i.Key, to)
		}
	}
}

// settings reads the project settings. It sends only an empty patch and one field that the adapter cannot write.
func (r *Report) settings(ctx context.Context, t source.Tracker, p vendors.ProjectRef) {
	reader, ok := t.(source.SettingsReader)
	if !ok {
		return
	}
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
	editor, ok := t.(source.SettingsEditor)
	if !ok {
		return
	}
	r.Step("update with an empty patch", editor.UpdateSettings(ctx, p, source.SettingsPatch{}))
	x, none, private := "x", "", "private"
	for _, c := range []struct {
		field source.SettingsField
		patch source.SettingsPatch
	}{
		{"name", source.SettingsPatch{Name: &x}},
		{"description", source.SettingsPatch{Description: &x}},
		{"lead", source.SettingsPatch{Lead: &none}},
		{"visibility", source.SettingsPatch{Visibility: &private}},
		{"features", source.SettingsPatch{Features: map[string]bool{}}},
		{"labels", source.SettingsPatch{NewLabels: []source.LabelDraft{}}},
	} {
		if !slices.Contains(editor.EditableSettings(), c.field) {
			r.Unsupported("update of "+string(c.field), editor.UpdateSettings(ctx, p, c.patch), source.CapProjectSettingsEdit)
			break
		}
	}
}
