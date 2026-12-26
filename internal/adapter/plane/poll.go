package plane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

const eventSchema = 1

// Poll gives a hint for each new or changed item. The cursor holds the newest updated_at of each project.
func (t *tracker) Poll(ctx context.Context, since vendors.Cursor) (vendors.EventPage, error) {
	var marks map[string]time.Time
	baseline := json.Unmarshal([]byte(since), &marks) != nil || marks == nil
	if baseline {
		marks = map[string]time.Time{}
	}
	projects, err := t.Projects(ctx)
	if err != nil {
		return vendors.EventPage{}, err
	}
	query := url.Values{"order_by": {"-updated_at"}, "fields": {"id,name,sequence_id,created_at,updated_at"}, "per_page": {"50"}}
	events := []vendors.ProviderEvent{}
	for _, p := range projects {
		if p.Closed {
			continue
		}
		found, err := t.newestRows(ctx, p.Ref, query)
		if err != nil {
			return vendors.EventPage{}, err
		}
		events = append(events, t.hints(p.Ref, found, marks)...)
	}
	slices.SortStableFunc(events, func(a, b vendors.ProviderEvent) int { return a.At.Compare(b.At) })
	cursor, err := json.Marshal(marks)
	if err != nil {
		return vendors.EventPage{}, err
	}
	return vendors.EventPage{Events: events, Cursor: vendors.Cursor(cursor), Baseline: baseline}, nil
}

// newestRows reads the first page of the items of a project.
func (t *tracker) newestRows(ctx context.Context, p vendors.ProjectRef, query url.Values) ([]itemRow, error) {
	page, err := t.api.page(ctx, t.projectPath(p)+"issues/", query)
	if err != nil {
		return nil, err
	}
	var list rows
	if _, err := list.add(page.Results); err != nil {
		return nil, err
	}
	return decodeRows[itemRow](list.list)
}

// hints gives the events of the rows that are newer than the mark of the project, and moves the mark. A project with
// no mark gives no events.
func (t *tracker) hints(p vendors.ProjectRef, found []itemRow, marks map[string]time.Time) []vendors.ProviderEvent {
	var events []vendors.ProviderEvent
	ref, _ := json.Marshal(p)
	mark, known := marks[p.ID]
	newest := mark
	if !known {
		newest = time.Unix(0, 0).UTC()
	}
	for _, r := range found {
		at := parseTime(r.UpdatedAt)
		if at.After(newest) {
			newest = at
		}
		if !known || r.Name == nil || !at.After(mark) {
			continue
		}
		action := "updated"
		if d := at.Sub(parseTime(r.CreatedAt)); d.Abs() < time.Second {
			action = "created"
		}
		events = append(events, vendors.ProviderEvent{
			ID: fmt.Sprintf("%s-%s-%s-%d", id, r.ID, action, at.Unix()), Schema: eventSchema,
			Provider: id, Account: t.account, Kind: "item", Action: action,
			Subject: event.SubjectRef{Kind: "project", Ref: ref}, At: at, Summary: &vendors.EventSummary{Title: *r.Name},
		})
	}
	marks[p.ID] = newest
	return events
}
