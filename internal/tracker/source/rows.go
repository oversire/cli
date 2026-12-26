package source

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

// The rows of the provider events. The ids are those of ProviderEvents.swift, so a webhook, the app and the daemon
// give the same id for the same change.

type payload = map[string]any

// markOf gives the newest mark of an item or an epic.
func markOf(marks []vendors.VendorMark, kind, id string) (vendors.VendorMark, bool) {
	for _, m := range slices.Backward(marks) {
		if m.Kind == kind && m.ID == id {
			return m, true
		}
	}
	return vendors.VendorMark{}, false
}

// rowList collects the rows of one read.
type rowList struct {
	c       vendors.RowContext
	vendor  string
	project string
	marks   []vendors.VendorMark
	out     []event.Draft
}

func (r TrackerRead) rowList(c vendors.RowContext, marks []vendors.VendorMark) rowList {
	return rowList{c: c, vendor: r.Summary.Ref.Account.Provider, project: strings.ToLower(r.Summary.Identifier), marks: marks}
}

// push adds one row and gives it.
func (l *rowList) push(id string, at time.Time, kind string, actorType event.ActorType, actor, summary string, p payload) *event.Draft {
	d := l.c.Draft(id, at, kind, actorType, actor, summary, p)
	d.Project, d.Provider = l.project, l.vendor
	l.out = append(l.out, d)
	return &l.out[len(l.out)-1]
}

// item adds one row of an item. user "": the tracker does not name who did it.
func (l *rowList) item(kind, id, itemID, user string, at time.Time, summary string, p payload) *event.Draft {
	actorType, actor := event.ActorHuman, user
	if actor == "" {
		actorType, actor = event.ActorProvider, l.vendor
	}
	if m, ok := markOf(l.marks, "item", itemID); ok && m.ActorType != event.ActorHuman && (m.ActorType != event.ActorSystem || kind == "item.state_changed") {
		actorType, actor = m.ActorType, cmp.Or(m.Actor, string(m.ActorType))
	}
	return l.push(id, at, kind, actorType, actor, summary, p)
}

// change adds one row of the item as the read has it now.
func (l *rowList) change(kind, suffix string, i Item, user, summary string, p payload) {
	l.item(kind, l.vendor+":"+i.ID+":"+suffix, i.ID, user, i.UpdatedAt, summary, p).Item = i.Key
}

func (l *rowList) created(r TrackerRead, i Item) {
	p := payload{"title": i.Title}
	if o, ok := r.option(i.StatusOptionID); ok {
		p["state"] = o.Name
	}
	l.change("item.created", "created", i, i.Author, i.Title, p)
}

func (l *rowList) stateChanged(r TrackerRead, i Item, ch ItemChange) {
	written := slices.ContainsFunc(l.marks, func(m vendors.VendorMark) bool {
		return m.Kind == "item" && m.ID == i.ID && m.Status != "" && m.Status == i.StatusOptionID
	})
	if written || ch.To == "" {
		return
	}
	p := payload{"to": ch.To}
	if ch.From != "" {
		p["from"] = ch.From
	}
	if o, ok := r.option(i.StatusOptionID); ok && o.Group != "" {
		p["group"] = o.Group
	}
	l.change("item.state_changed", "state:"+cmp.Or(i.StatusOptionID, ch.To)+":"+millis(i.UpdatedAt), i, i.UpdatedBy, cmp.Or(ch.From, "None")+" → "+ch.To, p)
}

func (l *rowList) commented(i Item, last *Comment) {
	if last == nil {
		return
	}
	text := "New comment"
	if lines := strings.FieldsFunc(last.Body, func(r rune) bool { return r == '\n' || r == '\r' }); len(lines) > 0 {
		text = lines[0]
	}
	l.item("comment.created", l.vendor+"-comment:"+last.ID, i.ID, last.Author, last.CreatedAt, text,
		payload{"comment": last.ID, "url": last.URL}).Item = i.Key
}

// updated adds one row for all changed fields of an item.
func (l *rowList) updated(i Item, names []string) {
	slices.Sort(names)
	names = slices.Compact(names)
	l.change("item.updated", "updated:"+millis(i.UpdatedAt), i, i.UpdatedBy, strings.Join(names, ", "), payload{"fields": names[:min(len(names), 20)]})
}

func (l *rowList) intake(old, new []IntakeItem) {
	for _, x := range new {
		if !slices.ContainsFunc(old, func(o IntakeItem) bool { return o.ID == x.ID }) {
			l.item("intake.created", l.vendor+"-intake:"+x.ID+":created", x.WorkItemID, x.Author, x.CreatedAt, x.Name,
				payload{"intake": x.ID, "title": x.Name})
		}
	}
}

