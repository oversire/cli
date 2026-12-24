package work

import (
	"cmp"
	"slices"
	"strings"

	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
)

// Snap is a loaded project with the rules of the Swift ProjectSnapshot.
type Snap struct {
	docs.ProjectSnapshot
	categories poll.Categories // the user set these
}

func (s Snap) option(id string) (provider.StatusOption, bool) {
	n := slices.IndexFunc(s.StatusOptions, func(o provider.StatusOption) bool { return o.ID == id })
	if n < 0 {
		return provider.StatusOption{}, false
	}
	return s.StatusOptions[n], true
}

func (s Snap) category(o provider.StatusOption) provider.StatusCategory {
	return cmp.Or(s.categories[o.ID], o.Category())
}

// group gives the category of a status id. An unknown status is todo.
func (s Snap) group(statusID string) provider.StatusCategory {
	if o, ok := s.option(statusID); ok {
		return s.category(o)
	}
	return provider.StatusTodo
}

// Closed tells that the status is in the done category.
func (s Snap) Closed(statusID string) bool {
	o, ok := s.option(statusID)
	return ok && s.category(o) == provider.StatusDone
}

func (s Snap) item(id string) (provider.Item, bool) {
	n := slices.IndexFunc(s.Items, func(i provider.Item) bool { return i.ID == id })
	if n < 0 {
		return provider.Item{}, false
	}
	return s.Items[n], true
}

// Children gives the loaded direct sub-items, sorted.
func (s Snap) Children(id string) []provider.Item {
	var out []provider.Item
	for _, i := range s.Items {
		if i.ParentID == id {
			out = append(out, i)
		}
	}
	return s.sorted(out)
}

// openBelow gives the ids of the items with an open sub-item at some level, also one that is only in the index.
func (s Snap) openBelow() map[string]bool {
	parent, open := map[string]string{}, []string{}
	add := func(id, p, status string) {
		if _, ok := parent[id]; ok {
			return
		}
		parent[id] = p
		if !s.Closed(status) {
			open = append(open, id)
		}
	}
	for _, i := range s.Items {
		add(i.ID, i.ParentID, i.StatusOptionID)
	}
	for _, i := range s.Index {
		add(i.ID, i.ParentID, i.StateID)
	}
	below := map[string]bool{}
	for _, id := range open {
		for p := parent[id]; p != "" && !below[p]; p = parent[p] { // a mark also ends a cycle in bad data
			below[p] = true
		}
	}
	return below
}

// finished tells that the item is closed, and all its sub-items at all levels are closed. below is openBelow.
func (s Snap) finished(item provider.Item, below map[string]bool) bool {
	return s.Closed(item.StatusOptionID) && !below[item.ID]
}

// Sorted gives the loaded items in the page order: status, priority, then title with no case.
func (s Snap) Sorted() []provider.Item { return s.sorted(slices.Clone(s.Items)) }

func (s Snap) sorted(list []provider.Item) []provider.Item {
	// The most active category first. In todo, the backlog group goes last.
	ranks := map[provider.StatusCategory]int{provider.StatusBlocked: 0, provider.StatusReview: 2, provider.StatusProgress: 4, provider.StatusTodo: 6, provider.StatusDone: 8}
	rank := map[string]int{}
	for _, o := range s.StatusOptions {
		c := s.category(o)
		rank[o.ID] = ranks[c]
		if c == provider.StatusTodo && o.Group == "backlog" {
			rank[o.ID]++
		}
	}
	of := func(i provider.Item) int {
		if r, ok := rank[i.StatusOptionID]; ok {
			return r
		}
		return ranks[provider.StatusTodo]
	}
	priority := func(i provider.Item) int {
		n := slices.IndexFunc(provider.Priorities, func(o provider.StatusOption) bool { return o.Name == i.Fields[provider.FieldPriority] })
		if n < 0 {
			return len(provider.Priorities)
		}
		return n
	}
	slices.SortStableFunc(list, func(a, b provider.Item) int {
		return cmp.Or(cmp.Compare(of(a), of(b)), cmp.Compare(priority(a), priority(b)),
			strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)))
	})
	return list
}
