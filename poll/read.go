package poll

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	commentCap = 20
	// awayAfter is the age of an old read after which its comments are not news.
	awayAfter = 24 * time.Hour
)

// TrackerRead is what one read of a project gives. The JSON keys are those of the project doc.
// In Intake and Epics, nil means "off or not known" and an empty list means "none".
type TrackerRead struct {
	Summary       provider.Project        `json:"summary"`
	StatusOptions []provider.StatusOption `json:"statusOptions"`
	Items         []provider.Item         `json:"items"`
	FetchedAt     time.Time               `json:"fetchedAt"` // the START of the read
	Index         []provider.ItemStub     `json:"index,omitzero"`
	Intake        []provider.IntakeItem   `json:"intake,omitzero"`
	Epics         []provider.Epic         `json:"epics,omitzero"`
	// For the docs, not in the JSON. Me is empty when the tracker did not tell.
	Me          wire.PersonRef `json:"-"`
	HasPriority bool           `json:"-"`
}

func (r TrackerRead) option(id string) (provider.StatusOption, bool) {
	i := slices.IndexFunc(r.StatusOptions, func(o provider.StatusOption) bool { return o.ID == id })
	if i < 0 {
		return provider.StatusOption{}, false
	}
	return r.StatusOptions[i], true
}

func (r TrackerRead) items() map[string]provider.Item {
	m := make(map[string]provider.Item, len(r.Items))
	for _, i := range r.Items {
		m[i.ID] = i
	}
	return m
}

func (r TrackerRead) indexed() map[string]provider.ItemStub {
	m := make(map[string]provider.ItemStub, len(r.Index))
	for _, s := range r.Index {
		m[s.ID] = s
	}
	return m
}

func commentsDue(i provider.Item) bool {
	return !i.CommentsAt.IsZero() && i.CommentsAt.Before(i.ActivityAt)
}

func mentions(text, me string) bool {
	return me != "" && strings.Contains(strings.ToLower(text), "@"+strings.ToLower(me))
}

