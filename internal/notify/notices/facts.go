package notices

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
)

const changeWindow = 2 * time.Minute // the changes of one item in this time are one notice

// factKinds are the kinds of the rows that fact takes.
var factKinds = []string{ //nolint:gochecknoglobals // a constant table
	"ci.started", "ci.completed", "ci.stuck", "comment.created", "item.created", "item.state_changed", "item.updated",
	"intake.created", "session.ended", "limits.warned", "limits.reached",
}

// itemDiff is the net change of one item in the window.
type itemDiff struct {
	start           time.Time
	added, assigned bool
	status          bool // the status changed
	from, to        string
	comments        int
	author, quote   string
	fields          []string
}

// facts makes the notices of new event rows. The caller holds mu.
func (d *Desk) facts(rows []event.Row, list work.NeedsList) {
	set := d.s.Settings()
	var changed []string // the item keys with a change, in order
	for _, e := range rows {
		if muted(set, e.Item, "") {
			continue
		}
		if d.fact(set, e, list) && !slices.Contains(changed, e.Item) {
			changed = append(changed, e.Item)
		}
	}
	for _, key := range changed {
		d.item(key)
	}
}

// fact takes one row. It tells if the row changed its item: facts puts one notice for each such item.
func (d *Desk) fact(set settings.Settings, e event.Row, list work.NeedsList) bool {
	switch e.Kind {
	case "ci.started", "ci.completed", "ci.stuck":
		d.ci(set, e)
	case "comment.created", "item.created", "item.state_changed", "item.updated":
		// The row of a mention has the notice of the comment.
		if e.Kind == "comment.created" && waits(list, e.Item, work.NeedsMention) {
			return false
		}
		return d.change(set, e)
	case "intake.created":
		d.intake(set, e)
	case "session.ended":
		if !waits(list, e.Item) && !muted(set, "", e.Machine) && e.Actor.Type != event.ActorHuman {
			d.done(set, e)
		}
	case "limits.warned", "limits.reached":
		d.limit(e)
	}
	return false
}

// waits tells that a row of list is of the item. With kinds, the row has one of them.
func waits(list work.NeedsList, item string, kinds ...work.NeedsKind) bool {
	return slices.ContainsFunc(list.Rows, func(r work.NeedsRow) bool {
		return item != "" && strings.EqualFold(r.Key, item) && (len(kinds) == 0 || slices.Contains(kinds, r.Kind))
	})
}

// ownWrite tells that the row is of the user or of an agent of the user: it gives no notice.
func ownWrite(e event.Row, me string) bool {
	by := e.Actor
	return by.Type == event.ActorAgent || by.Type == event.ActorSystem || strings.EqualFold(by.Name, me) ||
		strings.HasPrefix(by.Via, "cli") || strings.HasPrefix(by.Via, "app") || strings.HasPrefix(by.Via, "web")
}

// change adds the row to the net change of its item. It tells if the settings take the row.
func (d *Desk) change(set settings.Settings, e event.Row) bool {
	it, ok := d.s.Item(e.Item)
	if !ok || ownWrite(e, it.Me) {
		return false
	}
	c := d.changes[e.Item]
	if c == nil {
		c = &itemDiff{start: d.now()}
	}
	if !c.take(set.ItemNotices(project(e.Item)), it, e) {
		return false
	}
	d.changes[e.Item] = c
	return true
}

// take adds the row to the net change. It tells if the rules take the row. A row that they do not take changes nothing.
func (c *itemDiff) take(rules settings.ItemNotices, it Item, e event.Row) bool {
	var p struct {
		From, To string
		Fields   []string
	}
	_ = json.Unmarshal(e.Payload, &p) // a row with another payload has no fields
	switch e.Kind {
	case "comment.created":
		if !rules.Comment.Takes(it.Mine) {
			return false
		}
		c.comments, c.author, c.quote = c.comments+1, e.Actor.Name, excerpt(e.Summary, 180)
	case "item.created":
		return c.create(rules, it)
	case "item.state_changed":
		return c.move(rules, it, p.From, p.To)
	case "item.updated":
		return c.update(rules, it, p.Fields)
	}
	return true
}

func (c *itemDiff) create(rules settings.ItemNotices, it Item) bool {
	switch {
	case it.Assigned && rules.Assigned:
		c.assigned = true
	case rules.Added.Takes(it.Mine):
		c.added = true
	default:
		return false
	}
	return true
}

