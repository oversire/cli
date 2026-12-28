package work

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/tracker/source"
)

// changeItem changes one item of s, which has its own lists. The index holds the items past the limit: the guard of a
// parent counts them.
func changeItem(s *source.ProjectSnapshot, itemID string, change func(*source.Item)) {
	for n := range s.Items {
		if i := &s.Items[n]; i.ID == itemID {
			i.Fields = maps.Clone(i.Fields)
			change(i)
		}
	}
	for n, x := range s.Index {
		if x.ID == itemID {
			i := source.Item{ID: x.ID, ParentID: x.ParentID, StatusOptionID: x.StateID, Fields: map[string]string{}}
			change(&i)
			s.Index[n].ParentID, s.Index[n].StateID = i.ParentID, i.StatusOptionID
		}
	}
}

// shown puts the change on an item as the tracker will have it. me is the name of the user at the tracker.
func (c change) shown(me string) func(*source.Item) {
	return func(i *source.Item) {
		if p := c.Op.Patch; p != nil {
			patched(*p)(i)
			if p.Labels != nil {
				i.Labels = c.Labels
			}
			if p.Assignees != nil {
				i.Assignees = c.Assignees
			}
		}
		if c.Op.AssignMe && me != "" && !slices.Contains(i.Assignees, me) {
			i.Assignees = append(slices.Clone(i.Assignees), me)
		}
	}
}

// withUnsent puts the changes that the tracker does not have on a copy of s, oldest first.
func (b *Board) withUnsent(key string, s source.ProjectSnapshot) source.ProjectSnapshot {
	list := b.o.Outbox.changes(func(c *change) bool { return !c.Refused && c.Op.Item.Project.StoreKey() == key })
	if len(list) == 0 {
		return s
	}
	s = cloned(s)
	tracker := b.o.Vendors.Name(s.Summary.Ref.Account.Provider)
	for _, c := range list {
		shown := c.shown(s.Me)
		changeItem(&s, c.Op.Item.ID, func(i *source.Item) {
			i.Unsent = tracker
			shown(i)
		})
	}
	return s
}

// fieldNames gives the things that a change can write, in the order of Unsent.Fields.
func fieldNames() []string {
	return []string{"status", "priority", "assignees", "labels", "title", "body", "parent", "startDate", "dueDate", "estimate", "comment"}
}

func (c change) writes(field string) bool {
	p := cmp.Or(c.Op.Patch, &source.ItemPatch{})
	switch field {
	case "status":
		return p.Status != nil
	case "priority":
		return p.Priority != nil
	case "assignees":
		return p.Assignees != nil || c.Op.AssignMe
	case "labels":
		return p.Labels != nil
	case "title":
		return p.Title != nil
	case "body":
		return p.BodyMarkdown != nil
	case "parent":
		return p.Parent != nil
	case "startDate":
		return p.StartDate != nil
	case "dueDate":
		return p.DueDate != nil
	case "estimate":
		return p.Estimate != nil
	}
	return c.Op.Comment != nil
}

// statusAndPriority gives the names of the status and the priority that the change writes, or "".
func (c change) statusAndPriority(s Snap) (status, priority string) {
	p := cmp.Or(c.Op.Patch, &source.ItemPatch{})
	if p.Status != nil {
		o, _ := s.Option(*p.Status)
		status = cmp.Or(o.Name, *p.Status)
	}
	if p.Priority != nil {
		o, _ := findOption(source.Priorities, *p.Priority)
		priority = cmp.Or(o.Name, *p.Priority)
	}
	return status, priority
}

// said names the change in a refusal, for example "state to Done".
func (c change) said(s Snap) string {
	status, priority := c.statusAndPriority(s)
	words := map[string]string{"status": "state to " + status, "priority": "priority to " + priority, "body": "description",
		"startDate": "start date", "dueDate": "due date"}
	var out []string
	for _, f := range fieldNames() {
		if c.writes(f) {
			out = append(out, cmp.Or(words[f], f))
		}
	}
	return strings.Join(out, ", ")
}