// ReadProject reads one project. old is the stored read, or nil. me is the name of the user at the tracker.
// It reads the comments of the items of the user that have news. Errors: the typed errors of provider.
func ReadProject(ctx context.Context, t provider.Tracker, p provider.Project, old *TrackerRead, limit int, me string, now func() time.Time) (TrackerRead, error) {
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
	if in, ok := t.(provider.IntakeTriager); ok {
		list, err := in.Intake(ctx, ref)
		switch {
		case err == nil:
			out.Intake = orEmpty(list)
		case provider.Code(err) != provider.CodeIntakeOff && old != nil:
			out.Intake = old.Intake
		}
	}
	// Epics before the items too: the adapter then has a fresh member cache.
	if et, ok := t.(provider.EpicTracker); ok {
		list, err := et.Epics(ctx, ref)
		switch {
		case err == nil:
			out.Epics = orEmpty(list)
		case !errors.Is(err, provider.ErrUnsupported) && old != nil:
			out.Epics = old.Epics
		}
	}
	items, err := t.Items(ctx, ref, time.Time{}, limit)
	if err != nil {
		return out, err
	}
	index, err := t.Index(ctx, ref)
	switch {
	case err == nil:
		out.Index = orEmpty(index)
	case old != nil && old.Index != nil:
		// With no index the list has only the newest items. The others would show as removed.
		return out, err
	}
	out.Items = orEmpty(slices.Clone(items))

	var prev map[string]provider.Item
	var known map[string]provider.ItemStub
	if old != nil {
		prev, known = old.items(), old.indexed()
	}
	for n := range out.Items {
		i := &out.Items[n]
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
	if old == nil {
		return out, nil
	}
	if out.FetchedAt.Sub(old.FetchedAt) > awayAfter {
		for n := range out.Items {
			if i := &out.Items[n]; commentsDue(*i) {
				i.CommentsAt, i.MentionsMe = i.ActivityAt, false
			}
		}
		return out, nil
	}
	return out, out.readComments(ctx, t, ref, old.FetchedAt, me)
}

// readComments reads the newest due items of the user. A failed item stays due for the next read.
func (r *TrackerRead) readComments(ctx context.Context, t provider.Tracker, p wire.ProjectRef, since time.Time, me string) error {
	var due []*provider.Item
	for n := range r.Items {
		if i := &r.Items[n]; commentsDue(*i) && i.Mine(me) {
			due = append(due, i)
		}
	}
	slices.SortStableFunc(due, func(a, b *provider.Item) int { return b.ActivityAt.Compare(a.ActivityAt) })
	for _, i := range due[:min(len(due), commentCap)] {
		list, err := t.Comments(ctx, i.Ref(p))
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, provider.ErrRateLimited):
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
		i.MentionsMe = slices.ContainsFunc(list, func(c provider.Comment) bool { return c.CreatedAt.After(after) && mentions(c.Body, me) })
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
	Change provider.ItemChange
}

// Categories holds the categories that the user set in the project settings. Key: status option id.
type Categories map[string]provider.StatusCategory

func (c Categories) done(r TrackerRead, status string) bool {
	o, ok := r.option(status)
	if !ok {
		return false
	}
	cat, set := c[o.ID]
	if !set {
		cat = o.Category()
	}
	return cat == provider.StatusDone
}

// CategoriesOf gives the categories of the string map of the settings.
func CategoriesOf(set map[string]string) Categories {
	if set == nil {
		return nil
	}
	c := Categories{}
	for id, category := range set {
		c[id] = provider.StatusCategory(category)
	}
	return c
}

// Diff gives the changes from old to new. With no old read there are none.
func Diff(old *TrackerRead, new TrackerRead, cat Categories) []ItemDiff {
	if old == nil {
		return nil
	}
	var out []ItemDiff
	prev, known, index, items := old.items(), old.indexed(), new.indexed(), new.items()
	name := func(r TrackerRead, id string) string {
		o, _ := r.option(id)
		return o.Name
	}
	for _, item := range new.Items {
		add := func(c provider.ItemChange) { out = append(out, ItemDiff{item.ID, c}) }
		was, ok := prev[item.ID]
		if !ok {
			// An item that the old read had only in the index came back into the item limit: it is not new.
			_, back := known[item.ID]
			if old.Index == nil {
				back = !item.CreatedAt.IsZero() && item.CreatedAt.Before(old.FetchedAt)
			}
			if !back {
				add(provider.ItemChange{Kind: "added"})
				if item.MentionsMe {
					add(provider.ItemChange{Kind: "mention"})
				}
			}
			continue
		}
		if was.StatusOptionID != item.StatusOptionID {
			add(provider.ItemChange{Kind: "status", From: name(*old, was.StatusOptionID), To: name(new, item.StatusOptionID)})
		}
		switch wasDone, isDone := cat.done(*old, was.StatusOptionID), cat.done(new, item.StatusOptionID); {
		case isDone && !wasDone:
			add(provider.ItemChange{Kind: "closed"})
		case wasDone && !isDone:
			add(provider.ItemChange{Kind: "reopened"})
		}
		fields := maps.Clone(was.Fields)
		if fields == nil {
			fields = map[string]string{}
		}
		maps.Copy(fields, item.Fields)
		for _, f := range slices.Sorted(maps.Keys(fields)) {
			if f != "Status" && was.Fields[f] != item.Fields[f] {
				add(provider.ItemChange{Kind: "field", Name: f, From: was.Fields[f], To: item.Fields[f]})
			}
		}
		for _, a := range missing(item.Assignees, was.Assignees) {
			add(provider.ItemChange{Kind: "assigned", User: a})
		}
		for _, a := range missing(was.Assignees, item.Assignees) {
			add(provider.ItemChange{Kind: "unassigned", User: a})
		}
		// A comment that the stamp already covers is not news.
		since := was.CommentsAt
		if since.IsZero() {
			since = old.FetchedAt
		}
		if last := item.LastComment; last != nil && (was.LastComment == nil || last.ID != was.LastComment.ID) && last.CreatedAt.After(since) {
			count := 1
			if was.LastComment != nil {
				count = max(1, item.CommentCount-was.CommentCount)
			}
			add(provider.ItemChange{Kind: "comments", New: count, Last: last})
			if item.MentionsMe {
				add(provider.ItemChange{Kind: "mention"})
			}
		}
	}
	for _, item := range old.Items {
		_, here := items[item.ID]
		_, in := index[item.ID]
		if !here && !in && new.Index != nil {
			out = append(out, ItemDiff{item.ID, provider.ItemChange{Kind: "removed"}})
		}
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
