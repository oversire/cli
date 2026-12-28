package work

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
)

// changeItem changes one item of s, which has its own lists. The index holds the items past the limit: the guard of a
// parent and the counts of an epic read them.
func changeItem(s *source.ProjectSnapshot, itemID string, change func(*source.Item)) {
	for n := range s.Items {
		if i := &s.Items[n]; i.ID == itemID {
			i.Fields = maps.Clone(i.Fields)
			change(i)
		}
	}
	for n, x := range s.Index {
		if x.ID == itemID {
			i := source.Item{ID: x.ID, ParentID: x.ParentID, EpicID: x.EpicID, StatusOptionID: x.StateID, Fields: map[string]string{}}
			change(&i)
			s.Index[n].ParentID, s.Index[n].EpicID, s.Index[n].StateID = i.ParentID, i.EpicID, i.StatusOptionID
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
		if c.Op.SetEpic {
			i.EpicID = c.Op.Epic.ID
		}
	}
}

// patchEpic puts the fields of a patch on an epic.
func patchEpic(e *source.Epic, p source.EpicPatch) {
	put(&e.Title, p.Title)
	put(&e.Goal, p.Goal)
	put(&e.Lead, p.Lead)
	put(&e.State, p.State)
	put(&e.StartDate, p.StartDate)
	put(&e.TargetDate, p.TargetDate)
}

// put writes a field of a patch.
func put[T any](to *T, v *T) {
	if v != nil {
		*to = *v
	}
}

// shownEpic puts the change of an epic on the epics of s, which has its own list.
func (c change) shownEpic(s *source.ProjectSnapshot) {
	for n := range s.Epics {
		if e := &s.Epics[n]; e.ID == c.Op.Epic.ID {
			if c.Op.EditEpic != nil {
				patchEpic(e, *c.Op.EditEpic)
			}
			if c.Op.Post != nil && c.Op.Post.Health != "" {
				e.Health = c.Op.Post.Health
			}
		}
	}
}

// triaged tells that the change takes an item out of the intake.
func (c change) triaged() bool {
	return c.Op.Triage != nil && c.Op.Triage.Kind != "update" && c.Op.Triage.Kind != "pending"
}

// intake gives the items of list that no waiting change takes out of the intake.
func (b *Board) intake(p session.ProjectRef, list []source.IntakeItem) []source.IntakeItem {
	key := p.StoreKey()
	for _, c := range b.o.Outbox.changes(func(c *change) bool { return !c.Refused && c.triaged() && c.Op.Item.Project.StoreKey() == key }) {
		list = slices.DeleteFunc(slices.Clone(list), func(i source.IntakeItem) bool { return i.ID == c.Op.Intake.ID })
	}
	return list
}

// withUnsent puts the changes that the tracker does not have on a copy of s, oldest first.
func (b *Board) withUnsent(key string, s source.ProjectSnapshot) source.ProjectSnapshot {
	list := b.o.Outbox.changes(func(c *change) bool { return !c.Refused && c.Op.Item.Project.StoreKey() == key })
	if len(list) == 0 {
		return s
	}
	s = cloned(s)
	before := s
	before.Items, before.Index = slices.Clone(s.Items), slices.Clone(s.Index)
	tracker := b.o.Vendors.Name(s.Summary.Ref.Account.Provider)
	moved := false
	for _, c := range list {
		switch {
		case c.Op.Triage != nil:
		case c.Op.EditEpic != nil || c.Op.Post != nil:
			c.shownEpic(&s)
		default:
			shown := c.shown(s.Me)
			changeItem(&s, c.Op.Item.ID, func(i *source.Item) {
				i.Unsent = tracker
				shown(i)
			})
			moved = moved || c.Op.SetEpic
		}
	}
	s.Intake = b.intake(s.Summary.Ref, s.Intake)
	if moved {
		b.recount(before, &s)
	}
	return s
}

// recount moves the counts that the tracker gave for its epics with the items that changed their epic.
func (b *Board) recount(before source.ProjectSnapshot, s *source.ProjectSnapshot) {
	set := b.o.Settings.Now()
	was, is := WithCategories(before, set), WithCategories(*s, set)
	for n := range s.Epics {
		if e := &s.Epics[n]; e.Counts != nil {
			old, now, counts := was.count(e.ID), is.count(e.ID), *e.Counts
			// The counts of a tracker can be older than its items.
			counts.Total = max(0, counts.Total+now.total-old.total)
			counts.Done = max(0, counts.Done+now.done-old.done)
			counts.InProgress = max(0, counts.InProgress+now.started-old.started)
			e.Counts = &counts
		}
	}
}

// field is a thing that a change can write. on: this change writes it.
type field struct {
	name string
	on   bool
}

// fields gives each thing that a change can write, in the order of Unsent.Fields.
func (c change) fields() []field {
	p, e := cmp.Or(c.Op.Patch, &source.ItemPatch{}), cmp.Or(c.Op.EditEpic, &source.EpicPatch{})
	post := cmp.Or(c.Op.Post, &source.EpicPost{})
	return []field{
		{"status", p.Status != nil}, {"priority", p.Priority != nil}, {"assignees", p.Assignees != nil || c.Op.AssignMe},
		{"labels", p.Labels != nil}, {"title", p.Title != nil || e.Title != nil}, {"goal", e.Goal != nil}, {"state", e.State != nil},
		{"body", p.BodyMarkdown != nil}, {"parent", p.Parent != nil}, {"targetDate", e.TargetDate != nil},
		{"startDate", p.StartDate != nil || e.StartDate != nil}, {"dueDate", p.DueDate != nil}, {"estimate", p.Estimate != nil},
		{"relations", c.Op.Relate != nil}, {"links", c.Op.Link != nil}, {"files", c.Op.File != nil}, {"epic", c.Op.SetEpic},
		{"lead", e.Lead != nil}, {"health", post.Health != ""}, {"note", post.Body != ""}, {"comment", c.Op.Comment != nil},
	}
}

func (c change) writes(name string) bool { return slices.Contains(c.fields(), field{name, true}) }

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
	op := c.Op
	switch {
	case op.Triage != nil:
		return triageWord(op.Triage.Kind)
	case op.Relate != nil:
		kinds := map[source.RelationKind]string{source.RelBlockedBy: "blocked by ", source.RelBlocks: "blocks ",
			source.RelRelatesTo: "relates to ", source.RelDuplicate: "duplicate of "}
		var out []string
		for _, r := range op.Relate.Add {
			out = append(out, kinds[r.Kind]+r.Item.Key)
		}
		for _, r := range op.Relate.Remove {
			out = append(out, "remove "+kinds[r.Kind]+r.Item.Key)
		}
		return strings.Join(out, ", ")
	case op.Link != nil:
		return "link " + op.Link.URL
	case op.File != nil:
		return "file " + op.File.Name
	case op.SetEpic:
		return "epic " + cmp.Or(op.Epic.Title, "None")
	}
	status, priority := c.statusAndPriority(s)
	words := map[string]string{"status": "state to " + status, "priority": "priority to " + priority, "body": "description",
		"startDate": "start date", "dueDate": "due date", "targetDate": "target date"}
	if c.writes("state") {
		words["state"] = "state to " + string(*op.EditEpic.State)
	}
	if c.writes("health") {
		words["health"] = "health to " + strings.ToLower(healthLabel(op.Post.Health))
	}
	var out []string
	for _, f := range c.fields() {
		if f.on {
			out = append(out, cmp.Or(words[f.name], f.name))
		}
	}
	return strings.Join(out, ", ")
}

