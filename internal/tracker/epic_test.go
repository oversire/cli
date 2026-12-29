package tracker_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker"
)

func (f *fixture) epics() []tracker.Epic {
	f.t.Helper()
	epics, err := f.s.Epics(f.ctx(), f.project)
	f.ok(err)
	return epics
}

func TestOneEpic(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other, _ := f.newProject("XY")
	a := f.create(f.project, "a")
	r := f.apply(tracker.CreateEpic{Project: f.project, EpicDraft: tracker.EpicDraft{Title: "one", TargetDay: "2026-04-01"}},
		tracker.CreateEpic{Project: f.project, EpicDraft: tracker.EpicDraft{Title: "two"}},
		tracker.CreateEpic{Project: other, EpicDraft: tracker.EpicDraft{Title: "of XY"}})
	f.apply(tracker.SetEpic{Item: a.ID, Epic: r[0].ID})
	f.apply(tracker.SetEpic{Item: a.ID, Epic: r[1].ID}, tracker.SetEpic{Item: a.ID, Epic: r[1].ID})
	epics := f.epics()
	if len(epics) != 2 || len(epics[0].Items) != 0 || !epics[1].Items[a.ID].Equal(f.now) || f.item(a.ID).Epic != r[1].ID {
		t.Errorf("epics = %+v", epics)
	}
	f.apply(tracker.SetEpic{Item: a.ID})
	rows := f.rows(a.Key)[1:]
	same(t, "rows", said(rows), []string{
		`epic.item_added | Added to one | {"epic":"` + r[0].ID + `","title":"one"}`,
		`epic.item_removed | Removed from one | {"epic":"` + r[0].ID + `","title":"one","to":"two"}`,
		`epic.item_added | Added to two | {"epic":"` + r[1].ID + `","title":"two","from":"one"}`,
		`epic.item_removed | Removed from two | {"epic":"` + r[1].ID + `","title":"two"}`,
	})
	if rows[0].Parent != r[0].Key {
		t.Errorf("parent = %q, want %q", rows[0].Parent, r[0].Key)
	}
	same(t, "epic rows", said(f.rows(r[0].Key)), []string{
		`epic.created | one | {"epic":"` + r[0].ID + `","title":"one","targetDate":"2026-04-01T00:00:00Z"}`,
	})
	f.refused(tracker.ErrOtherProject, tracker.SetEpic{Item: a.ID, Epic: r[2].ID})
	f.refused(tracker.ErrNotFound, tracker.SetEpic{Item: a.ID, Epic: "none"})
}

func TestPostEpicUpdate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.create(f.project, "a")
	e := f.apply(tracker.CreateEpic{Project: f.project, EpicDraft: tracker.EpicDraft{Title: "e"}})[0]
	f.now = f.now.Add(time.Minute)
	f.apply(tracker.SetEpic{Item: a.ID, Epic: e.ID},
		tracker.EditEpic{Epic: e.ID, EpicPatch: tracker.EpicPatch{State: ptr(tracker.EpicActive), Goal: ptr("g")}},
		tracker.PostUpdate{Epic: e.ID, Health: "at_risk", Body: "late"},
		tracker.PostUpdate{Epic: e.ID, Body: "no health"},
		tracker.EditEpic{Epic: e.ID, EpicPatch: tracker.EpicPatch{State: ptr(tracker.EpicDone), Title: ptr("f"),
			Cause: tracker.Cause{Reason: "all-items-done"}}},
		tracker.EditEpic{Epic: e.ID, EpicPatch: tracker.EpicPatch{State: ptr(tracker.EpicActive),
			Cause: tracker.Cause{Reason: "item-opened", Text: "AB-1 is open."}}},
		tracker.EditEpic{Epic: e.ID, EpicPatch: tracker.EpicPatch{State: ptr(tracker.EpicDone),
			Cause: tracker.Cause{Reason: "all-items-done"}}})
	if got := f.epics()[0]; got.State != "done" || got.Health != "at_risk" || got.Title != "f" || !got.UpdatedAt.Equal(f.now) {
		t.Errorf("epic = %+v", got)
	}
	same(t, "rows", said(f.rows(e.Key))[1:], []string{
		`epic.updated | e updated: goal, state | {"epic":"` + e.ID + `","title":"e","fields":["goal","state"],"state":"active"}`,
		`epic.updated | e updated: health, note | {"epic":"` + e.ID + `","title":"e","fields":["health","note"],"health":"at_risk"}`,
		`epic.updated | e updated: note | {"epic":"` + e.ID + `","title":"e","fields":["note"]}`,
		`epic.closed | f done | {"epic":"` + e.ID + `","title":"f","state":"done","open":1,"reason":"all-items-done"}`,
		`epic.updated | f updated: title | {"epic":"` + e.ID + `","title":"f","fields":["title"]}`,
		`epic.updated | f updated: state. AB-1 is open. | {"epic":"` + e.ID + `","title":"f","fields":["state"],"state":"active","reason":"item-opened"}`,
		`epic.closed | f done | {"epic":"` + e.ID + `","title":"f","state":"done","open":1,"reason":"all-items-done"}`,
	})
	for _, op := range []tracker.Op{
		tracker.PostUpdate{Epic: e.ID, Health: "bad", Body: "x"},
		tracker.PostUpdate{Epic: e.ID},
		tracker.EditEpic{Epic: e.ID, EpicPatch: tracker.EpicPatch{State: ptr("open")}},
		tracker.CreateEpic{Project: f.project},
	} {
		f.refused(tracker.ErrInvalid, op)
	}
}

func TestEpicEventKeyStays(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	e := f.apply(tracker.CreateEpic{Project: f.project, EpicDraft: tracker.EpicDraft{Title: "e"}})[0]
	sum := sha256.Sum256([]byte("home/" + f.project + e.ID))
	want := "EPIC-" + strings.ToUpper(hex.EncodeToString(sum[:])[:12])
	f.apply(tracker.EditEpic{Epic: e.ID, EpicPatch: tracker.EpicPatch{Title: ptr("new")}})
	if got := f.epics()[0].EventKey; got != want || e.Key != want {
		t.Errorf("key = %q and %q, want %q", got, e.Key, want)
	}
}
