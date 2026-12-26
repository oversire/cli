package events

import (
	"context"
	"fmt"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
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
	usage, err := s.linkTelemetry(ctx, items)
	if err != nil {
		return changed, fmt.Errorf("events: set links: %w", err)
	}
	if moved || usage > 0 {
		s.usageChanged()
	}
	return changed, nil
}

// linkTelemetry gives the usage rows and the spans of the items the parent that core.db has now. It also repairs
// the rows after a stop between the two files. It gives the number of usage rows that changed.
func (s *UsageStore) linkTelemetry(ctx context.Context, items []string) (usage int, err error) {
	err = s.telemetry.Tx(ctx, func(tx *store.Tx) error {
		parents, err := s.log.Parents(tx.Context(), items)
		if err != nil {
			return err
		}
		for _, item := range items {
			parent := null(parents[item])
			res, err := tx.ExecContext(tx.Context(), "UPDATE usage SET parent_item = ? WHERE item = ? AND parent_item IS NOT ?", parent, item, parent)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			usage += int(n)
			if _, err := tx.ExecContext(tx.Context(), "UPDATE spans SET parent_item = ? WHERE item = ? AND parent_item IS NOT ?", parent, item, parent); err != nil {
				return err
			}
		}
		return nil
	})
	return usage, err
}

// Parent gives the parent of item from item_links.
func (s *Store) Parent(ctx context.Context, item string) string {
	parents, err := s.log.Parents(ctx, []string{item})
	if err != nil {
		return ""
	}
	return parents[event.UpperKey(item)]
}
