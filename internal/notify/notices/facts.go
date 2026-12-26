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
func (d *Desk) facts(events []event.Record, list work.NeedsList) {
	set := d.s.Settings()
	var changed []string // the item keys with a change, in order
	for _, e := range events {
		if d.now().Sub(e.At) > fresh || muted(set, e.Item, "") {
			continue
		}
		row := func(kinds ...work.NeedsKind) bool {
			return slices.ContainsFunc(list.Rows, func(r work.NeedsRow) bool {
				return e.Item != "" && strings.EqualFold(r.Key, e.Item) && (len(kinds) == 0 || slices.Contains(kinds, r.Kind))
			})
		}
		switch e.Kind {
		case "ci.started", "ci.completed", "ci.stuck":
			d.ci(set, e)
		case "comment.created", "item.created", "item.state_changed", "item.updated":
			// The row of a mention has the notice of the comment.
			if e.Kind == "comment.created" && row(work.NeedsMention) {
				continue
			}
			if d.change(set, e) && !slices.Contains(changed, e.Item) {
				changed = append(changed, e.Item)
			}
		case "intake.created":
			d.intake(set, e)
		case "session.ended":
			if !row() && !muted(set, "", e.Machine) && e.ActorType != event.ActorHuman {
				d.done(set, e)
			}
		case "limits.warned", "limits.reached":
			d.limit(e)
		}
	}
	for _, key := range changed {
		d.item(key)
	}
}

// ownWrite tells that the row is of the user or of an agent of the user: it gives no notice.
func ownWrite(e event.Record, me string) bool {
	return e.ActorType == event.ActorAgent || e.ActorType == event.ActorSystem || strings.EqualFold(e.Actor, me) ||
		strings.HasPrefix(e.Via, "cli") || strings.HasPrefix(e.Via, "app") || strings.HasPrefix(e.Via, "web")
}

// change adds the row to the net change of its item. It tells if the settings take the row.
func (d *Desk) change(set settings.Settings, e event.Record) bool {
	it, ok := d.s.Item(e.Item)
	if !ok || ownWrite(e, it.Me) {
		return false
	}
	rules := set.ItemNotices(project(e.Item))
	c := d.changes[e.Item]
	if c == nil {
		c = &itemDiff{start: d.now()}
	}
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
		c.comments, c.author, c.quote = c.comments+1, e.Actor, excerpt(e.Summary, 180)
	case "item.created":
		switch {
		case it.Assigned && rules.Assigned:
			c.assigned = true
		case rules.Added.Takes(it.Mine):
			c.added = true
		default:
			return false
		}
	case "item.state_changed":
		scope := rules.Status
		if it.Done != nil && it.Done(p.From) != it.Done(p.To) {
			scope = rules.Closed
		}
		if !scope.Takes(it.Mine) {
			return false
		}
		if !c.status {
			c.status, c.from = true, p.From
		}
		c.to = p.To
	case "item.updated":
		switch {
		case slices.Contains(p.Fields, "Assignees") && it.Assigned && rules.Assigned:
			c.assigned = true
		case rules.OtherFields.Takes(it.Mine):
			c.fields = append(c.fields, p.Fields...)
		default:
			return false
		}
	}
	d.changes[e.Item] = c
	return true
}

