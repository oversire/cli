package usage

import (
	"context"
	"fmt"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/tracker/source"
)

// The body of POST /v1/events/links. The app sends the parent of each item after a tracker poll. The daemon sets
// parentItem on the old rows again.
//
//contract:event
type ItemLinks struct {
	Links []source.ItemLink `json:"links" contract:"maxItems=2000"`
}

// SetLinks keeps the parent of each item and sets parent_item again on the old rows of the item.
// An empty parent clears it. It gives the number of event rows that changed.
func (e *Events) SetLinks(ctx context.Context, links []source.ItemLink) (int, error) {
	list := make([]event.Link, len(links))
	var items []string
	for i, l := range links {
		list[i] = event.Link{Item: l.Item, Parent: l.Parent}
		if item := event.UpperKey(l.Item); item != "" && item != event.UpperKey(l.Parent) {
			items = append(items, item)
		}
	}
	changed, moved, err := e.log.SetLinks(ctx, list)
	if err != nil {
		return 0, fmt.Errorf("events: %w", err)
	}
	if err := e.rows.Relink(ctx, items, moved); err != nil {
		return changed, fmt.Errorf("events: set links: %w", err)
	}
	return changed, nil
}
