package source_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

var rowContext = vendors.RowContext{Machine: "mba", Now: now}

// checked gives the ids of the rows, after the check against the catalog.
func checked(t *testing.T, ds []event.Draft) []string {
	t.Helper()
	if err := adaptertest.EventRows(ds); err != nil {
		t.Error(err)
	}
	ids := []string{}
	for _, d := range ds {
		ids = append(ids, d.ID)
	}
	return ids
}

func same[T comparable](t *testing.T, name string, got []T, want ...T) {
	t.Helper()
	if !slices.Equal(got, want) && (len(got) > 0 || len(want) > 0) {
		t.Errorf("%s: %v, want %v", name, got, want)
	}
}

func field(d event.Draft, key string) any {
	var p map[string]any
	_ = json.Unmarshal(d.Payload, &p)
	return p[key]
}

func ms(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }

func TestTrackerRows(t *testing.T) {
	child := item("i2", "OVERSIRE-382", "s1")
	child.ParentID = "i1"
	old := snap(item("i1", "OVERSIRE-377", "s1"), child)
	old.Intake = []source.IntakeItem{}
	moved := snap(item("i1", "OVERSIRE-377", "s1"), item("i2", "OVERSIRE-382", "s2"))
	moved.Items[1].ParentID = "i1"
	links := source.ItemLinks(moved)
	same(t, "links", links, source.ItemLink{Item: "OVERSIRE-377"}, source.ItemLink{Item: "OVERSIRE-382", Parent: "OVERSIRE-377"})

	status := []source.ItemDiff{{ItemID: "i2", Change: source.ItemChange{Kind: "status", From: "Todo", To: "In Progress"}}}
	rows := source.TrackerRows(rowContext, status, &old, moved, nil)
	same(t, "state", checked(t, rows), "plane:i2:state:s2:"+ms(now))
	if rows[0].Item != "OVERSIRE-382" || field(rows[0], "group") != "started" || field(rows[0], "from") != "Todo" {
		t.Error(string(rows[0].Payload))
	}
	human := []vendors.VendorMark{{Kind: "item", ID: "i2", Status: "s2", ActorType: event.ActorHuman}}
	same(t, "a state that the app set", checked(t, source.TrackerRows(rowContext, status, &old, moved, human)))

	note := &source.Comment{ID: "c9", Author: "fritz", CreatedAt: now, Body: "Looks good\nmore"}
	changes := []source.ItemDiff{
		{ItemID: "i1", Change: source.ItemChange{Kind: "field", Name: "Priority", To: "High"}},
		{ItemID: "i1", Change: source.ItemChange{Kind: "assigned", User: "bob"}},
		{ItemID: "i1", Change: source.ItemChange{Kind: "comments", New: 1, Last: note}},
		{ItemID: "i2", Change: source.ItemChange{Kind: "assigned", User: "bob"}},
		{ItemID: "i2", Change: source.ItemChange{Kind: "added"}},
	}
	marks := []vendors.VendorMark{{Kind: "item", ID: "i1", ActorType: event.ActorAgent, Actor: "codex"}, {Kind: "item", ID: "i2", ActorType: event.ActorHuman}}
	moved.Intake = []source.IntakeItem{{ID: "n1", WorkItemID: "i1", Name: "Mine", Author: "fritz", CreatedAt: now}}
	rows = source.TrackerRows(rowContext, changes, &old, moved, marks)
	same(t, "fields, comments, intake", checked(t, rows), "plane-comment:c9", "plane:i2:created", "plane:i1:updated:"+ms(now), "plane:i2:updated:"+ms(now), "plane-intake:n1:created")
	var actors []string
	for _, r := range rows {
		actors = append(actors, r.Actor)
	}
	same(t, "actors", actors, "codex", "fritz", "codex", "fritz", "codex")
	if rows[0].Summary != "Looks good" {
		t.Error(rows[0].Summary)
	}
}

func epic(id, title string, state source.EpicState, health source.EpicHealth) source.Epic {
	return source.Epic{ID: id, Title: title, State: state, Health: health, Project: project.Ref}
}

// epicSnap: items are (id, epic).
func epicSnap(at time.Time, epics []source.Epic, items ...[2]string) source.TrackerRead {
	r := snap()
	r.FetchedAt, r.Epics = at, epics
	for n, x := range items {
		i := item(x[0], "OVERSIRE-"+strconv.Itoa(n+1), "s1")
		i.EpicID = x[1]
		r.Items = append(r.Items, i)
	}
	return r
}

func TestEpicRows(t *testing.T) {
	later := now.Add(10 * time.Minute)
	alpha, beta := epic("ma", "Alpha", source.EpicActive, ""), epic("mb", "Beta", source.EpicActive, "")
	two := []source.Epic{alpha, beta}
	atRisk := epic("ma", "Alpha", source.EpicActive, "at_risk")
	done := epic("ma", "Alpha", source.EpicDone, "")
	done.UpdatedAt = now
	in := func(at time.Time, epics []source.Epic, e string) source.TrackerRead {
		return epicSnap(at, epics, [2]string{"i1", e})
	}
	before := in(now, two, "ma")
	mark := func(kind event.ActorType, actor string) []vendors.VendorMark {
		return []vendors.VendorMark{{Kind: "epic", ID: "ma", ActorType: kind, Actor: actor}}
	}
	for _, c := range []struct {
		name  string
		old   *source.TrackerRead
		new   source.TrackerRead
		marks []vendors.VendorMark
		want  []string
	}{
		{"no backfill", nil, before, nil, nil},
		{"move", &before, in(later, two, "mb"), nil, []string{"plane:epic-ma:remove:i1:" + ms(later), "plane:epic-mb:add:i1:" + ms(later)}},
		{"same", &before, before, nil, nil},
		{"created", &before, in(now, append(slices.Clone(two), epic("mc", "Gamma", source.EpicActive, "")), "ma"), nil, []string{"plane:epic-mc:created"}},
		{"closed", &before, in(later, []source.Epic{done, beta}, "ma"), nil, []string{"plane:epic-ma:closed:" + ms(now)}},
		{"closed by the system", &before, in(later, []source.Epic{done, beta}, "ma"), mark(event.ActorSystem, "epic-auto-close"), []string{"plane:epic-ma:closed:" + ms(now)}},
		{"health", &before, in(later, []source.Epic{atRisk, beta}, "ma"), nil, []string{"plane:epic-ma:health:" + ms(later)}},
		{"health with a mark", &before, in(later, []source.Epic{atRisk, beta}, "ma"), mark(event.ActorHuman, ""), nil},
	} {
		rows := source.EpicRows(rowContext, c.old, c.new, c.marks, "fritz")
		same(t, c.name, checked(t, rows), c.want...)
		switch c.name {
		case "move":
			if field(rows[0], "to") != "mb" || field(rows[1], "from") != "ma" || rows[1].Summary != "Added to Beta" || rows[0].ParentItem == "" {
				t.Error(rows)
			}
		case "closed":
			if field(rows[0], "state") != "done" || field(rows[0], "open") != 1.0 || rows[0].Summary != "Alpha done" || field(rows[0], "reason") != nil {
				t.Error(string(rows[0].Payload))
			}
		case "closed by the system":
			if rows[0].Actor != "epic-auto-close" || field(rows[0], "reason") != "all-items-done" {
				t.Error(rows[0].Actor, string(rows[0].Payload))
			}
		case "health":
			if rows[0].Summary != "Alpha: health At risk" || rows[0].ActorType != event.ActorProvider {
				t.Error(rows[0])
			}
		}
	}
}
