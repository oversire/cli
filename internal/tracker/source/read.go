package source

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

const (
	commentCap = 20
	// awayAfter is the age of an old read after which its comments are not news.
	awayAfter = 24 * time.Hour
)

// TrackerRead is what one read of a project gives. The JSON keys are those of the project doc.
// In Intake and Epics, nil means "off or not known" and an empty list means "none".
type TrackerRead struct {
	Summary       Project        `json:"summary"`
	StatusOptions []StatusOption `json:"statusOptions"`
	Items         []Item         `json:"items"`
	FetchedAt     time.Time      `json:"fetchedAt"` // the START of the read
	Index         []ItemStub     `json:"index,omitzero"`
	Intake        []IntakeItem   `json:"intake,omitzero"`
	Epics         []Epic         `json:"epics,omitzero"`
	// For the docs, not in the JSON. Me is empty when the tracker did not tell.
	Me          vendors.PersonRef `json:"-"`
	HasPriority bool              `json:"-"`
}

// ProjectSnapshot is the body of a project doc. Items is empty there: each item has its own doc.
type ProjectSnapshot struct {
	TrackerRead
	Fields []Field `json:"fields"`
	Me     string  `json:"me,omitempty"`
	MeID   string  `json:"meId,omitempty"`
}

type Field struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Options []StatusOption `json:"options"`
}

func (r TrackerRead) option(id string) (StatusOption, bool) {
	i := slices.IndexFunc(r.StatusOptions, func(o StatusOption) bool { return o.ID == id })
	if i < 0 {
		return StatusOption{}, false
	}
	return r.StatusOptions[i], true
}

func (r TrackerRead) items() map[string]Item {
	m := make(map[string]Item, len(r.Items))
	for _, i := range r.Items {
		m[i.ID] = i
	}
	return m
}

func (r TrackerRead) indexed() map[string]ItemStub {
	m := make(map[string]ItemStub, len(r.Index))
	for _, s := range r.Index {
		m[s.ID] = s
	}
	return m
}

func commentsDue(i Item) bool {
	return !i.CommentsAt.IsZero() && i.CommentsAt.Before(i.ActivityAt)
}

func mentions(text, me string) bool {
	return me != "" && strings.Contains(strings.ToLower(text), "@"+strings.ToLower(me))
}

// ReadProject reads one project. old is the stored read, or nil. me is the name of the user at the tracker.
// It reads the comments of the items of the user that have news. Errors: the typed errors of vendors.
func ReadProject(ctx context.Context, t Tracker, p Project, old *TrackerRead, limit int, me string, now func() time.Time) (TrackerRead, error) {
	out := TrackerRead{Summary: p, FetchedAt: now()}
	ref := p.Ref
	ref.Key = p.Identifier
	if limit == 0 {
		limit = 200
	}
	limit = min(300, max(100, limit))

	var err error
	if out.StatusOptions, err = t.Statuses(ctx, ref); err != nil {
		return out, err
	}
	// Intake before the items, so an accepted item is not lost.
	out.readIntake(ctx, t, ref, old)
	// Epics before the items too: the adapter then has a fresh member cache.
	out.readEpics(ctx, t, ref, old)
	if err := out.readItems(ctx, t, ref, old, limit); err != nil {
		return out, err
	}
	out.carryComments(old, me)
	switch {
	case old == nil:
		return out, nil
	case out.FetchedAt.Sub(old.FetchedAt) > awayAfter:
		out.skipComments()
		return out, nil
	}
	return out, out.readComments(ctx, t, ref, old.FetchedAt, me)
}

// readIntake keeps the old list after an error, but not when the intake is off.
func (r *TrackerRead) readIntake(ctx context.Context, t Tracker, p vendors.ProjectRef, old *TrackerRead) {
	in, ok := t.(IntakeTriager)
	if !ok {
		return
	}
	list, err := in.Intake(ctx, p)
	switch {
	case err == nil:
		r.Intake = orEmpty(list)
	case vendors.Code(err) != vendors.CodeIntakeOff && old != nil:
		r.Intake = old.Intake
	}
}