func millis(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }

// TrackerRows gives the rows of the changes of one read of a project. An item mark of an agent or the system names
// the actor of its item. A mark with a status drops the state row: the app wrote it.
func TrackerRows(c vendors.RowContext, changes []ItemDiff, old *TrackerRead, new TrackerRead, marks []vendors.VendorMark) []event.Draft {
	l := new.rowList(c, marks)
	byID := new.items()
	fields := map[string][]string{}
	for _, diff := range changes {
		i, ok := byID[diff.ItemID]
		if !ok {
			continue
		}
		switch ch := diff.Change; ch.Kind {
		case "added":
			l.created(new, i)
		case "status":
			l.stateChanged(new, i, ch)
		case "field":
			fields[i.ID] = append(fields[i.ID], ch.Name)
		case "assigned", "unassigned":
			fields[i.ID] = append(fields[i.ID], "Assignees")
		case "comments":
			l.commented(i, ch.Last)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(fields)) {
		l.updated(byID[id], fields[id])
	}
	if old != nil {
		l.intake(old.Intake, new.Intake)
	}
	return l.out
}

func epicByID(list []Epic, id string) (Epic, bool) {
	i := slices.IndexFunc(list, func(e Epic) bool { return e.ID == id })
	if i < 0 {
		return Epic{}, false
	}
	return list[i], true
}

// epicOf gives the epic of each item. The loaded item wins over the index.
func (r TrackerRead) epicOf() map[string]string {
	m := map[string]string{}
	for _, s := range r.Index {
		m[s.ID] = s.EpicID
	}
	for _, i := range r.Items {
		m[i.ID] = i.EpicID
	}
	return m
}

// openItems gives the count of the items of an epic that are not closed.
func (r TrackerRead) openItems(e Epic) int {
	if e.Counts != nil {
		return e.Counts.Total - e.Counts.Done
	}
	status := map[string]string{}
	member := map[string]string{}
	for _, s := range r.Index {
		status[s.ID], member[s.ID] = s.StateID, s.EpicID
	}
	for _, i := range r.Items {
		status[i.ID], member[i.ID] = i.StatusOptionID, i.EpicID
	}
	n := 0
	for id, epic := range member {
		if epic == e.ID && !Categories(nil).done(r, status[id]) {
			n++
		}
	}
	return n
}

// EpicRows gives the rows of the epic changes of one read. With no old epics there are none.
// An item mark names the actor of add and remove, an epic mark that of the other rows. me is the name of the user.
func EpicRows(c vendors.RowContext, old *TrackerRead, new TrackerRead, marks []vendors.VendorMark, me string) []event.Draft {
	if old == nil || old.Epics == nil || new.Epics == nil {
		return nil
	}
	l := epicRows{rowList: new.rowList(c, marks), old: *old, new: new, me: me}
	for _, e := range new.Epics {
		if was, known := epicByID(old.Epics, e.ID); known {
			l.closed(was, e)
			l.health(was, e)
		} else {
			l.created(e)
		}
	}
	l.moved()
	return l.out
}

// epicRows collects the rows of the epic changes between two reads.
type epicRows struct {
	rowList
	old, new TrackerRead
	me       string
}

// add adds one row. The mark of markKind and markID names the actor.
func (l *epicRows) add(kind, id string, at time.Time, markKind, markID, summary string, p payload) *event.Draft {
	actorType, actor := event.ActorProvider, l.vendor
	if m, ok := markOf(l.marks, markKind, markID); ok && (m.ActorType != event.ActorSystem || kind == "epic.closed") {
		switch name := cmp.Or(m.Actor, l.me); {
		case m.ActorType != event.ActorHuman:
			actorType, actor = m.ActorType, cmp.Or(m.Actor, string(m.ActorType))
		case name != "":
			actorType, actor = event.ActorHuman, name
		}
	}
	return l.push(l.vendor+":"+id, at, kind, actorType, actor, summary, p)
}

// epic adds one row of the epic e itself.
func (l *epicRows) epic(e Epic, kind, suffix string, at time.Time, summary string, p payload) {
	l.add(kind, "epic-"+e.ID+":"+suffix, at, "epic", e.ID, summary, p).Item = e.EventKey()
}

// orFetched gives t, or the time of the read when the tracker gives none.
func (l *epicRows) orFetched(t time.Time) time.Time {
	if t.IsZero() {
		return l.new.FetchedAt
	}
	return t
}

func (l *epicRows) created(e Epic) {
	p := payload{"epic": e.ID, "title": e.Title}
	if !e.TargetDate.IsZero() {
		p["targetDate"] = e.TargetDate.UTC().Format(time.RFC3339)
	}
	l.epic(e, "epic.created", "created", l.orFetched(e.CreatedAt), e.Title, p)
}

func (l *epicRows) closed(was, e Epic) {
	if !e.State.Closed() || was.State.Closed() {
		return
	}
	state := "canceled"
	if e.State == EpicDone {
		state = "done"
	}
	p := payload{"epic": e.ID, "title": e.Title, "state": state, "open": l.new.openItems(e)}
	if m, ok := markOf(l.marks, "epic", e.ID); ok && m.ActorType == event.ActorSystem {
		p["reason"] = "all-items-done"
	}
	at := l.orFetched(e.UpdatedAt)
	l.epic(e, "epic.closed", "closed:"+millis(at), at, e.Title+" "+state, p)
}

func (l *epicRows) health(was, e Epic) {
	// A change with a mark is a write of the app, which has its own row.
	if _, marked := markOf(l.marks, "epic", e.ID); marked || was.Health == e.Health {
		return
	}
	p := payload{"epic": e.ID, "title": e.Title, "fields": []string{"health"}}
	summary := e.Title + ": no health"
	if e.Health != "" {
		p["health"] = e.Health
		label := strings.ReplaceAll(string(e.Health), "_", " ")
		summary = e.Title + ": health " + strings.ToUpper(label[:1]) + label[1:]
	}
	at := l.orFetched(e.UpdatedAt)
	l.epic(e, "epic.updated", "health:"+millis(at), at, summary, p)
}

// named gives the epic of an id and its title. An epic that no read has gives the id as the title.
func (l *epicRows) named(id string) (Epic, string) {
	e, ok := epicByID(l.new.Epics, id)
	if !ok {
		e, ok = epicByID(l.old.Epics, id)
	}
	if !ok {
		return Epic{}, id
	}
	return e, e.Title
}

// itemKeys gives the key of each item of the two reads. The new read wins.
func (l *epicRows) itemKeys() map[string]string {
	keys := map[string]string{}
	for _, r := range []TrackerRead{l.old, l.new} {
		for _, i := range r.Items {
			keys[i.ID] = i.Key
		}
		for _, s := range r.Index {
			if s.Key != "" {
				keys[s.ID] = s.Key
			}
		}
	}
	return keys
}

// moved adds the rows of the items that left an epic or joined one.
func (l *epicRows) moved() {
	keys := l.itemKeys()
	before, after := l.old.epicOf(), l.new.epicOf()
	ids := map[string]bool{}
	for _, i := range l.new.Items {
		ids[i.ID] = true
	}
	for _, s := range l.new.Index {
		ids[s.ID] = true
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		was, now := before[id], after[id]
		key := keys[id]
		if was == now || key == "" {
			continue
		}
		if was != "" {
			l.left(id, key, was, now)
		}
		if e, ok := epicByID(l.new.Epics, now); ok {
			l.joined(id, key, was, e)
		}
	}
}

func (l *epicRows) left(id, key, was, now string) {
	e, name := l.named(was)
	p := payload{"epic": was, "title": name}
	if now != "" {
		p["to"] = now
	}
	parent := ""
	if e.ID != "" {
		parent = e.EventKey()
	}
	d := l.add("epic.item_removed", "epic-"+was+":remove:"+id+":"+millis(l.new.FetchedAt), l.new.FetchedAt, "item", id, "Removed from "+name, p)
	d.Item, d.ParentItem = key, parent
}

func (l *epicRows) joined(id, key, was string, e Epic) {
	at := l.orFetched(e.LinkedAt[id])
	p := payload{"epic": e.ID, "title": e.Title}
	if was != "" {
		p["from"] = was
	}
	d := l.add("epic.item_added", "epic-"+e.ID+":add:"+id+":"+millis(at), at, "item", id, "Added to "+e.Title, p)
	d.Item, d.ParentItem = key, e.EventKey()
}

// ItemLinks gives the parent of each loaded item. An item whose parent is not loaded gives no link.
func ItemLinks(r TrackerRead) []ItemLink {
	items, index := r.items(), r.indexed()
	var out []ItemLink
	for _, i := range r.Items {
		parent := cmp.Or(i.ParentID, index[i.ID].ParentID)
		if p, ok := items[parent]; parent == "" || ok {
			out = append(out, ItemLink{Item: i.Key, Parent: p.Key})
		}
	}
	return out
}

// Go-only: ItemLink is the parent of an item. An empty parent: no parent now.
//
//contract:event
type ItemLink struct {
	Item string `json:"item" contract:"ref=Key"`
	// Absent: the item has no parent now.
	Parent string `json:"parent,omitempty" contract:"ref=Key"`
}