func (c *itemDiff) move(rules settings.ItemNotices, it Item, from, to string) bool {
	scope := rules.Status
	if it.Done != nil && it.Done(from) != it.Done(to) {
		scope = rules.Closed
	}
	if !scope.Takes(it.Mine) {
		return false
	}
	if !c.status {
		c.status, c.from = true, from
	}
	c.to = to
	return true
}

func (c *itemDiff) update(rules settings.ItemNotices, it Item, fields []string) bool {
	switch {
	case slices.Contains(fields, "Assignees") && it.Assigned && rules.Assigned:
		c.assigned = true
	case len(fields) > 0 && rules.OtherFields.Takes(it.Mine):
		c.fields = append(c.fields, fields...)
	default:
		return false
	}
	return true
}

// itemText is the text of a net change: one head and one line for each part.
type itemText struct {
	heads, lines []string
	level        NoticeLevel
}

func (t *itemText) add(head, line string) {
	t.heads, t.lines = append(t.heads, head), append(t.lines, line)
}

// addMinor adds a part that alone gives a passive notice.
func (t *itemText) addMinor(head, line string) {
	if len(t.heads) == 0 {
		t.level = NoticePassive
	}
	t.add(head, line)
}

// text gives the text of the net change. done tells that a status closes the item.
func (c *itemDiff) text(done func(status string) bool) itemText {
	t := itemText{level: NoticeActive}
	if c.assigned {
		t.add("→ Assigned to you", "Assigned to you.")
	}
	switch {
	case c.comments == 1:
		t.add("💬 "+c.author, c.quote)
	case c.comments > 1:
		t.add(fmt.Sprintf("💬 %d comments", c.comments), fmt.Sprintf("%d new comments.", c.comments))
	}
	if c.added {
		t.add("＋ New item", "New item.")
	}
	if c.status {
		c.statusText(&t, done)
	}
	if fields := slices.Compact(slices.Sorted(slices.Values(c.fields))); len(fields) > 0 {
		head := "✎ " + fields[0]
		if len(fields) > 1 {
			head = fmt.Sprintf("✎ %d fields", len(fields))
		}
		t.addMinor(head, strings.Join(fields, ", ")+" changed.")
	}
	return t
}

func (c *itemDiff) statusText(t *itemText, done func(status string) bool) {
	closes := func(s string) bool { return done != nil && done(s) }
	switch {
	case c.from == c.to:
		t.addMinor("→ "+c.to, "Changed and set back. No net change.")
	case closes(c.to) && !closes(c.from):
		t.add("✓ "+c.to, "Was "+c.from+".")
	case closes(c.from) && !closes(c.to):
		t.add("↺ Reopened", "Was "+c.from+".")
	default:
		t.add("→ "+c.to, "Was "+c.from+".")
	}
}

// item puts the notice of the net change of an item.
func (d *Desk) item(key string) {
	c := d.changes[key]
	it, _ := d.s.Item(key)
	t := c.text(it.Done)
	n := &notice{Notice: Notice{ID: ID("project:" + key), Title: t.heads[0] + " · " + key, Subtitle: it.Title,
		Body: strings.Join(t.lines, "\n"), Thread: thread(key), Level: t.level, Route: "item/" + key}}
	n.buttons = []Button{route("Open", n.Route)}
	args := map[string]any{"key": key}
	switch {
	case c.comments > 0:
		n.buttons = append(n.buttons, reply(action("item.comment", args), "body", "Write a comment"))
	case !c.assigned:
		n.buttons = append(n.buttons, call("Mark read", action("item.markRead", args)))
	case it.Startable:
		n.buttons = append(n.buttons, call("Start work", action("session.start", args)))
	}
	d.put(n)
}

func (d *Desk) intake(set settings.Settings, e event.Row) {
	name := strings.ToUpper(e.Project)
	var p struct{ Intake, Title string }
	if json.Unmarshal(e.Payload, &p) != nil || p.Intake == "" || !set.ItemNotices(name).Intake || set.Project(name).Muted ||
		e.Actor.Type == event.ActorAgent {
		return
	}
	n := &notice{Notice: Notice{ID: ID("intake:" + name + "|" + p.Intake), Title: "＋ Intake · " + name,
		Body: excerpt(p.Title, 180), Thread: strings.ToLower(name), Level: NoticeActive,
		Route: "intake/" + name + "/" + p.Intake}}
	n.buttons = []Button{route("Open", n.Route), route("Groom", "groom")}
	d.put(n)
}