// readEpics keeps the old list after an error, but not when the project has no epics.
func (r *TrackerRead) readEpics(ctx context.Context, t Tracker, p vendors.ProjectRef, old *TrackerRead) {
	et, ok := t.(EpicTracker)
	if !ok {
		return
	}
	list, err := et.Epics(ctx, p)
	switch {
	case err == nil:
		r.Epics = orEmpty(list)
	case !errors.Is(err, vendors.ErrUnsupported) && old != nil:
		r.Epics = old.Epics
	}
}

func (r *TrackerRead) readItems(ctx context.Context, t Tracker, p vendors.ProjectRef, old *TrackerRead, limit int) error {
	items, err := t.Items(ctx, p, time.Time{}, limit)
	if err != nil {
		return err
	}
	index, err := t.Index(ctx, p)
	switch {
	case err == nil:
		r.Index = orEmpty(index)
	case old != nil && old.Index != nil:
		// With no index the list has only the newest items. The others would show as removed.
		return err
	}
	r.Items = orEmpty(slices.Clone(items))
	return nil
}

// carryComments gives each item the comment data of the old read, or the time up to which its comments are not news.
func (r *TrackerRead) carryComments(old *TrackerRead, me string) {
	var prev map[string]Item
	var known map[string]ItemStub
	if old != nil {
		prev, known = old.items(), old.indexed()
	}
	for n := range r.Items {
		i := &r.Items[n]
		was, loaded := prev[i.ID]
		_, stub := known[i.ID]
		switch {
		case loaded:
			i.CommentCount, i.LastComment, i.MentionsMe, i.CommentsAt = was.CommentCount, was.LastComment, was.MentionsMe, was.CommentsAt
			if i.CommentsAt.IsZero() {
				i.CommentsAt = was.ActivityAt
			}
		case old != nil && !stub:
			// A new item: its comments are news from the last read. The body is in the list.
			i.CommentsAt, i.MentionsMe = old.FetchedAt, mentions(i.Body, me)
		default:
			i.CommentsAt = i.ActivityAt
		}
	}
}

// skipComments marks all comments as read: after a long time they are not news.
func (r *TrackerRead) skipComments() {
	for n := range r.Items {
		if i := &r.Items[n]; commentsDue(*i) {
			i.CommentsAt, i.MentionsMe = i.ActivityAt, false
		}
	}
}

// readComments reads the newest due items of the user. A failed item stays due for the next read.
func (r *TrackerRead) readComments(ctx context.Context, t Tracker, p vendors.ProjectRef, since time.Time, me string) error {
	var due []*Item
	for n := range r.Items {
		if i := &r.Items[n]; commentsDue(*i) && i.Mine(me) {
			due = append(due, i)
		}
	}
	slices.SortStableFunc(due, func(a, b *Item) int { return b.ActivityAt.Compare(a.ActivityAt) })
	for _, i := range due[:min(len(due), commentCap)] {
		list, err := t.Comments(ctx, i.Ref(p))
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, vendors.ErrRateLimited):
			return nil
		case err != nil:
			continue
		}
		after := i.CommentsAt
		if after.IsZero() {
			after = since
		}
		i.CommentCount, i.LastComment, i.CommentsAt = len(list), nil, i.ActivityAt
		if len(list) > 0 {
			i.LastComment = &list[len(list)-1]
		}
		i.MentionsMe = slices.ContainsFunc(list, func(c Comment) bool { return c.CreatedAt.After(after) && mentions(c.Body, me) })
	}
	return nil
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// ItemDiff is one change of one item.
type ItemDiff struct {
	ItemID string
	Change ItemChange
}

// Categories holds the categories that the user set in the project settings. Key: status option id.
type Categories map[string]StatusCategory

func (c Categories) done(r TrackerRead, status string) bool {
	o, ok := r.option(status)
	if !ok {
		return false
	}
	cat, set := c[o.ID]
	if !set {
		cat = o.Category()
	}
	return cat == StatusDone
}

// CategoriesOf gives the categories of the string map of the settings.
func CategoriesOf(set map[string]string) Categories {
	if set == nil {
		return nil
	}
	c := Categories{}
	for id, category := range set {
		c[id] = StatusCategory(category)
	}
	return c
}

