package views_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

// noHealth is a tracker with epics and no epic health.
type noHealth struct {
	source.Tracker
	source.EpicTracker
}

// stuck is a tracker that cannot put the item i2 in an epic.
type stuck struct{ *adaptertest.FakeTracker }

func (s stuck) SetEpic(ctx context.Context, i sessionbook.ItemRef, epic string) error {
	if i.ID == "i2" {
		return errors.New("timeout")
	}
	return s.FakeTracker.SetEpic(ctx, i, epic)
}

// epic gives the epic n of the tracker.
func (r *rig) epic(n int) source.Epic {
	list, err := r.f.Epics(r.t.Context(), r.project().Ref)
	if err != nil {
		r.t.Fatal(err)
	}
	return list[n]
}

// bigWork adds the epic e10, Big work.
func bigWork(r *rig) {
	if _, err := r.f.CreateEpic(r.t.Context(), r.project().Ref, source.EpicDraft{Title: "Big work"}); err != nil {
		r.t.Fatal(err)
	}
	r.load(now)
}

func TestEpicWrites(t *testing.T) {
	const (
		no    = app.AppCallNotAllowed
		bad   = app.AppCallFailed
		agent = "claude s1"
		user  = "fritz@example.com"
	)
	// The key of the rows of e10, which has no key at its tracker.
	key := source.Epic{ID: "e10", Project: sessionbook.ProjectRef{Account: vendorbook.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1"}}.EventKey()
	inEpic := func(t *testing.T, r *rig, want map[string]string) {
		for id, epic := range want {
			if got := r.item(id).EpicID; got != epic {
				t.Errorf("%s is in %q, want %q", id, got, epic)
			}
		}
	}
	runWrites(t, []writeCase{
		{name: "set the epic of an item", setup: bigWork, calls: []actionCall{
			{id: "item.setEpic", args: `{"key":"fake-3","epic":"Big work"}`, agent: agent, summary: "FAKE-3 is in Big work."},
			{id: "item.setEpic", args: `{"key":"FAKE-3","epic":"None"}`, summary: "FAKE-3 is in no epic."},
			{id: "item.setEpic", args: `{"key":"FAKE-3","epic":"Nope"}`, status: no, summary: "FAKE has no epic Nope. It has: e10 Big work."},
		}, rows: []string{}, log: []string{"mark i3 - " + agent, "read", "mark i3 - human", "read"},
			check: func(t *testing.T, r *rig) { inEpic(t, r, map[string]string{"i3": ""}) }},
		{name: "no capability", wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { return plain{bare{f}} }, setup: bigWork, calls: []actionCall{
			{id: "item.setEpic", args: `{"key":"FAKE-3","epic":"Big work"}`, status: no, summary: "Fake has no epics."},
			{id: "epic.create", args: `{"project":"FAKE","title":"New"}`, status: no, summary: "Fake has no epics."},
			{id: "epic.close", args: `{"epic":"Big work"}`, status: no, summary: "Fake has no epics."},
			{id: "epic.autoClose", args: `{"project":"FAKE"}`, status: no, summary: "Fake has no epics."},
		}, rows: []string{}, log: []string{}},
		{name: "create", calls: []actionCall{
			{id: "epic.create", args: `{"project":"NOPE","title":"New"}`, status: no, summary: "OverSire has no loaded project NOPE."},
			{id: "epic.create", args: `{"project":"FAKE","title":" "}`, status: no, summary: "Give a title."},
			{id: "epic.create", args: `{"project":"FAKE","title":"New","targetDate":"soon"}`, status: no, summary: "targetDate must be a date as YYYY-MM-DD."},
			{id: "epic.create", args: `{"project":"fake","title":"New epic","goal":"G","startDate":"2026-11-01"}`, summary: "Epic New epic is made."},
		}, rows: []string{}, log: []string{"mark e10 - human", "read"},
			check: func(t *testing.T, r *rig) {
				_, data := r.call("epic.create", `{"project":"FAKE","title":"Next"}`)
				if !holds(map[string]any{"id": "e11", "shortId": "e11"}, data) {
					t.Errorf("data: %v", data)
				}
				// No read has the two epics yet.
				if res, _ := r.run(t.Context(), "epic.close", `{"epic":"New epic"}`, ""); res.Summary != "Epic New epic is done." {
					t.Errorf("close: %q", res.Summary)
				}
			}},
		{name: "a short ID of two epics", setup: func(r *rig) { bigWork(r); bigWork(r) }, calls: []actionCall{
			{id: "epic.close", args: `{"epic":"Big work"}`, status: no,
				summary: "Big work matches 2 epics: FAKE e10 Big work, FAKE e11 Big work. Give more characters or the project."},
		}, rows: []string{}},
		{name: "update", setup: bigWork, calls: []actionCall{
			{id: "epic.update", args: `{"epic":"e10"}`, status: no, summary: "Give a field to change."},
			{id: "epic.update", args: `{"epic":"e10","state":"nope"}`, status: no, summary: "No state nope. Use: planned, active, paused, done, canceled."},
			{id: "epic.update", args: `{"epic":"e10","health":"meh"}`, status: no, summary: "No health meh. Use: on_track, at_risk, off_track."},
			{id: "epic.update", args: `{"epic":"e10","startDate":"2026-13-01"}`, status: no, summary: "startDate must be a date as YYYY-MM-DD."},
			{id: "epic.update", args: `{"epic":"e10","title":"Bigger","state":"Done","lead":"none","targetDate":"none"}`, agent: agent,
				summary: "Epic Bigger is updated."},
			{id: "epic.close", args: `{"epic":"Bigger","project":"FAKE"}`, status: no, summary: "Bigger is done already."},
		}, rows: []string{"epic.updated " + key + " " + agent + ": Bigger updated: title, state, targetDate, lead"},
			log: []string{"mark e10 - " + agent, "read"}},
		{name: "an update with a health and a note", setup: bigWork, calls: []actionCall{
			{id: "epic.update", args: `{"epic":"Big work","health":"AT_RISK","note":"Late."}`, summary: "Epic Big work is updated."},
		}, rows: []string{"epic.updated " + key + " " + user + ": Big work updated: health, note"}, log: []string{"mark e10 - human", "read"},
			check: func(t *testing.T, r *rig) {
				if h := r.epic(0).Health; h != "at_risk" {
					t.Errorf("health: %q", h)
				}
			}},
		{name: "no epic health", wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { return noHealth{f, f} }, setup: bigWork, calls: []actionCall{
			{id: "epic.update", args: `{"epic":"Big work","health":"on_track"}`, status: no, summary: "Fake has no epic health."},
		}, rows: []string{}, log: []string{}},
		{name: "close after the last item with no read between", setup: bigWork, calls: []actionCall{
			{id: "item.setEpic", args: `{"key":"FAKE-3","epic":"e10"}`, summary: "FAKE-3 is in Big work."},
			{id: "epic.close", args: `{"epic":"e10"}`, status: no, summary: "1 item is open."},
			{id: "item.setStatus", args: `{"key":"FAKE-3","status":"done"}`, summary: "FAKE-3 is Done."},
			{id: "epic.close", args: `{"epic":"e10"}`, agent: agent, summary: "Epic Big work is done."},
			{id: "epic.close", args: `{"epic":"e10"}`, status: no, summary: "Big work is done already."},
		}},
		{name: "auto-close", calls: []actionCall{
			{id: "epic.autoClose", args: `{"project":"fake"}`, summary: "Epic auto-close is on for FAKE."},
			{id: "epic.autoClose", args: `{"project":"FAKE","on":false}`, agent: agent, summary: "Epic auto-close is off for FAKE."},
			{id: "epic.autoClose", args: `{"project":"FAKE"}`, summary: "Epic auto-close is off for FAKE."},
		}},
		{name: "add and remove items", setup: bigWork, calls: []actionCall{
			{id: "epic.addItems", args: `{"epic":"e10","keys":[]}`, status: no, summary: "Give the item keys."},
			{id: "epic.addItems", args: `{"epic":"e10","keys":["FAKE-3","fake-99"]}`, status: no, summary: "FAKE has no loaded item FAKE-99."},
			// The mark of each item goes out before the next write, so a poll between them names the agent.
			{id: "epic.addItems", args: `{"epic":"e10","keys":["fake-3","FAKE-2"]}`, agent: agent, summary: "2 items are in Big work."},
			{id: "epic.removeItems", args: `{"project":"FAKE","keys":["FAKE-2","FAKE-1"]}`, summary: "1 item is in no epic. 1 had no epic."},
		}, rows: []string{}, log: []string{"mark i3 - " + agent, "mark i2 - " + agent, "read", "mark i2 - human", "read"},
			check: func(t *testing.T, r *rig) { inEpic(t, r, map[string]string{"i2": "", "i3": "e10"}) }},
		{name: "a move fails", wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { return stuck{f} }, setup: bigWork, calls: []actionCall{
			{id: "epic.addItems", args: `{"epic":"e10","keys":["FAKE-3","FAKE-2","FAKE-1"]}`, status: bad,
				summary: "FAKE-2 did not move. timeout 1 before it moved."},
		}, log: []string{"mark i3 - human", "read"},
			check: func(t *testing.T, r *rig) { inEpic(t, r, map[string]string{"i1": "", "i3": "e10"}) }},
	})

	t.Run("a repeat of an epic update after the caller left", func(t *testing.T) {
		s := posting{calls: make(chan struct{}, 9), release: make(chan struct{})}
		r := newRig(t, func(f *adaptertest.FakeTracker) vendorbook.Adapter { s.FakeTracker = f; return s })
		bigWork(r)
		const args, ok = `{"epic":"e10","note":"Late."}`, "Epic Big work is updated."
		ctx, leave := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := r.run(ctx, "epic.update", args, "")
			done <- err
		}()
		<-s.calls
		leave()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("the caller that left: %v", err)
		}
		close(s.release)
		if res, err := r.run(t.Context(), "epic.update", args, ""); err != nil || res.Summary != ok {
			t.Errorf("answer: %q %v, want %q", res.Summary, err, ok)
		}
		if more := len(s.calls); more != 0 {
			t.Errorf("posts after the first: %d", more)
		}
	})
}

