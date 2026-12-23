package poll

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// The rows of the provider events. The ids are those of ProviderEvents.swift, so a webhook, the app and the daemon
// give the same id for the same change.

// runHorizon: on the first sight of a run, an older run gives no row.
const runHorizon = 72 * time.Hour

// RowContext is the machine that reads and the time of the read.
type RowContext struct {
	Machine string
	Now     time.Time
}

type payload = map[string]any

func (c RowContext) draft(id string, at time.Time, kind string, actorType wire.ActorType, actor, summary string, p payload) wire.EventDraft {
	if at.IsZero() {
		at = c.Now
	}
	body, _ := json.Marshal(p) // strings, numbers and lists of them always marshal
	return wire.EventDraft{ID: id, At: at, Kind: kind, Machine: c.Machine, ActorType: actorType, Actor: actor, Via: "poll",
		Summary: wire.ClipWithEllipsis(strings.Join(strings.Fields(summary), " "), wire.MaxEventSummary), Payload: body}
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func short(sha string, n int) string { return sha[:min(len(sha), n)] }

func repoName(repo string) string { return repo[strings.LastIndex(repo, "/")+1:] }

func runKey(r wire.CIRun) string { return r.ID + ":" + strconv.Itoa(max(r.Attempt, 1)) }

func runRank(status string) int {
	switch status {
	case "in_progress":
		return 1
	case "completed":
		return 2
	}
	return 0
}

func runPayload(r wire.CIRun) payload {
	p := payload{"workflow": cmp.Or(r.WorkflowName, r.Name), "run": r.Number, "attempt": max(r.Attempt, 1),
		"headSha": short(r.HeadSha, 12), "url": r.URL}
	if r.HeadBranch != "" {
		p["branch"] = r.HeadBranch
	}
	return p
}

func runName(repo string, r wire.CIRun) string {
	return fmt.Sprintf("%s %s #%d", repoName(repo), cmp.Or(r.WorkflowName, r.Name), r.Number)
}

var conclusionWords = map[string]string{"success": "passed", "failure": "failed", "cancelled": "was cancelled", "timed_out": "timed out", "skipped": "skipped"}

// RunRows gives the rows of the runs of one repo of a CI. old is the stored list.
// item gives the item of a run. A run mark names the actor of a rerun.
func RunRows(c RowContext, ci, repo string, old, new []wire.CIRun, marks []wire.VendorMark, item func(wire.CIRun) string) []wire.EventDraft {
	source, vendor := ci, ci
	if ci == "github-actions" {
		source, vendor = "gha", "github"
	}
	var out []wire.EventDraft
	add := func(r wire.CIRun, verb, kind string, at time.Time, actorType wire.ActorType, actor, summary string, p payload) *wire.EventDraft {
		d := c.draft(source+":"+runKey(r)+":"+verb, at, kind, actorType, actor, summary, p)
		d.Item, d.Repo, d.Provider = item(r), repo, vendor
		out = append(out, d)
		return &out[len(out)-1]
	}
	for _, s := range provider.StuckRuns(new, c.Now) {
		r := s.Run
		seen := parseTime(r.UpdatedAt)
		if seen.Before(s.Since) {
			seen = s.Since
		}
		if c.Now.Sub(seen) > runHorizon {
			continue
		}
		p := runPayload(r)
		p["reason"], p["queuedSec"] = s.Reason, max(0, int(c.Now.Sub(s.Since).Seconds()))
		why := "a newer run finished"
		if s.Newer != nil {
			p["newerRun"] = s.Newer.Number
		}
		if s.Reason != "superseded" {
			why = fmt.Sprintf("queued %d h", max(1, int(c.Now.Sub(s.Since).Hours())))
		}
		add(r, "stuck", "ci.stuck", c.Now, wire.ActorSystem, "stuck-runs", runName(repo, r)+" is stuck: "+why, p)
	}
	ranks := map[string]int{}
	for _, r := range old {
		ranks[runKey(r)] = runRank(r.Status)
	}
	for _, r := range new {
		rank, attempt := runRank(r.Status), max(r.Attempt, 1)
		last, seen := ranks[runKey(r)]
		if !seen {
			last = -1
			if at := parseTime(r.UpdatedAt); !at.IsZero() && c.Now.Sub(at) > runHorizon {
				continue
			}
		}
		if last >= rank {
			continue
		}
		name := runName(repo, r)
		run := func(verb, kind string, at time.Time, summary string, p payload) *wire.EventDraft {
			return add(r, verb, kind, at, wire.ActorProvider, "github-actions", summary, p)
		}
		if !seen && attempt > 1 {
			d := run("rerun", "ci.rerun", parseTime(r.CreatedAt), fmt.Sprintf("%s attempt %d", name, attempt), runPayload(r))
			if r.ActorLogin != "" && !strings.HasSuffix(r.ActorLogin, "[bot]") {
				d.ActorType, d.Actor = wire.ActorHuman, r.ActorLogin
			}
			i := slices.IndexFunc(marks, func(m wire.VendorMark) bool {
				return m.Kind == "run" && m.ID == r.ID && m.Attempt == attempt && m.ActorType != wire.ActorSystem
			})
			if i >= 0 {
				m := marks[i]
				d.ActorType, d.Via = m.ActorType, cmp.Or(m.Via, "app@"+c.Machine)
				switch {
				case m.Actor != "":
					d.Actor = m.Actor
				case m.ActorType != wire.ActorHuman || r.ActorLogin == "":
					d.Actor = string(m.ActorType)
				default:
					d.Actor = r.ActorLogin
				}
			}
		}
		if rank == 0 {
			run("queued", "ci.queued", parseTime(r.CreatedAt), name+" queued on "+r.HeadBranch, runPayload(r))
		}
		started := parseTime(cmp.Or(r.StartedAt, r.CreatedAt))
		if rank >= 1 && last < 1 && (rank == 1 || r.StartedAt != "") {
			run("started", "ci.started", started, name+" started on "+r.HeadBranch, runPayload(r))
		}
		if rank == 2 {
			conclusion := cmp.Or(r.Conclusion, "failure")
			p := runPayload(r)
			word, known := conclusionWords[conclusion]
			if known {
				p["conclusion"] = conclusion
			} else {
				word = strings.ReplaceAll(conclusion, "_", " ")
			}
			end := parseTime(r.UpdatedAt)
			if !started.IsZero() && !end.Before(started) {
				p["durationSec"] = int(end.Sub(started).Seconds())
			}
			run("completed", "ci.completed", end, name+" "+word, p)
		}
	}
	return out
}

// WithFailures adds the first 3 failed jobs and steps to a ci.completed row.
func WithFailures(d wire.EventDraft, f []wire.CIFailureView) wire.EventDraft {
	var p payload
	if d.Kind != "ci.completed" || len(f) == 0 || json.Unmarshal(d.Payload, &p) != nil {
		return d
	}
	var failed []payload
	for _, x := range f[:min(len(f), 3)] {
		o := payload{"job": x.Job}
		if x.Step != "" {
			o["step"] = x.Step
		}
		failed = append(failed, o)
	}
	p["failed"] = failed
	d.Payload, _ = json.Marshal(p)
	d.Summary = wire.ClipWithEllipsis(d.Summary+": "+cmp.Or(f[0].Step, f[0].Job), wire.MaxEventSummary)
	return d
}

// ChangeRows gives the rows of the pull requests of one repo. old and new are the open lists. ended holds the
// pull requests that left the open list, with their end state.
func ChangeRows(c RowContext, host, repo string, old, new, ended []provider.ChangeRequest, item func(provider.ChangeRequest) string) []wire.EventDraft {
	source := host + "-pr"
	if host == "github" {
		source = "gh-pr"
	}
	var out []wire.EventDraft
	add := func(r provider.ChangeRequest, verb, kind, at, summary string) *wire.EventDraft {
		p := payload{"number": r.Number, "title": r.Title, "url": r.URL}
		for k, v := range map[string]string{"branch": r.HeadRefName, "base": r.BaseRefName, "headSha": short(r.HeadSHA, 12), "mergeSha": short(r.MergeSHA, 12)} {
			if v != "" {
				p[k] = v
			}
		}
		// The catalog has no provider actor for these rows. A host can leave the author out.
		actorType, actor := wire.ActorHuman, cmp.Or(r.Author.Login, host)
		d := c.draft(fmt.Sprintf("%s:%s#%d:%s", source, repo, r.Number, verb), parseTime(at), kind, actorType, actor, summary, p)
		d.Item, d.Repo, d.Provider = item(r), repo, host
		out = append(out, d)
		return &out[len(out)-1]
	}
	before := map[int]provider.ChangeRequest{}
	for _, r := range old {
		before[r.Number] = r
	}
	for _, r := range new {
		prev, seen := before[r.Number]
		switch {
		case !seen:
			add(r, "opened", "pr.opened", r.CreatedAt, fmt.Sprintf("#%d %s", r.Number, r.Title))
		case r.HeadSHA != "" && prev.HeadSHA != "" && r.HeadSHA != prev.HeadSHA:
			add(r, "updated:"+r.HeadSHA, "pr.updated", r.UpdatedAt, fmt.Sprintf("#%d new head %s", r.Number, short(r.HeadSHA, 7)))
		}
	}
	for _, r := range ended {
		switch strings.ToUpper(r.State) {
		case "MERGED":
			summary := fmt.Sprintf("#%d merged", r.Number)
			if r.MergeSHA != "" {
				summary += " as " + short(r.MergeSHA, 7)
			}
			d := add(r, "merged", "pr.merged", r.UpdatedAt, summary)
			d.ActorType, d.Actor = wire.ActorProvider, host
		case "CLOSED":
			add(r, "closed", "pr.closed", r.UpdatedAt, fmt.Sprintf("#%d closed", r.Number))
		}
	}
	return out
}

// markOf gives the newest mark of an item or an epic.
func markOf(marks []wire.VendorMark, kind, id string) (wire.VendorMark, bool) {
	for _, m := range slices.Backward(marks) {
		if m.Kind == kind && m.ID == id {
			return m, true
		}
	}
	return wire.VendorMark{}, false
}

// TrackerRows gives the rows of the changes of one read of a project. An item mark of an agent or the system names
// the actor of its item. A mark with a status drops the state row: the app wrote it.
func TrackerRows(c RowContext, changes []ItemDiff, old *TrackerRead, new TrackerRead, marks []wire.VendorMark) []wire.EventDraft {
	vendor := new.Summary.Ref.Account.Provider
	project := strings.ToLower(new.Summary.Identifier)
	byID := new.items()
	var out []wire.EventDraft
	// add writes one row. user "": the tracker does not name who did it.
	add := func(kind, id, itemID, user string, at time.Time, summary string, p payload) *wire.EventDraft {
		actorType, actor := wire.ActorHuman, user
		if actor == "" {
			actorType, actor = wire.ActorProvider, vendor
		}
		if m, ok := markOf(marks, "item", itemID); ok && m.ActorType != wire.ActorHuman && (m.ActorType != wire.ActorSystem || kind == "item.state_changed") {
			actorType, actor = m.ActorType, cmp.Or(m.Actor, string(m.ActorType))
		}
		d := c.draft(id, at, kind, actorType, actor, summary, p)
		d.Project, d.Provider = project, vendor
		out = append(out, d)
		return &out[len(out)-1]
	}
	row := func(kind, suffix string, i provider.Item, user, summary string, p payload) {
		add(kind, vendor+":"+i.ID+":"+suffix, i.ID, user, i.UpdatedAt, summary, p).Item = i.Key
	}
	ms := func(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }
	fields := map[string][]string{}
	for _, diff := range changes {
		i, ok := byID[diff.ItemID]
		if !ok {
			continue
		}
		switch ch := diff.Change; ch.Kind {
		case "added":
			p := payload{"title": i.Title}
			if o, ok := new.option(i.StatusOptionID); ok {
				p["state"] = o.Name
			}
			row("item.created", "created", i, i.Author, i.Title, p)
		case "status":
			written := slices.ContainsFunc(marks, func(m wire.VendorMark) bool {
				return m.Kind == "item" && m.ID == i.ID && m.Status != "" && m.Status == i.StatusOptionID
			})
			if written || ch.To == "" {
				continue
			}
			p := payload{"to": ch.To}
			if ch.From != "" {
				p["from"] = ch.From
			}
			if o, ok := new.option(i.StatusOptionID); ok && o.Group != "" {
				p["group"] = o.Group
			}
			row("item.state_changed", "state:"+cmp.Or(i.StatusOptionID, ch.To)+":"+ms(i.UpdatedAt), i, i.UpdatedBy, cmp.Or(ch.From, "None")+" → "+ch.To, p)
		case "field":
			fields[i.ID] = append(fields[i.ID], ch.Name)
		case "assigned", "unassigned":
			fields[i.ID] = append(fields[i.ID], "Assignees")
		case "comments":
			last := ch.Last
			if last == nil {
				continue
			}
			text := "New comment"
			if lines := strings.FieldsFunc(last.Body, func(r rune) bool { return r == '\n' || r == '\r' }); len(lines) > 0 {
				text = lines[0]
			}
			add("comment.created", vendor+"-comment:"+last.ID, i.ID, last.Author, last.CreatedAt, text,
				payload{"comment": last.ID, "url": last.URL}).Item = i.Key
		}
	}
	for _, id := range slices.Sorted(maps.Keys(fields)) {
		i := byID[id]
		names := fields[id]
		slices.Sort(names)
		names = slices.Compact(names)
		row("item.updated", "updated:"+ms(i.UpdatedAt), i, i.UpdatedBy, strings.Join(names, ", "), payload{"fields": names[:min(len(names), 20)]})
	}
	if old == nil {
		return out
	}
	for _, x := range new.Intake {
		if !slices.ContainsFunc(old.Intake, func(o provider.IntakeItem) bool { return o.ID == x.ID }) {
			add("intake.created", vendor+"-intake:"+x.ID+":created", x.WorkItemID, x.Author, x.CreatedAt, x.Name,
				payload{"intake": x.ID, "title": x.Name})
		}
	}
	return out
}

// epicKey is the item of the rows of an epic, as Epic.eventKey of the app.
func epicKey(e provider.Epic) string {
	if e.Key != "" {
		return strings.ToUpper(e.Key)
	}
	sum := sha256.Sum256([]byte(e.Project.Account.ID + "/" + e.Project.ID + e.ID))
	return "EPIC-" + strings.ToUpper(hex.EncodeToString(sum[:])[:12])
}

func epicByID(list []provider.Epic, id string) (provider.Epic, bool) {
	i := slices.IndexFunc(list, func(e provider.Epic) bool { return e.ID == id })
	if i < 0 {
		return provider.Epic{}, false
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
func (r TrackerRead) openItems(e provider.Epic) int {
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
func EpicRows(c RowContext, old *TrackerRead, new TrackerRead, marks []wire.VendorMark, me string) []wire.EventDraft {
	if old == nil || old.Epics == nil || new.Epics == nil {
		return nil
	}
	vendor := new.Summary.Ref.Account.Provider
	project := strings.ToLower(new.Summary.Identifier)
	keys := map[string]string{}
	for _, r := range []TrackerRead{*old, new} {
		for _, i := range r.Items {
			keys[i.ID] = i.Key
		}
		for _, s := range r.Index {
			if s.Key != "" {
				keys[s.ID] = s.Key
			}
		}
	}
	var out []wire.EventDraft
	add := func(kind, id string, at time.Time, item, parent, markKind, markID, summary string, p payload) {
		actorType, actor := wire.ActorProvider, vendor
		if m, ok := markOf(marks, markKind, markID); ok && (m.ActorType != wire.ActorSystem || kind == "epic.closed") {
			switch name := cmp.Or(m.Actor, me); {
			case m.ActorType != wire.ActorHuman:
				actorType, actor = m.ActorType, cmp.Or(m.Actor, string(m.ActorType))
			case name != "":
				actorType, actor = wire.ActorHuman, name
			}
		}
		d := c.draft(vendor+":"+id, at, kind, actorType, actor, summary, p)
		d.Item, d.ParentItem, d.Project, d.Provider = item, parent, project, vendor
		out = append(out, d)
	}
	ms := func(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }
	orNow := func(t time.Time) time.Time {
		if t.IsZero() {
			return new.FetchedAt
		}
		return t
	}
	for _, e := range new.Epics {
		p := func() payload { return payload{"epic": e.ID, "title": e.Title} }
		epic := func(kind, suffix string, at time.Time, summary string, p payload) {
			add(kind, "epic-"+e.ID+":"+suffix, at, epicKey(e), "", "epic", e.ID, summary, p)
		}
		was, known := epicByID(old.Epics, e.ID)
		if !known {
			body := p()
			if !e.TargetDate.IsZero() {
				body["targetDate"] = e.TargetDate.UTC().Format(time.RFC3339)
			}
			epic("epic.created", "created", orNow(e.CreatedAt), e.Title, body)
			continue
		}
		at := orNow(e.UpdatedAt)
		if e.State.Closed() && !was.State.Closed() {
			state := "canceled"
			if e.State == provider.EpicDone {
				state = "done"
			}
			body := p()
			body["state"], body["open"] = state, new.openItems(e)
			if m, ok := markOf(marks, "epic", e.ID); ok && m.ActorType == wire.ActorSystem {
				body["reason"] = "all-items-done"
			}
			epic("epic.closed", "closed:"+ms(at), at, e.Title+" "+state, body)
		}
		// A change with a mark is a write of the app, which has its own row.
		if _, marked := markOf(marks, "epic", e.ID); !marked && was.Health != e.Health {
			body := p()
			body["fields"] = []string{"health"}
			summary := e.Title + ": no health"
			if e.Health != "" {
				body["health"] = e.Health
				label := strings.ReplaceAll(string(e.Health), "_", " ")
				summary = e.Title + ": health " + strings.ToUpper(label[:1]) + label[1:]
			}
			epic("epic.updated", "health:"+ms(at), at, summary, body)
		}
	}
	title := func(id string) (provider.Epic, string) {
		e, ok := epicByID(new.Epics, id)
		if !ok {
			e, ok = epicByID(old.Epics, id)
		}
		if !ok {
			return provider.Epic{}, id
		}
		return e, e.Title
	}
	before, after := old.epicOf(), new.epicOf()
	ids := map[string]bool{}
	for _, i := range new.Items {
		ids[i.ID] = true
	}
	for _, s := range new.Index {
		ids[s.ID] = true
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		was, now := before[id], after[id]
		key := keys[id]
		if was == now || key == "" {
			continue
		}
		if was != "" {
			e, name := title(was)
			p := payload{"epic": was, "title": name}
			if now != "" {
				p["to"] = now
			}
			parent := ""
			if e.ID != "" {
				parent = epicKey(e)
			}
			add("epic.item_removed", "epic-"+was+":remove:"+id+":"+ms(new.FetchedAt), new.FetchedAt, key, parent, "item", id, "Removed from "+name, p)
		}
		if e, ok := epicByID(new.Epics, now); ok {
			at := orNow(e.LinkedAt[id])
			p := payload{"epic": e.ID, "title": e.Title}
			if was != "" {
				p["from"] = was
			}
			add("epic.item_added", "epic-"+e.ID+":add:"+id+":"+ms(at), at, key, epicKey(e), "item", id, "Added to "+e.Title, p)
		}
	}
	return out
}

// ItemLinks gives the parent of each loaded item. An item whose parent is not loaded gives no link.
func ItemLinks(r TrackerRead) []wire.ItemLink {
	items, index := r.items(), r.indexed()
	var out []wire.ItemLink
	for _, i := range r.Items {
		parent := cmp.Or(i.ParentID, index[i.ID].ParentID)
		if p, ok := items[parent]; parent == "" || ok {
			out = append(out, wire.ItemLink{Item: i.Key, Parent: p.Key})
		}
	}
	return out
}
