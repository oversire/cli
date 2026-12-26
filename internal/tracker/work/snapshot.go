package work

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
)

// Snap is a loaded project with the rules of the Swift ProjectSnapshot.
type Snap struct {
	source.ProjectSnapshot
	categories source.Categories // the user set these
}

func (s Snap) Option(id string) (source.StatusOption, bool) {
	n := slices.IndexFunc(s.StatusOptions, func(o source.StatusOption) bool { return o.ID == id })
	if n < 0 {
		return source.StatusOption{}, false
	}
	return s.StatusOptions[n], true
}

func (s Snap) category(o source.StatusOption) source.StatusCategory {
	return cmp.Or(s.categories[o.ID], o.Category())
}

// Group gives the category of a status id. An unknown status is todo.
func (s Snap) Group(statusID string) source.StatusCategory {
	if o, ok := s.Option(statusID); ok {
		return s.category(o)
	}
	return source.StatusTodo
}

// Closed tells that the status is in the done category.
func (s Snap) Closed(statusID string) bool {
	o, ok := s.Option(statusID)
	return ok && s.category(o) == source.StatusDone
}

func (s Snap) item(id string) (source.Item, bool) {
	n := slices.IndexFunc(s.Items, func(i source.Item) bool { return i.ID == id })
	if n < 0 {
		return source.Item{}, false
	}
	return s.Items[n], true
}

// Children gives the loaded direct sub-items, sorted.
func (s Snap) Children(id string) []source.Item {
	var out []source.Item
	for _, i := range s.Items {
		if i.ParentID == id {
			out = append(out, i)
		}
	}
	return s.sorted(out)
}

// SubProgress counts the direct sub-items, also those that only the index has. below is OpenBelow.
func (s Snap) SubProgress(id string, below map[string]bool) (done, total int) {
	states := map[string]string{}
	for _, i := range s.Index {
		if i.ParentID == id {
			states[i.ID] = i.StateID
		}
	}
	for _, i := range s.Items {
		if i.ParentID == id {
			states[i.ID] = i.StatusOptionID
		}
	}
	for kid, status := range states {
		if s.Closed(status) && !below[kid] {
			done++
		}
	}
	return done, len(states)
}

// OpenBelow gives the ids of the items with an open sub-item at some level, also one that is only in the index.
func (s Snap) OpenBelow() map[string]bool {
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

// named finds a status by id, by name, or by category word: todo, progress, review, blocked or done.
func (s Snap) named(word string) (source.StatusOption, bool) {
	if o, ok := findOption(s.StatusOptions, word); ok {
		return o, true
	}
	switch strings.ToLower(word) {
	case "todo":
		return s.first("unstarted", source.StatusTodo)
	case "progress":
		return s.first("started", source.StatusProgress)
	case "review":
		return s.first("", source.StatusReview)
	case "blocked":
		return s.first("", source.StatusBlocked)
	case "done":
		return s.first("completed", source.StatusDone)
	}
	return source.StatusOption{}, false
}

// first gives the first status of the tracker group, else of the category.
func (s Snap) first(group string, category source.StatusCategory) (source.StatusOption, bool) {
	n := slices.IndexFunc(s.StatusOptions, func(o source.StatusOption) bool { return group != "" && o.Group == group })
	if n < 0 {
		n = slices.IndexFunc(s.StatusOptions, func(o source.StatusOption) bool { return s.category(o) == category })
	}
	if n < 0 {
		return source.StatusOption{}, false
	}
	return s.StatusOptions[n], true
}

// ref gives the ref of an item of the project, also of one that is only in the index. Such an item has no URL of its
// own: the tracker writes by id.
func (s Snap) ref(id, url string) session.ItemRef {
	if i, ok := s.item(id); ok {
		return i.Ref(s.Summary.Ref)
	}
	ref := session.ItemRef{Project: s.Summary.Ref, ID: id, URL: url}
	if n := slices.IndexFunc(s.Index, func(i source.ItemStub) bool { return i.ID == id }); n >= 0 {
		ref.Key = s.Index[n].Key
	}
	return ref
}

// OpenDescendants gives the ids of the open sub-items at all levels, a parent before its sub-items.
func (s Snap) OpenDescendants(id string) []string {
	type kid struct{ id, status string }
	kids, seen := map[string][]kid{}, map[string]bool{}
	add := func(id, parent, status string) {
		if !seen[id] && parent != "" {
			kids[parent] = append(kids[parent], kid{id, status})
		}
		seen[id] = true
	}
	for _, i := range s.Items {
		add(i.ID, i.ParentID, i.StatusOptionID)
	}
	for _, i := range s.Index {
		add(i.ID, i.ParentID, i.StateID)
	}
	var out []string
	visited := map[string]bool{id: true}
	var walk func(string)
	walk = func(parent string) {
		for _, k := range kids[parent] {
			if visited[k.id] { // bad data can hold a cycle
				continue
			}
			visited[k.id] = true
			if !s.Closed(k.status) {
				out = append(out, k.id)
			}
			walk(k.id)
		}
	}
	walk(id)
	return out
}

// CloseRefusal tells why the status must not go on the item: it closes a parent with open sub-items. "" permits it.
func (s Snap) CloseRefusal(id, statusID string) string {
	n := len(s.OpenDescendants(id))
	if n == 0 || !s.Closed(statusID) {
		return ""
	}
	item, _ := s.item(id)
	if n == 1 {
		return item.Key + " has 1 open sub-item. Close it first."
	}
	return fmt.Sprintf("%s has %d open sub-items. Close them first.", item.Key, n)
}

// Finished tells that the item is closed, and all its sub-items at all levels are closed. below is OpenBelow.
func (s Snap) Finished(item source.Item, below map[string]bool) bool {
	return s.Closed(item.StatusOptionID) && !below[item.ID]
}

// Sorted gives the loaded items in the page order: status, priority, then title with no case.
func (s Snap) Sorted() []source.Item { return s.sorted(slices.Clone(s.Items)) }

func (s Snap) sorted(list []source.Item) []source.Item {
	// The most active category first. In todo, the backlog group goes last.
	ranks := map[source.StatusCategory]int{source.StatusBlocked: 0, source.StatusReview: 2, source.StatusProgress: 4, source.StatusTodo: 6, source.StatusDone: 8}
	rank := map[string]int{}
	for _, o := range s.StatusOptions {
		c := s.category(o)
		rank[o.ID] = ranks[c]
		if c == source.StatusTodo && o.Group == "backlog" {
			rank[o.ID]++
		}
	}
	of := func(i source.Item) int {
		if r, ok := rank[i.StatusOptionID]; ok {
			return r
		}
		return ranks[source.StatusTodo]
	}
	priority := func(i source.Item) int {
		n := slices.IndexFunc(source.Priorities, func(o source.StatusOption) bool { return o.Name == i.Fields[source.FieldPriority] })
		if n < 0 {
			return len(source.Priorities)
		}
		return n
	}
	slices.SortStableFunc(list, func(a, b source.Item) int {
		return cmp.Or(cmp.Compare(of(a), of(b)), cmp.Compare(priority(a), priority(b)),
			strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)))
	})
	return list
}
