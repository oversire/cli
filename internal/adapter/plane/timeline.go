package plane

import (
	"cmp"
	"context"
	"slices"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

type activityRow struct {
	Verb          string  `json:"verb"`
	Field         *string `json:"field"`
	OldValue      string  `json:"old_value"`
	NewValue      string  `json:"new_value"`
	OldIdentifier ref     `json:"old_identifier"`
	NewIdentifier ref     `json:"new_identifier"`
	Actor         ref     `json:"actor"`
	CreatedAt     string  `json:"created_at"`
}

// changeReader turns the activity rows of Plane into changes.
type changeReader struct {
	names    map[string]string
	statuses []source.StatusOption
}

// value gives the text of an old or new value, else the status or person of its id.
func (c changeReader) value(text string, id ref) string {
	if text != "" || id == "" {
		return text
	}
	if i := slices.IndexFunc(c.statuses, func(s source.StatusOption) bool { return s.ID == string(id) }); i >= 0 {
		return c.statuses[i].Name
	}
	return c.names[string(id)]
}

func (c changeReader) change(r activityRow) (source.ItemChange, bool) {
	from, to := c.value(r.OldValue, r.OldIdentifier), c.value(r.NewValue, r.NewIdentifier)
	field := func(name, from, to string) (source.ItemChange, bool) {
		return source.ItemChange{Kind: "field", Name: name, From: from, To: to}, true
	}
	if r.Field == nil {
		return source.ItemChange{Kind: "added"}, r.Verb == "created"
	}
	switch *r.Field {
	case "state":
		return source.ItemChange{Kind: "status", From: from, To: to}, true
	case "assignees":
		if to != "" {
			return source.ItemChange{Kind: "assigned", User: cmp.Or(c.names[to], to)}, true
		}
		return source.ItemChange{Kind: "unassigned", User: cmp.Or(c.names[from], from)}, from != ""
	case "priority":
		return field("Priority", capital(from), capital(to))
	case "name":
		return field("Title", from, to)
	case "labels":
		return field("Labels", from, to)
	case "target_date":
		return field("Due", from, to)
	case "start_date":
		return field("Start", from, to)
	case "archived_at":
		if to == "" {
			return source.ItemChange{Kind: "reopened"}, true
		}
		return source.ItemChange{Kind: "closed"}, true
	}
	return source.ItemChange{}, false
}

// Timeline gives the activities and the comments of one item, oldest first.
func (t *tracker) Timeline(ctx context.Context, i vendors.ItemRef, statuses []source.StatusOption, current string) ([]source.ActivityEntry, error) {
	d, err := t.directory(ctx)
	if err != nil {
		return nil, err
	}
	list, err := t.api.list(ctx, t.itemPath(i)+"activities/", nil, 200, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[activityRow](list)
	if err != nil {
		return nil, err
	}
	entry := func(c source.ItemChange, actor string, at string) source.ActivityEntry {
		when := parseTime(at)
		if when.IsZero() {
			when = t.env.Now()
		}
		return source.NewActivityEntry("", i.ID, c, actor, i.URL, when)
	}
	oldest := func(a, b source.ActivityEntry) int { return a.At.Compare(b.At) }
	reader := changeReader{d.names, statuses}
	out := []source.ActivityEntry{}
	for _, r := range found {
		if change, ok := reader.change(r); ok {
			actor := string(r.Actor)
			out = append(out, entry(change, cmp.Or(d.names[actor], actor), r.CreatedAt))
		}
	}
	slices.SortStableFunc(out, oldest)
	// Plane often leaves out the new status of a change. The next change or current fills it.
	next := current
	for n := len(out) - 1; n >= 0; n-- {
		e := out[n]
		if e.Change.Kind != "status" {
			continue
		}
		if e.Change.To == "" && next != "" {
			e.Change.To = next
			out[n] = source.NewActivityEntry("", i.ID, e.Change, e.Actor, e.URL, e.At)
		}
		next = e.Change.From
	}
	// The timeline is of use with no comments.
	comments, _ := t.Comments(ctx, i)
	for _, c := range comments {
		change := source.ItemChange{Kind: "comments", New: 1, Last: &c}
		out = append(out, source.NewActivityEntry("", i.ID, change, c.Author, i.URL, c.CreatedAt))
	}
	slices.SortStableFunc(out, oldest)
	return out, nil
}