// Diff gives the changes from old to new. With no old read there are none.
func Diff(old *TrackerRead, new TrackerRead, cat Categories) []ItemDiff {
	if old == nil {
		return nil
	}
	var out []ItemDiff
	prev, known := old.items(), old.indexed()
	for _, item := range new.Items {
		var changes []ItemChange
		if was, ok := prev[item.ID]; ok {
			changes = slices.Concat(cat.statusChanges(*old, new, was.StatusOptionID, item.StatusOptionID),
				item.fieldChanges(was), item.commentChanges(was, old.FetchedAt))
		} else {
			_, indexed := known[item.ID]
			changes = old.arrived(item, indexed)
		}
		for _, c := range changes {
			out = append(out, ItemDiff{item.ID, c})
		}
	}
	return append(out, old.removed(new)...)
}

// arrived gives the changes of an item that the read r did not load. indexed: r had it in its index.
func (r TrackerRead) arrived(item Item, indexed bool) []ItemChange {
	// An item that the old read had only in the index came back into the item limit: it is not new.
	back := indexed
	if r.Index == nil {
		back = !item.CreatedAt.IsZero() && item.CreatedAt.Before(r.FetchedAt)
	}
	switch {
	case back:
		return nil
	case item.MentionsMe:
		return []ItemChange{{Kind: "added"}, {Kind: "mention"}}
	}
	return []ItemChange{{Kind: "added"}}
}

// removed gives the items of r that the new read and its index no longer have.
func (r TrackerRead) removed(new TrackerRead) []ItemDiff {
	var out []ItemDiff
	index, items := new.indexed(), new.items()
	for _, item := range r.Items {
		_, here := items[item.ID]
		_, in := index[item.ID]
		if !here && !in && new.Index != nil {
			out = append(out, ItemDiff{item.ID, ItemChange{Kind: "removed"}})
		}
	}
	return out
}

func (c Categories) statusChanges(old, new TrackerRead, from, to string) []ItemChange {
	var out []ItemChange
	if from != to {
		was, _ := old.option(from)
		now, _ := new.option(to)
		out = append(out, ItemChange{Kind: "status", From: was.Name, To: now.Name})
	}
	switch wasDone, isDone := c.done(old, from), c.done(new, to); {
	case isDone && !wasDone:
		out = append(out, ItemChange{Kind: "closed"})
	case wasDone && !isDone:
		out = append(out, ItemChange{Kind: "reopened"})
	}
	return out
}

// fieldChanges gives the changes of the fields and of the assignees.
func (i Item) fieldChanges(was Item) []ItemChange {
	var out []ItemChange
	fields := maps.Clone(was.Fields)
	if fields == nil {
		fields = map[string]string{}
	}
	maps.Copy(fields, i.Fields)
	for _, f := range slices.Sorted(maps.Keys(fields)) {
		if f != "Status" && was.Fields[f] != i.Fields[f] {
			out = append(out, ItemChange{Kind: "field", Name: f, From: was.Fields[f], To: i.Fields[f]})
		}
	}
	for _, a := range missing(i.Assignees, was.Assignees) {
		out = append(out, ItemChange{Kind: "assigned", User: a})
	}
	for _, a := range missing(was.Assignees, i.Assignees) {
		out = append(out, ItemChange{Kind: "unassigned", User: a})
	}
	return out
}

// commentChanges gives the news of the comments. readAt is the time of the old read.
func (i Item) commentChanges(was Item, readAt time.Time) []ItemChange {
	// A comment that the stamp already covers is not news.
	since := was.CommentsAt
	if since.IsZero() {
		since = readAt
	}
	last := i.LastComment
	if last == nil || was.LastComment != nil && last.ID == was.LastComment.ID || !last.CreatedAt.After(since) {
		return nil
	}
	count := 1
	if was.LastComment != nil {
		count = max(1, i.CommentCount-was.CommentCount)
	}
	out := []ItemChange{{Kind: "comments", New: count, Last: last}}
	if i.MentionsMe {
		out = append(out, ItemChange{Kind: "mention"})
	}
	return out
}

// missing gives the values of a that b does not have, sorted.
func missing(a, b []string) []string {
	var out []string
	for _, v := range a {
		if !slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
