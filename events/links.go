package events

import (
	"context"
	"fmt"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/wire"
)

// SetLinks keeps the parent of each item and sets parent_item again on the old rows of the item.
// An empty parent clears it. It gives the number of event rows that changed.
func (s *Store) SetLinks(ctx context.Context, links []wire.ItemLink) (int, error) {
	list := make([]event.Link, len(links))
	var items []string
	for i, l := range links {
		list[i] = event.Link{Item: l.Item, Parent: l.Parent}
		if item := event.UpperKey(l.Item); item != "" && item != event.UpperKey(l.Parent) {
			items = append(items, item)
		}
	}
	changed, moved, err := s.log.SetLinks(ctx, list)
	if err != nil {
		return 0, fmt.Errorf("events: %w", err)
	}
	if err := s.rows.Relink(ctx, items, moved); err != nil {
		return changed, fmt.Errorf("events: set links: %w", err)
	}
	return changed, nil
}

// Parent gives the parent of item from item_links.
func (s *Store) Parent(ctx context.Context, item string) string {
	parents, err := s.log.Parents(ctx, []string{item})
	if err != nil {
		return ""
	}
	return parents[event.UpperKey(item)]
}