// item puts the notice of the net change of an item.
func (d *Desk) item(key string) {
	c := d.changes[key]
	it, _ := d.s.Item(key)
	var heads, lines []string
	add := func(head, line string) { heads, lines = append(heads, head), append(lines, line) }
	level := NoticeActive
	if c.assigned {
		add("→ Assigned to you", "Assigned to you.")
	}
	switch {
	case c.comments == 1:
		add("💬 "+c.author, c.quote)
	case c.comments > 1:
		add(fmt.Sprintf("💬 %d comments", c.comments), fmt.Sprintf("%d new comments.", c.comments))
	}
	if c.added {
		add("＋ New item", "New item.")
	}
	done := func(s string) bool { return it.Done != nil && it.Done(s) }
	switch {
	case !c.status:
	case c.from == c.to:
		if len(heads) == 0 {
			level = NoticePassive
		}
		add("→ "+c.to, "Changed and set back. No net change.")
	case done(c.to) && !done(c.from):
		add("✓ "+c.to, "Was "+c.from+".")
	case done(c.from) && !done(c.to):
		add("↺ Reopened", "Was "+c.from+".")
	default:
		add("→ "+c.to, "Was "+c.from+".")
	}
	if fields := slices.Compact(slices.Sorted(slices.Values(c.fields))); len(fields) > 0 {
		head := "✎ " + fields[0]
		if len(fields) > 1 {
			head = fmt.Sprintf("✎ %d fields", len(fields))
		}
		if len(heads) == 0 {
			level = NoticePassive
		}
		add(head, strings.Join(fields, ", ")+" changed.")
	}
	n := &notice{Notice: Notice{ID: ID("project:" + key), Title: heads[0] + " · " + key, Subtitle: it.Title,
		Body: strings.Join(lines, "\n"), Thread: thread(key), Level: level, Route: "item/" + key}}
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

func (d *Desk) intake(set settings.Settings, e event.Record) {
	name := strings.ToUpper(e.Project)
	var p struct{ Intake, Title string }
	if json.Unmarshal(e.Payload, &p) != nil || p.Intake == "" || !set.ItemNotices(name).Intake || set.Project(name).Muted ||
		e.ActorType == event.ActorAgent {
		return
	}
	n := &notice{Notice: Notice{ID: ID("intake:" + name + "|" + p.Intake), Title: "＋ Intake · " + name,
		Body: excerpt(p.Title, 180), Thread: strings.ToLower(name), Level: NoticeActive,
		Route: "intake/" + name + "/" + p.Intake}}
	n.buttons = []Button{route("Open", n.Route), route("Groom", "groom")}
	d.put(n)
}

func (d *Desk) done(set settings.Settings, e event.Record) {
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

func (d *Desk) limit(e event.Record) {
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

// ci makes the notice of a change of a CI run. The id of the row has the run id.
func (d *Desk) ci(set settings.Settings, e event.Record) {
	parts := strings.Split(e.ID, ":")
	if len(parts) < 4 || e.Repo == "" {
		return
	}
	run, name := parts[1], path.Base(e.Repo)
	var p struct {
		Workflow, Branch, Conclusion string
		DurationSec                  int
		Failed                       []struct{ Job, Step string }
	}
	_ = json.Unmarshal(e.Payload, &p) // a row with another payload has no fields
	on := set.Notices.CI
	n := &notice{Notice: Notice{Subtitle: p.Workflow + " · " + p.Branch, Thread: name, Level: NoticePassive,
		Route: "run/" + e.Repo + "/" + run}}
	logs := route("Open logs", n.Route)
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
		n.buttons = []Button{logs}
	default:
		d.drop(ID("start-" + run))
		n.ID = ID("end-" + run)
		if p.DurationSec > 0 {
			n.Subtitle += " · " + (time.Duration(p.DurationSec) * time.Second).String()
		}
		switch p.Conclusion {
		case "success":
			if !on.Succeeded {
				return
			}
			n.Title = "✓ CI passed · " + name
		case "failure", "timed_out":
			if !on.Failed || d.s.Flaky(e.Repo, run) {
				return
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
			n.buttons = []Button{logs, call("Re-run failed", action("ci.rerun", map[string]any{"repo": e.Repo, "run": run, "failedOnly": true}))}
		case "cancelled":
			if !on.Cancelled {
				return
			}
			n.Title = "⊘ CI cancelled · " + name
		default:
			if !on.Other {
				return
			}
			n.Title = "⊘ CI ended · " + name
		}
		if e.Item != "" {
			n.Body = strings.TrimSpace(n.Body + " Linked to " + e.Item + ".")
		}
	}
	d.put(n)
}