// posting is a tracker whose epic updates wait for release.
type posting struct {
	*adaptertest.FakeTracker
	calls, release chan struct{}
}

func (p posting) PostEpicUpdate(ctx context.Context, e source.Epic, h source.EpicHealth, markdown string) error {
	p.calls <- struct{}{}
	<-p.release
	return p.FakeTracker.PostEpicUpdate(ctx, e, h, markdown)
}

func TestProjectWrites(t *testing.T) {
	const (
		no    = app.AppCallNotAllowed
		bad   = app.AppCallFailed
		agent = "claude s1"
		user  = "fritz@example.com"
	)
	asBare := func(f *adaptertest.FakeTracker) vendorbook.Adapter { return plain{bare{f}} }
	memory := func(r *rig) fleet.Collection[map[string]any] {
		return fleet.NewCollection[map[string]any](r.store, "memory", func() string { return "mini" })
	}
	// note puts a record of the project memory.
	note := func(r *rig, id, text string) {
		err := memory(r).Put(id, map[string]any{"id": id, "scope": "project", "text": text, "source": "user", "updatedAt": "2026-10-01T08:00:00Z"})
		if err != nil {
			r.t.Fatal(err)
		}
	}
	northStar := func(t *testing.T, r *rig, want string) {
		if res, _ := r.call("project.northStar", `{"project":"FAKE"}`); res.Summary != want {
			t.Errorf("north star: %q, want %q", res.Summary, want)
		}
	}
	long := strings.Repeat("é", 501)
	runWrites(t, []writeCase{
		{name: "north star", setup: func(r *rig) { note(r, "fact-1", "Tests use fakes.") }, calls: []actionCall{
			{id: "project.setNorthStar", args: `{"project":"NOPE","text":"A"}`, status: no, summary: "OverSire has no loaded project NOPE."},
			{id: "project.setNorthStar", args: `{"project":"FAKE","text":" \n "}`, status: no, summary: "Give a text."},
			{id: "project.setNorthStar", args: `{"project":"FAKE","text":"` + long + `"}`, status: bad,
				summary: "A north star has at most 500 characters. This one has 501."},
			{id: "project.setNorthStar", args: `{"project":"fake","text":" Small and fast. "}`, agent: agent, summary: "The north star of FAKE is set."},
		}, rows: []string{"project.north_star_set  " + agent + ": North star of FAKE set (15 characters)"}, log: []string{},
			check: func(t *testing.T, r *rig) {
				northStar(t, r, "Small and fast.")
				if fact, ok, err := memory(r).Get("fact-1"); !ok || err != nil || fact["text"] != "Tests use fakes." {
					t.Errorf("fact: %v %v", fact, err)
				}
			}},
		{name: "a north star that another write changes", setup: func(r *rig) {
			note(r, "vision-fake/p1", "Old.")
			r.onHLC = func() { note(r, "vision-fake/p1", "Between.") }
		}, calls: []actionCall{{id: "project.setNorthStar", args: `{"project":"FAKE","text":"New."}`, summary: "The north star of FAKE is set."}},
			check: func(t *testing.T, r *rig) { northStar(t, r, "New.") }},
		{name: "settings", calls: []actionCall{
			{id: "project.updateSettings", args: `{"project":"FAKE","patch":{}}`, status: no, summary: "Give a change."},
			{id: "project.updateSettings", args: `{"project":"FAKE","patch":{"visibility":"Public"}}`, status: no, summary: "Give a change."},
			{id: "project.updateSettings", args: `{"project":"FAKE","patch":{"name":"N","lead":null}}`, status: no, summary: "Fake cannot change lead."},
			{id: "project.updateSettings", args: `{"project":"FAKE","patch":{"features":{"pages":true}}}`, status: no, summary: "Fake cannot change features."},
			{id: "project.updateSettings", args: `{"project":"FAKE","patch":{"name":"New name","description":"About."}}`, agent: agent,
				summary: "Changed description, name of FAKE in Fake."},
		}, rows: []string{"project.settings_changed  " + agent + ": Settings of FAKE changed: description, name"}, log: []string{"read"},
			check: func(t *testing.T, r *rig) {
				if s, err := r.f.Settings(t.Context(), r.project().Ref); err != nil || s.Name != "New name" || s.Description != "About." {
					t.Errorf("settings: %+v %v", s, err)
				}
			}},
		{name: "a label", calls: []actionCall{
			{id: "project.addLabel", args: `{"project":"FAKE","name":" "}`, status: no, summary: "Give a name."},
			{id: "project.addLabel", args: `{"project":"FAKE","name":" ui "}`, summary: "Label ui is in FAKE."},
			{id: "item.setLabels", args: `{"key":"FAKE-3","labels":["ui"]}`, summary: "FAKE-3 labels: ui."},
		}, rows: []string{"project.settings_changed  " + user + ": Settings of FAKE changed: labels"}, log: []string{"mark i3 - human", "read"}},
		{name: "facts", setup: func(r *rig) {
			ref, _ := json.Marshal(r.project().Ref)
			err := memory(r).Put("fact-1", map[string]any{"id": "fact-1", "scope": "project", "text": "Tests use fakes.", "source": "user",
				"updatedAt": "2026-10-01T08:00:00Z", "scopeRef": event.SubjectRef{Kind: "project", Ref: ref}})
			if err != nil {
				r.t.Fatal(err)
			}
			note(r, "other", "A record with no project.")
		}, calls: []actionCall{
			{id: "project.memory", args: `{"project":"fake"}`, summary: "Facts of FAKE: 1."},
			{id: "project.setMemory", args: `{"project":"FAKE","text":" \n "}`, status: no, summary: "Give a text."},
			{id: "project.setMemory", args: `{"project":"FAKE","text":"` + long + `"}`, status: bad,
				summary: "A fact has at most 500 characters. This one has 501."},
			{id: "project.setMemory", args: `{"project":"FAKE","id":"other","text":"A"}`, status: no, summary: "FAKE has no fact other."},
			{id: "project.removeMemory", args: `{"project":"FAKE","id":"other"}`, status: no, summary: "FAKE has no fact other."},
			{id: "project.setMemory", args: `{"project":"FAKE","id":"fact-1","text":" Tests use real code. "}`, agent: agent,
				summary: "The fact of FAKE is saved."},
			{id: "project.setMemory", args: `{"project":"FAKE","text":"Small."}`, summary: "The fact of FAKE is saved."},
			{id: "project.removeMemory", args: `{"project":"FAKE","id":"fact-1"}`, summary: "The fact of FAKE is deleted."},
		}, rows: []string{"project.settings_changed  " + agent + ": Settings of FAKE changed: memory",
			"project.settings_changed  " + user + ": Settings of FAKE changed: memory",
			"project.settings_changed  " + user + ": Settings of FAKE changed: memory"},
			check: func(t *testing.T, r *rig) {
				res, err := r.run(t.Context(), "project.memory", `{"project":"FAKE"}`, "")
				var m work.ProjectMemory
				if err != nil || json.Unmarshal(res.Data, &m) != nil || len(m.Facts) != 1 {
					t.Fatalf("%s %v", res.Data, err)
				}
				if f := m.Facts[0]; !strings.HasPrefix(f.ID, "fact-") || f.Text != "Small." || f.Source != "user" || f.UpdatedAt.IsZero() {
					t.Errorf("%+v", f)
				}
			}},
		{name: "tracker settings", calls: []actionCall{
			{id: "project.trackerSettings", args: `{"project":"NOPE"}`, status: no, summary: "OverSire has no loaded project NOPE."},
			{id: "project.trackerSettings", args: `{"project":"fake"}`, summary: "The settings of FAKE in Fake."},
		}, rows: []string{}, check: func(t *testing.T, r *rig) {
			res, err := r.run(t.Context(), "project.trackerSettings", `{"project":"FAKE"}`, "")
			var got work.TrackerSettings
			var fixture, again any
			raw, ferr := os.ReadFile("../../../contract/fixtures/project-tracker-settings/plane.json")
			if ferr != nil || json.Unmarshal(raw, &got) != nil || json.Unmarshal(raw, &fixture) != nil {
				t.Fatal(ferr)
			}
			if raw, ferr = json.Marshal(got); ferr != nil || json.Unmarshal(raw, &again) != nil || !reflect.DeepEqual(fixture, again) {
				t.Errorf("the fixture and the Go type differ: %s", raw)
			}
			got = work.TrackerSettings{}
			if err != nil || json.Unmarshal(res.Data, &got) != nil || got.Project != "FAKE" || got.Name == "" || len(got.Editable) == 0 {
				t.Fatalf("%s %v", res.Data, err)
			}
		}},
		{name: "no capability", wrap: asBare, calls: []actionCall{
			{id: "project.trackerSettings", args: `{"project":"FAKE"}`, status: no, summary: "Fake has no project settings."},
			{id: "project.updateSettings", args: `{"project":"FAKE","patch":{"name":"N"}}`, status: no, summary: "Fake has no project settings editing."},
			{id: "project.addLabel", args: `{"project":"FAKE","name":"ui"}`, status: no, summary: "Fake has no labels."},
		}, rows: []string{}, log: []string{}},
		{name: "refresh", calls: []actionCall{{id: "project.refresh", args: `{"project":"FAKE"}`, summary: "FAKE is loaded again."}},
			rows: []string{}, log: []string{"read"}},
		{name: "a refresh that the vendor fails", setup: func(r *rig) { r.failed = []vendorbook.VendorFailure{{Place: "fake/p1", Error: "Plane is down."}} },
			calls: []actionCall{{id: "project.refresh", args: `{"project":"FAKE"}`, status: bad, summary: "Plane is down."}}},
	})
}