// back tells what the item or the epic has in place of a refused change, or "". waiting are the fields that a later
// change writes.
func (c change) back(s Snap, itemID string, waiting []string) string {
	var out []string
	add := func(field, words, now, refused string) {
		if c.writes(field) && !slices.Contains(waiting, field) && now != "" && now != refused {
			out = append(out, "The "+words+" "+now+" again.")
		}
	}
	title := func(epicID string) string {
		for _, e := range s.Epics {
			if e.ID == epicID {
				return e.Title
			}
		}
		return "None"
	}
	if i, ok := s.item(itemID); ok {
		status, priority := c.statusAndPriority(s)
		o, _ := s.Option(i.StatusOptionID)
		add("status", "state is", o.Name, status)
		add("priority", "priority is", cmp.Or(i.Fields[source.FieldPriority], "None"), priority)
		add("assignees", "assignees are", strings.Join(i.Assignees, ", "), strings.Join(c.Assignees, ", "))
		add("labels", "labels are", strings.Join(i.Labels, ", "), strings.Join(c.Labels, ", "))
		add("epic", "epic is", title(i.EpicID), cmp.Or(c.Op.Epic.Title, "None"))
	} else if c.writes("state") {
		for _, e := range s.Epics {
			if e.ID == c.Op.Epic.ID {
				add("state", "state is", string(e.State), string(*c.Op.EditEpic.State))
			}
		}
	}
	return strings.Join(out, " ")
}

// unsentOf gives the mark of an item, or of an epic by epicThing, for a read. Nil: the tracker has each change.
func (b *Board) unsentOf(s Snap, itemID string) *Unsent {
	list := b.o.Outbox.of(itemKey(s.Summary.Ref, itemID))
	if len(list) == 0 {
		return nil
	}
	out := &Unsent{Tracker: b.o.Vendors.Name(s.Summary.Ref.Account.Provider)}
	waiting := slices.DeleteFunc(slices.Clone(list), func(c change) bool { return c.Refused })
	for _, f := range (change{}).fields() {
		if f.name != "comment" && slices.ContainsFunc(waiting, func(c change) bool { return c.writes(f.name) }) {
			out.Fields = append(out.Fields, f.name)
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
	if out.Count == 0 && out.Refused == nil { // for example, a change in the intake
		return nil
	}
	return out
}

// unsentParts gives the links and the files of an item with those that its tracker does not have.
func (b *Board) unsentParts(it Item, links []string, files []ItemAttachment) ([]string, []ItemAttachment) {
	for _, c := range b.o.Outbox.of(itemKey(it.Project.Summary.Ref, it.Item.ID)) {
		switch {
		case c.Refused:
		case c.Op.Link != nil:
			if !slices.Contains(links, c.Op.Link.URL) {
				links = append(slices.Clip(links), c.Op.Link.URL)
			}
		case c.Op.File != nil:
			f := c.Op.File
			if !slices.ContainsFunc(files, func(a ItemAttachment) bool { return a.Name == f.Name && a.Size == int64(c.Size) }) {
				files = append(slices.Clip(files), ItemAttachment{ID: c.ID, Name: f.Name, Size: int64(c.Size), MimeType: f.MimeType,
					At: Stamp(c.At), URL: "/v1/item-files/" + c.ID + "?key=" + url.QueryEscape(it.Item.Key)})
			}
		}
	}
	return links, files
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
			label := map[string]string{"body": "Description", "startDate": "Start date", "dueDate": "Due date",
				"targetDate": "Target date"}[f]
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
