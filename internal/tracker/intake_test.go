package tracker_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker"
)

func (f *fixture) intake() []string {
	f.t.Helper()
	items, err := f.s.Intake(f.ctx(), f.project)
	f.ok(err)
	var out []string
	for _, it := range items {
		out = append(out, it.Title+" "+it.Triage)
	}
	return out
}

func (f *fixture) propose(title string) tracker.Result {
	f.t.Helper()
	f.now = f.now.Add(time.Minute)
	return f.apply(tracker.CreateIntake{Project: f.project, ItemDraft: tracker.ItemDraft{Title: title}})[0]
}

func triage(item, kind string) tracker.Triage {
	return tracker.Triage{Item: item, TriageAction: tracker.TriageAction{Kind: kind}}
}

func TestTriage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		action  tracker.TriageAction
		comment bool
		intake  []string
		row     string // without the id and the title of the item
	}{
		{"accept with a comment", tracker.TriageAction{Kind: tracker.TriageAccept}, true, nil,
			`intake.accepted | %s | {"intake":"%s","title":"%s","commented":true}`},
		{"decline", tracker.TriageAction{Kind: tracker.TriageDecline}, false, []string{"new declined"},
			`intake.declined | %s | {"intake":"%s","title":"%s","commented":false}`},
		{"snooze", tracker.TriageAction{Kind: tracker.TriageSnooze, Until: time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC)}, false,
			[]string{"new snoozed"}, `intake.snoozed | %s | {"intake":"%s","title":"%s","until":"2026-03-09T00:00:00Z"}`},
		{"duplicate", tracker.TriageAction{Kind: tracker.TriageDuplicate}, false, []string{"new duplicate"},
			`intake.duplicated | %s | {"intake":"%s","title":"%s","of":"ORIGINAL"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			original := f.create(f.project, "original")
			it := f.propose("new")
			same(t, "intake", f.intake(), []string{"new pending"})
			items, err := f.s.Items(f.ctx(), tracker.ItemFilter{Project: f.project})
			f.ok(err)
			same(t, "items", titles(items), []string{"original"})
			if tc.action.Kind == tracker.TriageDuplicate {
				tc.action.DuplicateOf = original.ID
			}
			ops := []tracker.Op{tracker.Triage{Item: it.ID, TriageAction: tc.action}}
			if tc.comment {
				ops = append([]tracker.Op{tracker.AddComment{Item: it.ID, Body: "why"}}, ops...)
			}
			f.apply(ops...)
			same(t, "intake", f.intake(), tc.intake)
			rows := said(f.rows(it.Key))
			want := strings.ReplaceAll(fmt.Sprintf(tc.row, "new", it.ID, "new"), "ORIGINAL", original.ID)
			if rows[0] != `intake.created | new | {"intake":"`+it.ID+`","title":"new"}` || rows[len(rows)-1] != want {
				t.Errorf("rows = %v, want %s", rows, want)
			}
			got := f.item(it.ID)
			if got.Key != it.Key || tc.action.Kind == tracker.TriageDuplicate && got.DuplicateOf != original.ID {
				t.Errorf("item = %+v", got)
			}
			if tc.action.Kind == tracker.TriageAccept {
				f.refused(tracker.ErrNotFound, triage(it.ID, tracker.TriageDecline))
				f.apply(triage(it.ID, tracker.TriagePending))
				same(t, "undo", f.intake(), []string{"new pending"})
				return
			}
			// A snooze ends at its time.
			if tc.action.Kind == tracker.TriageSnooze {
				f.now = tc.action.Until
				same(t, "after the snooze", f.intake(), []string{"new pending"})
			}
		})
	}
}

func TestTriageDelete(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	it := f.propose("new")
	f.apply(triage(it.ID, tracker.TriageDelete))
	same(t, "intake", f.intake(), nil)
	rows := said(f.rows(it.Key))
	same(t, "rows", rows[1:], []string{`intake.deleted | new | {"intake":"` + it.ID + `","title":"new"}`})
	other := f.propose("other")
	for name, a := range map[string]tracker.TriageAction{
		"no action":        {Kind: "close"},
		"snooze in past":   {Kind: tracker.TriageSnooze, Until: f.now},
		"duplicate itself": {Kind: tracker.TriageDuplicate, DuplicateOf: other.ID},
	} {
		t.Run(name, func(t *testing.T) { f.refused(tracker.ErrInvalid, tracker.Triage{Item: other.ID, TriageAction: a}) })
	}
}

func TestIntakeEdit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	it := f.propose("new")
	f.apply(edit(it.ID, tracker.ItemPatch{Title: ptr("better"), Priority: ptr("low"), Status: ptr(f.status["Todo"])}))
	same(t, "intake", f.intake(), []string{"better pending"})
	rows := said(f.rows(it.Key))
	same(t, "rows", rows[1:], []string{`intake.updated | better | {"intake":"` + it.ID +
		`","title":"better","fields":["title","priority","status"]}`})
}