func (d *Desk) done(set settings.Settings, e event.Row) {
	if !set.Notices.SessionDone || !set.ItemNotices(project(e.Item)).AgentDone {
		return
	}
	n := &notice{Notice: Notice{ID: ID("done:" + e.Session), Title: "✓ Agent done", Body: excerpt(e.Summary, 200),
		Thread: thread(e.Item), Level: NoticeActive, Sound: ready.on(set.Notices.Sound), Route: "session/" + e.Session}}
	if it, ok := d.s.Item(e.Item); ok {
		n.Title, n.Subtitle, n.Route = n.Title+" · "+e.Item, it.Title, "item/"+e.Item
		if it.Changes {
			n.buttons = []Button{route("Review changes", "item/"+e.Item+"/changes")}
		}
	}
	d.put(n)
}

func (d *Desk) limit(e event.Row) {
	var p struct{ Account string }
	if json.Unmarshal(e.Payload, &p) != nil || p.Account == "" {
		return
	}
	title := "◆ Usage limit reached"
	if e.Kind == "limits.warned" {
		title = "▲ Usage limit warning"
	}
	d.put(&notice{Notice: Notice{ID: ID("limit:" + p.Account), Title: title, Body: excerpt(e.Summary, 200),
		Level: NoticeActive, Route: "settings/accounts"}})
}

// ciEnd is the payload of a row of a CI run.
type ciEnd struct {
	Workflow, Branch, Conclusion string
	DurationSec                  int
	Failed                       []struct{ Job, Step string }
}

// ci makes the notice of a change of a CI run. The id of the row has the run id.
func (d *Desk) ci(set settings.Settings, e event.Row) {
	parts := strings.Split(e.ID, ":")
	if len(parts) < 4 || e.Repo == "" {
		return
	}
	run, name := parts[1], path.Base(e.Repo)
	var p ciEnd
	_ = json.Unmarshal(e.Payload, &p) // a row with another payload has no fields
	on := set.Notices.CI
	n := &notice{Notice: Notice{Subtitle: p.Workflow + " · " + p.Branch, Thread: name, Level: NoticePassive,
		Route: "run/" + e.Repo + "/" + run}}
	switch e.Kind {
	case "ci.started":
		if !on.Started {
			return
		}
		n.ID, n.Title = ID("start-"+run), "▶ CI started · "+name
	case "ci.stuck":
		if !on.Other {
			return
		}
		n.ID, n.Title, n.Body, n.Level = ID("stuck-"+run), "⚠ CI stuck · "+name, excerpt(e.Summary, 200), NoticeActive
		n.buttons = []Button{route("Open logs", n.Route)}
	default:
		d.drop(ID("start-" + run))
		n.ID = ID("end-" + run)
		if p.DurationSec > 0 {
			n.Subtitle += " · " + (time.Duration(p.DurationSec) * time.Second).String()
		}
		if !d.ended(set, n, p, e.Repo, run) {
			return
		}
		if e.Item != "" {
			n.Body = strings.TrimSpace(n.Body + " Linked to " + e.Item + ".")
		}
	}
	d.put(n)
}

// ended fills the notice of a run that ended. It tells if the settings take the conclusion.
func (d *Desk) ended(set settings.Settings, n *notice, p ciEnd, repo, run string) bool {
	on, name := set.Notices.CI, path.Base(repo)
	switch p.Conclusion {
	case "success":
		n.Title = "✓ CI passed · " + name
		return on.Succeeded
	case "failure", "timed_out":
		if !on.Failed || d.s.Flaky(repo, run) {
			return false
		}
		n.Title, n.Level, n.Sound = "✕ CI failed · "+name, NoticeActive, fails.on(set.Notices.Sound)
		if len(p.Failed) > 0 {
			f := p.Failed[0]
			n.Body = "Failed at " + f.Job
			if f.Step != "" {
				n.Body += " › " + f.Step
			}
			n.Body += "."
		}
		n.buttons = []Button{route("Open logs", n.Route),
			call("Re-run failed", action("ci.rerun", map[string]any{"repo": repo, "run": run, "failedOnly": true}))}
		return true
	case "cancelled":
		n.Title = "⊘ CI cancelled · " + name
		return on.Cancelled
	}
	n.Title = "⊘ CI ended · " + name
	return on.Other
}