// back tells what the item has in place of a refused change, or "". waiting are the fields that a later change writes.
func (c change) back(s Snap, itemID string, waiting []string) string {
	i, ok := s.item(itemID)
	if !ok {
		return ""
	}
	status, priority := c.statusAndPriority(s)
	o, _ := s.Option(i.StatusOptionID)
	var out []string
	add := func(field, words, now, refused string) {
		if c.writes(field) && !slices.Contains(waiting, field) && now != "" && now != refused {
			out = append(out, "The "+words+" "+now+" again.")
		}
	}
	add("status", "state is", o.Name, status)
	add("priority", "priority is", cmp.Or(i.Fields[source.FieldPriority], "None"), priority)
	add("assignees", "assignees are", strings.Join(i.Assignees, ", "), strings.Join(c.Assignees, ", "))
	add("labels", "labels are", strings.Join(i.Labels, ", "), strings.Join(c.Labels, ", "))
	return strings.Join(out, " ")
}

// unsentOf gives the mark of an item for a read. Nil: the tracker has each change.
func (b *Board) unsentOf(s Snap, itemID string) *Unsent {
	list := b.o.Outbox.of(itemKey(s.Summary.Ref, itemID))
	if len(list) == 0 {
		return nil
	}
	out := &Unsent{Tracker: b.o.Vendors.Name(s.Summary.Ref.Account.Provider)}
	waiting := slices.DeleteFunc(slices.Clone(list), func(c change) bool { return c.Refused })
	for _, f := range fieldNames() {
		if f != "comment" && slices.ContainsFunc(waiting, func(c change) bool { return c.writes(f) }) {
			out.Fields = append(out.Fields, f)
		}
	}
	for _, c := range waiting {
		if c.Op.Comment != nil {
			out.Comments++
		}
	}
	out.Count = len(out.Fields) + out.Comments
	if len(waiting) > 0 {
		head := waiting[0]
		out.Since, out.NextTry, out.Reason = Stamp(head.At), Stamp(head.NextTry), head.Reason
	}
	for _, c := range list {
		if c.Refused {
			out.Refused = append(out.Refused, RefusedChange{ID: c.ID, Text: c.said(s), Now: c.back(s, itemID, out.Fields),
				Reason: c.Reason, At: Stamp(c.RefusedAt)})
		}
	}
	return out
}

// unsentComments gives the comments of an item that its tracker does not have.
func (b *Board) unsentComments(s Snap, i source.Item) []source.Comment {
	var out []source.Comment
	for _, c := range b.o.Outbox.of(itemKey(s.Summary.Ref, i.ID)) {
		if c.Op.Comment == nil || c.Refused {
			continue
		}
		x := source.Comment{ID: c.ID, Author: s.Me, CreatedAt: c.At, Body: *c.Op.Comment, URL: i.URL}
		if c.Who.Type == event.ActorAgent {
			x.Agent = cmp.Or(c.Who.Name, "agent")
		}
		out = append(out, x)
	}
	return out
}

// unsentText is the end of item.markdown: what the tracker does not have. "": it has all.
func (b *Board) unsentText(s Snap, itemID string) string {
	u := b.unsentOf(s, itemID)
	if u == nil {
		return ""
	}
	var lines []string
	if u.Count > 0 {
		var what []string
		for _, f := range u.Fields {
			label := map[string]string{"body": "Description", "startDate": "Start date", "dueDate": "Due date"}[f]
			what = append(what, cmp.Or(label, strings.ToUpper(f[:1])+f[1:]))
		}
		switch {
		case u.Comments == 1:
			what = append(what, "1 comment")
		case u.Comments > 1:
			what = append(what, fmt.Sprintf("%d comments", u.Comments))
		}
		line := "Not in " + u.Tracker + " yet: " + strings.Join(what, ", ") + "."
		if at, err := time.Parse(time.RFC3339, u.Since); err == nil {
			line += " Since " + at.Local().Format("15:04") + "."
		}
		if at, err := time.Parse(time.RFC3339, u.NextTry); err == nil && at.After(b.o.Now()) {
			line += " Next try in " + fleet.OfflineFor(at.Sub(b.o.Now()).Round(time.Second)) + "."
		}
		var ids []string
		for _, c := range b.o.Outbox.of(itemKey(s.Summary.Ref, itemID)) {
			if !c.Refused {
				ids = append(ids, c.ID)
			}
		}
		lines = append(lines, line+" Change ids: "+strings.Join(ids, ", ")+".")
	}
	for _, r := range u.Refused {
		lines = append(lines, fmt.Sprintf("%s refused a change: %s. \"%s\" Change id: %s.", u.Tracker, r.Text, r.Reason, r.ID))
	}
	return "\n" + strings.Join(lines, "\n") + "\n"
}
