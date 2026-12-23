package docs

import (
	"cmp"
	"time"

	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
)

// Activity is the port of the feed lines of ProjectStore.absorb. items holds also the removed items of ds.
// at is the FetchedAt of the read: with another time the app cannot mark its own change as read.
// away (a long time since the last read) gives one line for the project.
func Activity(p provider.Project, items []provider.Item, ds []poll.ItemDiff, at time.Time, away bool) []provider.ActivityEntry {
	key := p.Ref.StoreKey()
	if away {
		moved := map[string]bool{}
		for _, d := range ds {
			if d.Change.Kind != "removed" {
				moved[d.ItemID] = true
			}
		}
		if len(moved) == 0 {
			return nil
		}
		e := provider.NewActivityEntry(key, "", provider.ItemChange{Kind: "away", Items: len(moved)}, "", p.URL, at)
		e.Title = p.Title
		return []provider.ActivityEntry{e}
	}
	byID := map[string]provider.Item{}
	for _, i := range items {
		byID[i.ID] = i
	}
	var out []provider.ActivityEntry
	for _, d := range ds {
		item := byID[d.ItemID]
		var actor string
		switch d.Change.Kind {
		case "added":
			actor = item.Author
		case "comments":
			if d.Change.Last != nil {
				actor = d.Change.Last.Author
			}
		case "mention":
			if item.LastComment != nil {
				actor = item.LastComment.Author
			}
			actor = cmp.Or(actor, item.Author)
		default:
			actor = item.UpdatedBy
		}
		e := provider.NewActivityEntry(key, d.ItemID, d.Change, actor, cmp.Or(item.URL, p.URL), at)
		e.ItemKey, e.Title = item.Key, item.Title
		out = append(out, e)
	}
	return out
}
