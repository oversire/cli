package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker"
	oversire "github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	usagestore "github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/vendors"
)

const (
	pidF = "aaaaaaaa-0000-4000-8000-00000000000f" // FRITZ
	pidS = "aaaaaaaa-0000-4000-8000-000000000005" // SLING
	pidX = "aaaaaaaa-0000-4000-8000-0000000000cc" // a project that does not move

	t0 = "2026-01-02T10:00:00Z"
	t1 = "2026-01-03T10:00:00Z"
)

// fid and sid are the ids of the items of FRITZ and of SLING.
func fid(n int) string { return fmt.Sprintf("f0000000-0000-4000-8000-%012d", n) }
func sid(n int) string { return fmt.Sprintf("50000000-0000-4000-8000-%012d", n) }

// folder is a folder of pulls, as pull writes it.
type folder struct {
	t   *testing.T
	dir string
}

func newFolder(t *testing.T) folder { return folder{t, t.TempDir()} }

// put writes a file: a string as it is, a different value as JSON.
func (f folder) put(name string, v any) {
	f.t.Helper()
	data, ok := v.(string)
	if !ok {
		encoded, err := json.Marshal(v)
		if err != nil {
			f.t.Fatal(err)
		}
		data = string(encoded)
	}
	writeFile(f.t, filepath.Join(f.dir, name), data)
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// project writes a complete pull of one project. A state has the id <identifier>-<group>.
func (f folder) project(identifier, id string, items ...any) {
	f.t.Helper()
	f.put(identifier+"/pull.json", marker{Project: identifier, ProjectID: id, Workspace: "acme", Complete: true})
	f.put(identifier+"/projects/0001.json", v1List(
		obj{"id": pidF, "identifier": "FRITZ", "name": "Fritz", "description": "All the rest", "project_lead": "u-ada",
			"logo_props": obj{"in_use": "emoji", "emoji": obj{"value": "128640"}}, "created_at": t0},
		obj{"id": pidS, "identifier": "SLING", "name": "Sling", "created_at": t0},
		obj{"id": pidX, "identifier": "TREBI", "name": "Trebi", "created_at": t0},
	))
	var states []any
	for n, group := range []string{"triage", "backlog", "unstarted", "completed"} {
		states = append(states, obj{"id": identifier + "-" + group, "name": group, "color": "#000000", "group": group,
			"sequence": n})
	}
	f.put(identifier+"/states/0001.json", v1List(states...))
	f.put(identifier+"/members/0001.json", []any{
		obj{"id": "u-ada", "display_name": "Ada", "email": "ada@example.com"},
		obj{"id": "u-bot", "display_name": "Bot", "is_bot": true},
	})
	f.put(identifier+"/items/0001.json", v1List(items...))
}

// v1Item is one row of an item in the v1 list.
func v1Item(id string, n int, state string, more ...any) obj {
	return listed(id, n, state, t1, append([]any{"name", fmt.Sprintf("Item %d", n), "created_by", "u-ada", "created_at", t0},
		more...)...)
}

// testHome makes a daemon home with no data. No test reads the home of the user.
func testHome(t *testing.T) string {
	t.Helper()
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("USERPROFILE", user)
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.json"), `{"serve":{"port":7699,"tailscale":false}}`)
	return home
}

func (f folder) load(home string, projects ...string) (Report, error) {
	return (&Load{Projects: projects, Dir: f.dir, Home: home, Out: io.Discard}).Run(context.Background())
}

func (f folder) mustLoad(home string, projects ...string) Report {
	f.t.Helper()
	report, err := f.load(home, projects...)
	if err != nil {
		f.t.Fatal(err)
	}
	return report
}

// withStore gives the databases of a home to fn, and closes them.
func withStore(t *testing.T, home string, fn func(*ticketData)) {
	t.Helper()
	d, err := openData(context.Background(), filepath.Join(home, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := d.close(); err != nil {
			t.Error(err)
		}
	}()
	fn(d)
}

func exported(t *testing.T, home string) (out string) {
	t.Helper()
	withStore(t, home, func(d *ticketData) {
		var b bytes.Buffer
		if _, err := d.tickets.Export(context.Background(), &b); err != nil {
			t.Fatal(err)
		}
		out = b.String()
	})
	return out
}

// rows gives one table of the store.
func rows(t *testing.T, home, table string) (out []row) {
	t.Helper()
	withStore(t, home, func(d *ticketData) {
		all, _, err := d.export(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		out = all[table]
	})
	return out
}

// find gives the first row that has each value.
func find(t *testing.T, all []row, pairs ...string) row {
	t.Helper()
	for _, r := range all {
		ok := true
		for i := 0; i < len(pairs); i += 2 {
			ok = ok && fmt.Sprint(r[pairs[i]]) == pairs[i+1]
		}
		if ok {
			return r
		}
	}
	t.Fatalf("no row with %v in %v", pairs, all)
	return nil
}

func addEvents(t *testing.T, data string, drafts ...event.Draft) {
	t.Helper()
	ctx := context.Background()
	var files []*corestore.DB
	for _, name := range []string{"core.db", "telemetry.db"} {
		db, err := corestore.Open(ctx, filepath.Join(data, name))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}()
		files = append(files, db)
	}
	s, err := usagestore.NewEvents(ctx, files[0], files[1], nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range drafts {
		d.At, d.Via = epoch, "cli"
		d.ActorType, d.Actor = event.ActorAgent, cmp.Or(d.Actor, "claude")
		if _, err := s.Append(ctx, []event.Draft{d}); err != nil {
			t.Fatal(err)
		}
	}
}

const png = "\x89PNG\r\n\x1a\n0000"

var body1 = `<p>Hi <mention-component entity_name="user_mention" entity_identifier="u-ada"></mention-component></p>` +
	`<table><tbody><tr><th><p>A</p></th><th><p>B</p></th></tr><tr><td><p>1</p></td><td><p>2</p></td></tr></tbody></table>` +
	`<pre><code class="language-go">x := 1</code></pre><ul><li><p>one</p></li><li><p>two</p></li></ul>` +
	`<image-component src="` + asset4 + `" width="10"></image-component>` +
	`<p>OverSire block ▾</p><p>generated text</p><p>OverSire block ▴</p>` +
	`<p><a href="https://app.plane.so/acme/browse/FRITZ-2/">the second</a></p>` +
	`<p><a href="https://app.plane.so/acme/projects/` + pidF + `/issues/` + fid(2) + `/">by id</a></p>` +
	`<p><a href="https://app.plane.so/acme/browse/SLING-1/">not moved</a></p>`

// fullPulls writes FRITZ with each kind of data, and SLING with one item that relates to it.
func fullPulls(t *testing.T) folder {
	t.Helper()
	f := newFolder(t)
	f.project("FRITZ", pidF,
		v1Item(fid(1), 1, "FRITZ-unstarted", "description_html", body1, "priority", "high", "assignees", []any{obj{"id": "u-ada"}},
			"labels", []any{obj{"id": "FRITZ-bug"}}, "start_date", "2026-02-01", "target_date", "2026-02-09"),
		v1Item(fid(5), 5, "FRITZ-backlog", "parent", sid(1)),
	)
	f.put("FRITZ/labels/0001.json", v1List(obj{"id": "FRITZ-bug", "name": "bug", "color": "#ff0000"}))
	f.put("FRITZ/archived/v1-issues/0001.json", v1List(
		v1Item(fid(2), 2, "FRITZ-completed", "parent", fid(1), "archived_at", t1)))
	f.put("FRITZ/intake-v1/0001.json", v1List(
		obj{"id": "in3", "issue": fid(3), "status": -2, "issue_detail": v1Item(fid(3), 3, "FRITZ-triage")},
		obj{"id": "in4", "issue": fid(4), "status": 2, "duplicate_to": fid(1), "issue_detail": v1Item(fid(4), 4, "FRITZ-triage")},
	))
	f.put("FRITZ/modules/0001.json", v2List(obj{"id": "m1", "name": "Release", "description": "Ship it", "status": "in-progress",
		"lead_id": "u-ada", "start_date": "2026-03-01", "target_date": "2026-03-31", "sort_order": 1, "created_at": t0}))
	f.put("FRITZ/archived-modules/0001.json", v2List(obj{"id": "m2", "name": "Old", "status": "completed", "sort_order": 0,
		"created_at": t0, "updated_at": t1}))
	f.put("FRITZ/epic-items/0001.json", v2List(obj{"id": fid(1), "module_ids": []string{"m2", "m1"}}))

	one := "FRITZ/item/" + fid(1) + "/"
	f.put(one+"comments.json", v1List(
		obj{"id": "c1", "actor": "u-ada", "created_at": t0, "edited_at": t1,
			"comment_html": `<p>See</p><img src="/api/assets/v2/workspaces/acme/` + assetC + `/">`},
		obj{"id": "c2", "actor": "u-ada", "created_at": t0, "deleted_at": t1, "comment_html": "<p>gone</p>"},
		obj{"id": "c3", "actor": "u-old", "created_at": t1, "comment_html": "<p>From a person that left</p>"},
	))
	f.put(one+"links.json", v1List(obj{"id": "l1", "url": "https://example.com/a", "title": "A"}))
	f.put(one+"attachments.json", v2List(obj{"id": asset1, "name": "notes.txt", "content_type": "text/plain",
		"is_uploaded": true, "created_at": t0}))
	f.put(one+"activities.json", v1List(
		obj{"verb": "created", "actor": "u-ada", "created_at": t0},
		obj{"verb": "updated", "field": "state", "new_identifier": "FRITZ-unstarted", "actor": "u-ada", "created_at": t1},
		obj{"verb": "created", "field": "comment", "new_value": "See", "actor": "u-ada", "created_at": t1},
		obj{"verb": "updated", "field": "description", "new_value": "<p>long</p>", "actor": "u-ada", "created_at": t1},
		obj{"verb": "updated", "field": "labels", "old_value": "bug", "new_value": "", "actor": "u-ada", "created_at": t1},
	))
	f.put(one+"relations.json", obj{"blocking": []any{fid(2)}, "relates_to": []any{sid(1)}, "start_before": []any{fid(5)}})
	f.put("FRITZ/item/"+fid(2)+"/relations.json", obj{"blocked_by": []any{fid(1)}})
	f.put("FRITZ/item/"+fid(5)+"/relations.json", obj{"start_after": []any{fid(1)}})
	f.put("FRITZ/files/"+asset1, "the notes")
	f.put("FRITZ/files/"+asset4, png)
	f.put("FRITZ/files/"+assetC, png+"c")

	f.project("SLING", pidS, v1Item(sid(1), 1, "SLING-backlog"))
	f.put("SLING/item/"+sid(1)+"/relations.json", obj{"relates_to": []any{fid(1)}})
	return f
}

func TestLoadGolden(t *testing.T) {
	home := testHome(t)
	addEvents(t, filepath.Join(home, "data"),
		event.Draft{ID: "plane-comment:c1", Kind: "comment.created", Item: "FRITZ-1", Actor: "codex"},
		event.Draft{ID: "plane:" + fid(1) + ":created", Kind: "item.created", Item: "FRITZ-1"},
	)
	report := fullPulls(t).mustLoad(home, "fritz")

	got := exported(t, home)
	golden := filepath.Join("testdata", "load.golden")
	want, err := os.ReadFile(golden)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the export is not %s. It is:\n%s", golden, got)
	}
	wantCounts := []ProjectCount{{Key: "FRITZ", Items: 5, Comments: 2, Files: 3, Epics: 2, Relations: 3, Linked: 2}}
	if !reflect.DeepEqual(report.Projects, wantCounts) {
		t.Errorf("counts = %+v", report.Projects)
	}
	// Each of the two items of the start relation has it: one note.
	for _, note := range []string{"the parent SLING-1 is of another project", "FRITZ-1 is in 2 epics",
		"FRITZ-1 start_before FRITZ-5: the store has no relation"} {
		if n := len(slices.DeleteFunc(slices.Clone(report.Notes), func(n string) bool { return !strings.Contains(n, note) })); n != 1 {
			t.Errorf("%d notes %q in %q", n, note, report.Notes)
		}
	}
	withStore(t, home, func(d *ticketData) {
		file, _, err := d.tickets.OpenFile(context.Background(), asset1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		if data, err := io.ReadAll(file); err != nil || string(data) != "the notes" {
			t.Errorf("the file = %q, %v", data, err)
		}
	})
}

func TestLoadTwice(t *testing.T) {
	home := testHome(t)
	f := fullPulls(t)
	f.mustLoad(home, "FRITZ", "SLING")
	first := exported(t, home)
	f.mustLoad(home, "FRITZ", "SLING")
	if second := exported(t, home); second != first {
		t.Errorf("the second load gives a different store:\n%s\nfirst:\n%s", second, first)
	}
}

func TestLoadBody(t *testing.T) {
	home := testHome(t)
	f := fullPulls(t)
	const address = "https://app.plane.so/acme/browse/FRITZ-2/"
	f.put("FRITZ/items/0002.json", v1List(v1Item(fid(8), 8, "FRITZ-backlog", "description_html",
		"<pre><code>curl "+address+"</code></pre><p><code>```sh "+address+"</code></p><p>Run <code>open "+address+"</code> or see "+address+"</p>")))
	f.mustLoad(home, "FRITZ")
	code, _ := find(t, rows(t, home, "items"), "number", "8")["body"].(string)
	// An address in code stays.
	want := "```\ncurl " + address + "\n```\n\n```` ```sh " + address + " ````\n\nRun `open " + address + "` or see [FRITZ-2](http://127.0.0.1:7699/ui/item/FRITZ-2)"
	if code != want {
		t.Errorf("the body with code = %q, want %q", code, want)
	}
	body, _ := find(t, rows(t, home, "items"), "number", "1")["body"].(string)
	for _, want := range []string{
		"@Ada", "| A | B |", "| 1 | 2 |", "```go\nx := 1\n```", "- one\n- two", "![](" + asset4 + ")",
		"[the second](http://127.0.0.1:7699/ui/item/FRITZ-2)", "[by id](http://127.0.0.1:7699/ui/item/FRITZ-2)",
		"[not moved](https://app.plane.so/acme/browse/SLING-1/)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the body has no %q:\n%s", want, body)
		}
	}
	for _, no := range []string{"OverSire block", "generated text"} {
		if strings.Contains(body, no) {
			t.Errorf("the body has %q:\n%s", no, body)
		}
	}
}

func TestLoadNextNumber(t *testing.T) {
	for _, tc := range []struct {
		name        string
		event, mark string
		want        string
	}{
		{"the pull", "", "", "3"},
		{"an event", "FRITZ-40", "FRITZ-7", "41"},
		{"a read mark", "FRITZ-7", "FRITZ-50", "51"},
		{"a deleted item", "", "", "61"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testHome(t)
			if tc.event != "" {
				addEvents(t, filepath.Join(home, "data"), event.Draft{ID: "t:1", Kind: "comment.created", Item: tc.event})
			}
			if tc.mark != "" {
				put(t, home, "read-marks", tc.mark, obj{"id": tc.mark})
			}
			f := newFolder(t)
			f.project("FRITZ", pidF, v1Item(fid(2), 2, "FRITZ-backlog"))
			if tc.name == "a deleted item" {
				f.put("FRITZ/items/0002.json", v1List(v1Item(fid(3), 60, "FRITZ-backlog", "deleted_at", t1)))
			}
			f.mustLoad(home, "FRITZ")
			find(t, rows(t, home, "projects"), "next_number", tc.want)
		})
	}
}

func TestLoadCrossProject(t *testing.T) {
	home := testHome(t)
	f := fullPulls(t)
	f.mustLoad(home, "FRITZ")
	linked := find(t, rows(t, home, "relations"), "kind", tracker.RelatesTo, "other_item", sid(1), "item_id", fid(1))
	want := row{"other_account": "plane:acme", "other_project": pidS, "other_key": "SLING-1", "other_id": "",
		"other_url": "https://app.plane.so/acme/browse/SLING-1/"}
	for column, value := range want {
		if linked[column] != value {
			t.Errorf("%s = %v, want %v", column, linked[column], value)
		}
	}

	f.mustLoad(home, "SLING")
	for _, r := range rows(t, home, "relations") {
		if r["other_id"] == "" {
			t.Errorf("a linked row stays: %v", r)
		}
	}
	withStore(t, home, func(d *ticketData) {
		all, err := d.tickets.Relations(context.Background(), []string{fid(1), sid(1), fid(5)})
		if err != nil {
			t.Fatal(err)
		}
		for from, to := range map[string]string{fid(1): sid(1), sid(1): fid(1), fid(5): sid(1)} {
			if !slices.ContainsFunc(all[from], func(r tracker.Relation) bool { return r.Other.ID == to }) {
				t.Errorf("%s does not show %s: %+v", from, to, all[from])
			}
		}
	})
}

// A target that no pull has stays while it can be in a project that a later load brings, or has a key elsewhere.
func TestLoadUnpulledTarget(t *testing.T) {
	const unknown, elsewhere, deleted, later = "91000000-0000-4000-8000-000000000001", "92000000-0000-4000-8000-000000000002",
		"93000000-0000-4000-8000-000000000003", "94000000-0000-4000-8000-000000000004"
	for _, tc := range []struct {
		name  string
		pulls []string          // beside FRITZ, SLING and TREBI
		rows  map[string]string // the key of each linked row of FRITZ-1, by target
		notes []string
	}{
		{"not each pull is complete", nil,
			map[string]string{sid(1): "SLING-1", unknown: "", elsewhere: "ZZZ-3", later: "CAR-9"},
			[]string{
				"FRITZ-1: the blocks relation to 91000000 stays with no key: not each project that moves has a complete pull",
				"FRITZ-1: the duplicate relation to SLING-9 does not move: no pull has the item",
			}},
		{"each pull is complete", []string{"CAR", "OVERSIRE", "TOWERTAIL"},
			map[string]string{sid(1): "SLING-1", elsewhere: "ZZZ-3"},
			[]string{
				"FRITZ-1: the blocks relation to 91000000 does not move: no pull has the item",
				"FRITZ-1: the duplicate relation to SLING-9 does not move: no pull has the item",
				"FRITZ-1: the relatesTo relation to CAR-9 does not move: no pull has the item",
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testHome(t)
			f := fullPulls(t)
			f.project("TREBI", pidX)
			for n, project := range tc.pulls {
				f.project(project, fmt.Sprintf("a0000000-0000-4000-8000-%012d", n))
			}
			one := "FRITZ/item/" + fid(1) + "/"
			f.put(one+"relations.json", obj{"blocking": []any{fid(2), unknown}, "duplicate": []any{deleted},
				"relates_to": []any{sid(1), elsewhere, later}})
			named := func(id, key string) obj {
				return obj{"verb": "updated", "field": "relates_to", "old_identifier": id, "new_value": key, "created_at": t1}
			}
			f.put(one+"activities.2.json", v1List(named(elsewhere, "ZZZ-3"), named(deleted, "SLING-9"), named(later, "CAR-9")))

			report := f.mustLoad(home, "FRITZ")
			linked := map[string]string{}
			for _, r := range rows(t, home, "relations") {
				if r["other_id"] == "" {
					linked[r["other_item"].(string)] = r["other_key"].(string)
				}
			}
			if !maps.Equal(linked, tc.rows) {
				t.Errorf("linked rows = %v, want %v", linked, tc.rows)
			}
			var notes []string
			for _, n := range report.Notes {
				if strings.Contains(n, " relation to ") {
					notes = append(notes, n)
				}
			}
			slices.Sort(notes)
			slices.Sort(tc.notes)
			if !slices.Equal(notes, tc.notes) {
				t.Errorf("notes = %q, want %q", notes, tc.notes)
			}
			out, err := (&Compare{Projects: []string{"FRITZ"}, Dir: f.dir, Home: home}).Run(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range out.Lines {
				if len(l.Differences) > 0 {
					t.Errorf("after a load, %s: %q", l.Kind, l.Differences)
				}
			}
		})
	}
}

func TestLoadParentOtherProject(t *testing.T) {
	home := testHome(t)
	report := fullPulls(t).mustLoad(home, "FRITZ", "SLING")
	if parent := find(t, rows(t, home, "items"), "id", fid(5))["parent_id"]; parent != "" {
		t.Errorf("parent = %v", parent)
	}
	find(t, rows(t, home, "relations"), "kind", tracker.RelatesTo, "item_id", sid(1), "other_id", fid(5))
	if !slices.Contains(report.Notes, "FRITZ-5: the parent SLING-1 is of another project, so it is a related item") {
		t.Errorf("notes = %q", report.Notes)
	}
}

func TestLoadDuplicateWithoutTarget(t *testing.T) {
	home := testHome(t)
	f := newFolder(t)
	f.project("FRITZ", pidF, v1Item(fid(1), 1, "FRITZ-backlog"))
	f.put("FRITZ/intake-v1/0001.json", v1List(obj{"id": "in1", "issue": fid(1), "status": 2, "duplicate_to": fid(9)}))
	report := f.mustLoad(home, "FRITZ")
	find(t, rows(t, home, "items"), "id", fid(1), "triage", "duplicate", "duplicate_of", "")
	note := "FRITZ-1: the item that it duplicates is not in this load, so the duplicate has no target"
	if !slices.Contains(report.Notes, note) {
		t.Errorf("notes = %q", report.Notes)
	}
	out, err := (&Compare{Projects: []string{"FRITZ"}, Dir: f.dir, Home: home}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The target that does not move is no silent loss.
	for _, l := range out.Lines {
		if l.Kind == "intake duplicate" && len(l.Differences) != 1 {
			t.Errorf("differences = %q", l.Differences)
		}
	}
}

func TestLoadEpicEventKey(t *testing.T) {
	home := testHome(t)
	fullPulls(t).mustLoad(home, "FRITZ")
	want := source.Epic{ID: "m1", Project: session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "acme"}, ID: pidF}}.EventKey()
	if got := find(t, rows(t, home, "epics"), "id", "m1")["event_key"]; got != want {
		t.Errorf("event_key = %v, want %s", got, want)
	}
}

func TestLoadUser(t *testing.T) {
	two := []any{obj{"id": "u-ada", "display_name": "Ada", "email": "ada@example.com"}, obj{"id": "u-bea", "display_name": "Bea"}}
	for _, tc := range []struct {
		name, user string
		members    []any
		local      bool // the store has a user and an item of this user
		want       string
		err        string
	}{
		{name: "the one person", want: "u-ada"},
		{name: "two persons", members: two, err: "give --user"},
		{name: "by address", members: two, user: "ADA@example.com", want: "u-ada"},
		{name: "by name", members: two, user: "bea", want: "u-bea"},
		{name: "not a member", user: "Zed", err: `no member of the projects is "Zed"`},
		{name: "the user of the store moves to the member", local: true, want: "u-ada"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testHome(t)
			f := newFolder(t)
			f.project("FRITZ", pidF, v1Item(fid(1), 1, "FRITZ-backlog"))
			if tc.members != nil {
				f.put("FRITZ/members/0001.json", tc.members)
			}
			var local string
			if tc.local {
				withStore(t, home, func(d *ticketData) {
					me, err := d.tickets.EnsureUser(context.Background(), "me")
					if err != nil {
						t.Fatal(err)
					}
					results, err := d.tickets.Apply(context.Background(), tracker.Batch{Ops: []tracker.Op{
						tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "LOCAL", Name: "Local", Lead: me.ID}}}})
					if err != nil {
						t.Fatal(err, results)
					}
					local = me.ID
				})
			}
			_, err := (&Load{Projects: []string{"FRITZ"}, Dir: f.dir, Home: home, User: tc.user, Out: io.Discard}).Run(
				context.Background())
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			people := rows(t, home, "people")
			find(t, people, "id", tc.want, "user", "1")
			if tc.local {
				find(t, rows(t, home, "projects"), "key", "LOCAL", "lead", tc.want)
				if slices.ContainsFunc(people, func(r row) bool { return r["id"] == local }) {
					t.Errorf("the old user stays: %v", people)
				}
			}
		})
	}
}

func TestLoadTakesAPull(t *testing.T) {
	home := testHome(t)
	fake := newFake(t)
	f := newFolder(t)
	if err := fake.pull(f.dir).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	report := f.mustLoad(home, "ENG")
	want := []ProjectCount{{Key: "ENG", Items: 6, Comments: 1, Files: 3, Epics: 0, Relations: 0}}
	if !reflect.DeepEqual(report.Projects, want) {
		t.Errorf("counts = %+v, notes = %q", report.Projects, report.Notes)
	}
}

// put writes one record of the store of the daemon.
func put(t *testing.T, home, collection, id string, record any) {
	t.Helper()
	withRecords(t, home, func(log *fleet.Records) {
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		c := fleet.NewCollection[json.RawMessage](log, collection, func() string { return "mbp" })
		if err := c.Put(id, data); err != nil {
			t.Fatal(collection, id, err)
		}
	})
}

func withRecords(t *testing.T, home string, fn func(*fleet.Records)) {
	t.Helper()
	withState(t, filepath.Join(home, "data"), func(db *corestore.DB) {
		fn(fleet.NewRecords(db, webserver.RecordShapes(), time.Now))
	})
}

// withState opens core.db of the folder data for fn and closes it: a load needs a home that no one has open.
func withState(t *testing.T, data string, fn func(*corestore.DB)) {
	t.Helper()
	db, err := corestore.Open(t.Context(), filepath.Join(data, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := fleet.MoveState(t.Context(), data, db); err != nil {
		t.Fatal(err)
	}
	fn(db)
}

// records gives all records of the collections, by collection/id.
func records(t *testing.T, home string) map[string]string {
	t.Helper()
	out := map[string]string{}
	withRecords(t, home, func(log *fleet.Records) {
		for _, name := range fleet.Synced() {
			all, err := log.Records(name)
			if err != nil {
				t.Fatal(err)
			}
			for id, r := range all {
				out[name+"/"+id] = string(r)
			}
		}
	})
	return out
}

func refOf(vendor, account, project string) obj {
	return obj{"account": obj{"provider": vendor, "id": account}, "id": project}
}

func itemRefOf(projectRef obj, id, key string) obj {
	url := "https://app.plane.so/acme/browse/" + key + "/"
	return obj{"project": projectRef, "id": id, "key": key, "url": url}
}

func subjectOf(kind string, ref obj) obj { return obj{"kind": kind, "ref": ref} }

// writeReferences writes each place of a home that names items and projects, for FRITZ and for a project that does
// not move.
func writeReferences(t *testing.T, home string) {
	t.Helper()
	fritz, other := refOf("plane", "acme", pidF), refOf("plane", "acme", pidX)
	one := itemRefOf(fritz, fid(1), "FRITZ-1")
	key := "acme/" + pidF
	at := "2026-01-02T10:00:00Z"
	put(t, home, "item-areas", key+"/"+fid(1), obj{"id": key + "/" + fid(1), "item": one, "areas": []string{"api"},
		"source": "user", "updatedAt": at})
	put(t, home, "pins", "item:FRITZ-1", obj{"id": "item:FRITZ-1", "subject": subjectOf("item", one)})
	put(t, home, "memory", "vision-"+key, obj{"id": "vision-" + key, "scope": "project", "scopeRef": subjectOf("project", fritz),
		"text": "Small and fast", "kind": "vision", "source": "user", "updatedAt": at})
	put(t, home, "suggestions", "s1", obj{"id": "s1", "subject": subjectOf("item", one), "kind": "plan", "title": "Order",
		"body": "", "state": "open", "dedupeKey": "d", "subjectVersion": "1", "createdAt": at, "expiresAt": at,
		"proposal": obj{"type": "plan", "plan": obj{
			"order":     []any{obj{"item": one, "lane": "a", "after": one, "reason": ""}},
			"relations": []any{}, "areas": []any{},
			"triggers": []any{obj{"kind": "done", "subject": subjectOf("item", one), "at": at}},
		}}})
	put(t, home, "changed-paths", key+"/"+fid(1), obj{"id": key + "/" + fid(1), "subject": subjectOf("item", one),
		"paths": []string{"a.go"}, "at": at})
	put(t, home, "queue-lanes", key, obj{"project": key, "lanes": []any{obj{"items": []string{"FRITZ-1"}}}})
	put(t, home, "ai-outputs", "groom-review:"+key, obj{"id": "groom-review:" + key, "kind": "groom-review", "subject": key,
		"hash": "h", "body": obj{}, "at": at})
	put(t, home, "area-catalog", key, obj{"project": key, "updatedAt": at, "areas": []any{}})
	put(t, home, "queue-autopilot-items", "a1", obj{"key": "FRITZ-1", "project": key, "step": "plan", "state": "running",
		"startedAt": at, "updatedAt": at})
	put(t, home, "read-marks", "FRITZ-1", obj{"id": "FRITZ-1", "readAt": at})
	// A record of a project that does not move.
	put(t, home, "item-areas", "acme/"+pidX+"/x1", obj{"id": "acme/" + pidX + "/x1",
		"item": itemRefOf(other, "x1", "TREBI-1"), "areas": []string{"ui"}, "source": "user", "updatedAt": at})

	book, err := settings.Open(settings.Options{Path: filepath.Join(home, "settings.json"), Machine: "mbp", Rows: noRows{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := book.Edit(context.Background(), event.Actor{Type: event.ActorHuman, Name: "Ada", Via: "cli"}, settings.Projects,
		func(v map[string]any) error {
			v["picked"], v["allOf"] = []any{key, "acme/" + pidX}, []any{"acme"}
			v["orca"] = map[string]any{"roots": map[string]any{key: "/work/fritz"}}
			return nil
		}); err != nil {
		t.Fatal(err)
	}

	projectJSON, itemJSON := marshal(t, fritz), marshal(t, one)
	for name, text := range map[string]string{
		"data/automation/epics.json": `{"` + key + `/m1":{"closed":true},"acme/` + pidX + `/m9":{}}`,
		"data/sessions.json":         `{"sessions":[{"item":` + itemJSON + `}]}`,
		"data/groom/FRITZ.jsonl":     `{"project":` + projectJSON + `,"item":` + itemJSON + "}\n" + `{"project":` + marshal(t, other) + "}\n",
		"data/snaps/s1/basket.json":  `{"id":"` + fid(1) + `","url":"https://app.plane.so/acme/browse/FRITZ-1/"}`,
		"data/runbooks/r1.json":      `{"item":` + itemJSON + `}`,
		"data/usage-state.json":      `{"items":[` + itemJSON + `]}`,
		// The last record names two items that Plane got after the pull.
		"data/relations.json":          `{"FRITZ-1":{},"TREBI-1":{"relations":[{"item":{"key":"FRITZ-2"}}]},"TREBI-2":{"relations":[]},"FRITZ-98":{"relations":[{"item":{"key":"FRITZ-99","project":` + projectJSON + `}}]}}`,
		"data/catalog.json":            `{"projects":["` + key + `"]}`,
		"data/old/sessions.json":       `{"sessions":[{"item":` + itemJSON + `}]}`, // no program reads it
		"data/visor/session/log.jsonl": `{"text":"` + key + `"}`,
	} {
		writeFile(t, filepath.Join(home, filepath.FromSlash(name)), text)
	}
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRewriteReferences(t *testing.T) {
	home := testHome(t)
	writeReferences(t, home)
	before := records(t, home)
	f := fullPulls(t)
	withStore(t, home, func(*ticketData) { // as a daemon that runs
		var out strings.Builder
		if err := (&Load{Projects: []string{"FRITZ"}, Dir: f.dir, Home: home, Out: &out}).Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.String(), "No open order.") {
			t.Errorf("check = %q", out.String())
		}
	})
	if !reflect.DeepEqual(records(t, home), before) {
		t.Errorf("the check changed the records")
	}
	report := f.mustLoad(home, "FRITZ")
	after := records(t, home)

	key, newKey := "acme/"+pidF, "home/"+pidF
	for _, name := range []string{"item-areas/" + newKey + "/" + fid(1), "pins/item:FRITZ-1", "memory/vision-" + newKey,
		"suggestions/s1", "changed-paths/" + newKey + "/" + fid(1), "queue-lanes/" + newKey,
		"ai-outputs/groom-review:" + newKey, "area-catalog/" + newKey, "queue-autopilot-items/a1"} {
		record, ok := after[name]
		switch {
		case !ok:
			t.Errorf("%s is not there: %v", name, after)
		case strings.Contains(record, key) || strings.Contains(record, `"plane"`) || strings.Contains(record, "app.plane.so"):
			t.Errorf("%s = %s", name, record)
		}
	}
	for name := range after {
		if strings.Contains(name, key) {
			t.Errorf("the old record %s stays", name)
		}
	}
	for _, name := range []string{"read-marks/FRITZ-1", "item-areas/acme/" + pidX + "/x1"} {
		if after[name] != before[name] {
			t.Errorf("%s = %s, was %s", name, after[name], before[name])
		}
	}

	var doc struct {
		Sections map[string]struct {
			Value settings.ProjectsSettings `json:"value"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(readText(t, filepath.Join(home, "settings.json"))), &doc); err != nil {
		t.Fatal(err)
	}
	got := doc.Sections["projects"].Value
	picked := []string{newKey, "acme/" + pidX, "acme/" + pidS}
	if !reflect.DeepEqual(got.Picked, picked) || len(got.AllOf) != 0 || got.Orca.Roots[newKey] != "/work/fritz" || len(got.Orca.Roots) != 1 {
		t.Errorf("settings = %+v", got)
	}

	web := "http://127.0.0.1:7699/ui/item/FRITZ-1"
	for name, want := range map[string][]string{
		"data/automation/epics.json": {newKey + "/m1", "acme/" + pidX + "/m9"},
		"data/sessions.json":         {`"oversire"`, web},
		"data/groom/FRITZ.jsonl":     {`"oversire"`, web, `"id":"` + pidX + `"`, `"plane"`},
		"data/snaps/s1/basket.json":  {web},
		"data/runbooks/r1.json":      {`"home"`, web},
		"data/usage-state.json":      {`"home"`, web},
		"data/relations.json":        {"TREBI-2"},
		"data/catalog.json":          {key},
		"data/old/sessions.json":     {`"acme"`},
	} {
		text := readText(t, filepath.Join(home, filepath.FromSlash(name)))
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s has no %q: %s", name, w, text)
			}
		}
	}
	if text := readText(t, filepath.Join(home, "data", "relations.json")); strings.Contains(text, "FRITZ") {
		t.Errorf("relations.json = %s", text)
	}
	if !slices.Contains(report.Places, "record memory/vision-"+key) || !slices.Contains(report.Places, "settings projects") {
		t.Errorf("places = %q", report.Places)
	}
}

// TestRefs: refs finds nothing after a load, and names a new place.
func TestRefs(t *testing.T) {
	home := testHome(t)
	writeReferences(t, home)
	fullPulls(t).mustLoad(home, "FRITZ")
	var out bytes.Buffer
	refs := &Refs{Home: home, Out: &out}
	if err := refs.Run(context.Background()); err != nil {
		t.Errorf("refs: %v\n%s", err, out.String())
	}
	writeFile(t, filepath.Join(home, "data", "later.json"), `{"root":"acme/`+pidF+`"}`)
	out.Reset()
	if err := refs.Run(context.Background()); err == nil || !strings.Contains(out.String(), "later.json") {
		t.Errorf("refs: %v\n%s", err, out.String())
	}
}

func TestRecordsAfterMove(t *testing.T) {
	home := testHome(t)
	writeReferences(t, home)
	fullPulls(t).mustLoad(home, "FRITZ")
	after := records(t, home)

	ctx := context.Background()
	var adapter source.Tracker
	project := session.ProjectRef{Account: vendors.AccountID{Provider: vendors.BuiltinID, ID: vendors.BuiltinAccount}, ID: pidF}
	withStore(t, home, func(d *ticketData) {
		made, err := oversire.Descriptor(d.tickets, func() string { return "" }).Make(
			vendors.Account{ID: project.Account})
		if err != nil {
			t.Fatal(err)
		}
		adapter = made.(source.Tracker)

		// opens reads a ref of a record through the built-in tracker.
		opens := func(name string, data json.RawMessage) {
			t.Helper()
			var r session.ItemRef
			if err := json.Unmarshal(data, &r); err != nil {
				t.Fatal(name, err)
			}
			got, err := adapter.Item(ctx, r)
			if err != nil || got.Key != "FRITZ-1" || r.Project.Account != project.Account {
				t.Errorf("%s: %+v opens %q, %v", name, r, got.Key, err)
			}
		}
		var pin struct {
			Subject struct {
				Ref json.RawMessage `json:"ref"`
			} `json:"subject"`
		}
		var suggestion struct {
			Subject struct {
				Ref json.RawMessage `json:"ref"`
			} `json:"subject"`
			Proposal struct {
				Plan struct {
					Order []struct {
						After json.RawMessage `json:"after"`
					} `json:"order"`
					Triggers []struct {
						Subject struct {
							Ref json.RawMessage `json:"ref"`
						} `json:"subject"`
					} `json:"triggers"`
				} `json:"plan"`
			} `json:"proposal"`
		}
		if err := json.Unmarshal([]byte(after["pins/item:FRITZ-1"]), &pin); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(after["suggestions/s1"]), &suggestion); err != nil {
			t.Fatal(err)
		}
		opens("the favorite", pin.Subject.Ref)
		opens("the suggestion", suggestion.Subject.Ref)
		opens("the plan of the suggestion", suggestion.Proposal.Plan.Order[0].After)
		opens("the trigger of the suggestion", suggestion.Proposal.Plan.Triggers[0].Subject.Ref)
	})

	withRecords(t, home, func(log *fleet.Records) {
		board := work.NewBoard(work.Options{Store: log, Machine: func() string { return "mbp" }})
		areas, err := board.Areas()
		if err != nil || !slices.Equal(areas["FRITZ-1"], []string{"api"}) {
			t.Errorf("areas = %v, %v", areas, err)
		}
		if vision, err := board.Vision(project); err != nil || vision != "Small and fast" {
			t.Errorf("vision = %q, %v", vision, err)
		}
	})
	if _, ok := after["read-marks/FRITZ-1"]; !ok {
		t.Error("the read mark is not there")
	}
}

func TestOtherProjectsStay(t *testing.T) {
	home := testHome(t)
	other := refOf("plane", "acme", pidX)
	x := itemRefOf(other, "x1", "TREBI-1")
	at := "2026-01-02T10:00:00Z"
	put(t, home, "item-areas", "acme/"+pidX+"/x1", obj{"id": "acme/" + pidX + "/x1", "item": x, "areas": []string{"ui"},
		"source": "user", "updatedAt": at})
	put(t, home, "pins", "item:TREBI-1", obj{"id": "item:TREBI-1", "subject": subjectOf("item", x)})
	put(t, home, "agent-accounts", "claude:ocral", obj{"id": "claude:ocral", "harness": "claude", "provider": "anthropic",
		"login": "subscription", "env": []any{}, "label": "acme", "updatedAt": at})
	file := filepath.Join(home, "data", "sessions.json")
	writeFile(t, file, "{ \"sessions\": [ "+marshal(t, x)+" ] }")
	before, text := records(t, home), readText(t, file)

	fullPulls(t).mustLoad(home, "FRITZ")
	if after := records(t, home); !reflect.DeepEqual(after, before) {
		t.Errorf("records = %v, were %v", after, before)
	}
	if got := readText(t, file); got != text {
		t.Errorf("the file = %s", got)
	}
}

func TestRefsUnknownPlace(t *testing.T) {
	fritz := refOf("plane", "acme", pidF)
	for name, tc := range map[string]struct {
		place func(t *testing.T, home string)
		want  string
	}{
		"a new file": {func(t *testing.T, home string) {
			writeFile(t, filepath.Join(home, "data", "new-thing.json"), `{"account":"acme","project":"`+pidF+`"}`)
		}, "new-thing.json"},
		"a new collection": {func(t *testing.T, home string) {
			put(t, home, "jobs", "j1", obj{"id": "j1", "kind": "k", "trigger": obj{"type": "manual"},
				"scope": []any{subjectOf("project", fritz)}, "enabled": false, "autonomy": "suggest"})
		}, "record jobs/j1"},
		"a new setting": {func(t *testing.T, home string) {
			writeFile(t, filepath.Join(home, "settings.json"),
				`{"v":1,"sections":{"linking":{"value":{"boards":["acme/`+pidF+`"]}}}}`)
		}, "settings"},
		"an open order": {func(t *testing.T, home string) {
			order := obj{"state": "queued", "item": itemRefOf(fritz, fid(1), "FRITZ-1")}
			withRecords(t, home, func(log *fleet.Records) {
				_, err := log.Apply([]fleet.StoreOp{{Schema: fleet.StoreSchema, Collection: "work-orders", ID: "o1",
					Op: fleet.StorePut, Record: []byte(marshal(t, order)), HLC: "000000000000001-000000-mbp", Device: "mbp"}})
				if err != nil {
					t.Fatal(err)
				}
			})
		}, "the work order o1 is not done"},
	} {
		t.Run(name, func(t *testing.T) {
			home := testHome(t)
			tc.place(t, home)
			before := records(t, home)
			f := fullPulls(t)
			check := (&Load{Projects: []string{"FRITZ"}, Dir: f.dir, Home: home, Out: io.Discard}).Check(context.Background())
			_, err := f.load(home, "FRITZ")
			for _, got := range []error{check, err} {
				if got == nil || !strings.Contains(got.Error(), tc.want) {
					t.Fatalf("err = %v", got)
				}
			}
			if items := rows(t, home, "items"); len(items) != 0 || !reflect.DeepEqual(records(t, home), before) {
				t.Errorf("the load changed the home: %v", items)
			}
		})
	}
}

func TestCopyIsQuiet(t *testing.T) {
	testHome(t)
	user, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	real, data := filepath.Join(user, ".config", "oversire", "daemon"), filepath.Join(user, ".local", "share", "oversire")
	for path, text := range map[string]string{
		filepath.Join(real, "config.json"): `{"name":"mbp","hub":"https://hub.example.com","device":"d1","roles":["serve","runner"],` +
			`"keepAwake":true}`,
		filepath.Join(real, "settings.json"): `{"v":1,"sections":{"repos":{"value":{"repos":["a/b"],"orgs":["a"]}},` +
			`"backup":{"value":{"folder":"/backup","keepDays":30}},` +
			`"agents":{"value":{"aiMode":"auto","startLabel":"go","botUser":"bot"}}}}`,
		filepath.Join(real, "group.json"):                   `{}`,
		filepath.Join(real, "token"):                        "secret",
		filepath.Join(data, "vendor-accounts.json"):         `{}`,
		filepath.Join(data, "owner.json"):                   `{}`,
		filepath.Join(data, "sessions.json"):                `{}`,
		filepath.Join(data, "runbooks", "r1.json"):          `{}`,
		filepath.Join(data, "automation", "epics.json"):     `{}`,
		filepath.Join(data, "tickets", "files", "ab", "cd"): "bytes",
		filepath.Join(data, "snaps", "s1", "basket.json"):   `{}`,
		filepath.Join(data, "snaps", "s1", "1.png"):         "picture",
	} {
		writeFile(t, path, text)
	}
	addEvents(t, data, event.Draft{ID: "t:0", Kind: "comment.created", Item: "A-1", Project: "a"})
	withLog := func(data string, fn func(*fleet.Records)) {
		withState(t, data, func(db *corestore.DB) { fn(fleet.NewRecords(db, webserver.RecordShapes(), time.Now)) })
	}
	withLog(data, func(log *fleet.Records) {
		c := fleet.NewCollection[json.RawMessage](log, "read-marks", func() string { return "mbp" })
		if err := c.Put("A-1", json.RawMessage(`{"id":"A-1"}`)); err != nil {
			t.Fatal(err)
		}
	})
	put := func(log *fleet.Records, collection, id, record string) {
		c := fleet.NewCollection[json.RawMessage](log, collection, func() string { return "mbp" })
		if err := c.Put(id, json.RawMessage(record)); err != nil {
			t.Fatal(collection, err)
		}
	}
	withLog(data, func(log *fleet.Records) {
		at := `"2026-01-02T10:00:00Z"`
		put(log, "queue-lanes", "a", `{"project":"a","identifier":"A","pins":["A-1"],"entries":[{"key":"A-1","title":"x",`+
			`"condition":"","added":`+at+`,"source":"you"}]}`)
		put(log, "queue-autopilot", "a", `{"project":"a","identifier":"A","mode":"on","updatedAt":`+at+`}`)
		put(log, "queue-autopilot-items", "A-1", `{"key":"A-1","project":"a","step":"plan","state":"running","startedAt":`+at+
			`,"updatedAt":`+at+`}`)
		put(log, "jobs", "j", `{"id":"j","kind":"digest","trigger":{"type":"manual"},"scope":[],"enabled":true,"autonomy":"suggest"}`)
	})
	settingsBefore := readText(t, filepath.Join(real, "settings.json"))

	bin := t.TempDir()
	for _, name := range []string{"sandbox-exec", "git", "oversire"} {
		writeFile(t, filepath.Join(bin, name), "")
	}
	missing := ""
	lookup := func(name string) (string, error) {
		if name == missing {
			return "", exec.ErrNotFound
		}
		return filepath.Join(bin, name), nil
	}

	to := filepath.Join(t.TempDir(), "copy")
	missing = "sandbox-exec"
	if err := (&Copy{To: to, Lookup: lookup, Out: io.Discard}).Run(context.Background()); err == nil {
		t.Error("a copy with no sandbox")
	}
	if _, err := os.Stat(to); !os.IsNotExist(err) {
		t.Errorf("the refused copy wrote: %v", err)
	}
	missing = ""
	var out strings.Builder
	if err := (&Copy{To: to, Lookup: lookup, Out: &out}).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	to, err = filepath.EvalSymlinks(to)
	if err != nil {
		t.Fatal(err)
	}
	// Each start command has the sandbox.
	if started := strings.Count(out.String(), "daemon run"); started != 1 ||
		!strings.Contains(out.String(), "sandbox-exec -f "+strconv.Quote(filepath.Join(to, "quiet.sb"))) {
		t.Errorf("output = %s", out.String())
	}
	profile := readText(t, filepath.Join(to, "quiet.sb"))
	for _, want := range []string{"(deny file-write*)", "(deny network*)", "(deny process-exec*)", strconv.Quote(to),
		`(local ip "localhost:7795")`, "oversire", "git-core"} {
		if !strings.Contains(profile, want) {
			t.Errorf("the profile has no %s:\n%s", want, profile)
		}
	}

	var cfg config.Config
	if err := json.Unmarshal([]byte(readText(t, filepath.Join(to, "config.json"))), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Hub != "" || cfg.Paired() || cfg.KeepAwake || !slices.Equal(cfg.Roles, []string{"serve"}) || cfg.Machine() != "mbp" ||
		cfg.ServeOrDefault().ListenPort() == config.DefaultPort || cfg.ServeOrDefault().UseTailscale() || cfg.DataDir != "" {
		t.Errorf("config = %+v", cfg)
	}
	for _, name := range []string{"group.json", "token", "data/vendor-accounts.json", "data/leases.json", "data/sessions.json",
		"data/runbooks", "data/snaps/s1/1.png"} {
		if _, err := os.Stat(filepath.Join(to, filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Errorf("%s is in the copy: %v", name, err)
		}
	}
	for _, name := range []string{"data/automation/epics.json", "data/tickets/files/ab/cd", "data/snaps/s1/basket.json"} {
		if _, err := os.Stat(filepath.Join(to, filepath.FromSlash(name))); err != nil {
			t.Error(err)
		}
	}
	// The daemon of the copy has the state, so it answers each read.
	withState(t, filepath.Join(to, "data"), func(db *corestore.DB) {
		keeper := fleet.NewKeeper(fleet.KeeperOptions{Book: fleet.NewLeaseBook(db, time.Now),
			DB: db, Self: "mbp", IsHome: func() bool { return true }})
		if !keeper.Owns() {
			t.Error("the daemon of the copy does not have the state")
		}
	})
	book, err := settings.Open(settings.Options{Path: filepath.Join(to, "settings.json"), Machine: "mbp", Rows: noRows{}})
	if err != nil {
		t.Fatal(err)
	}
	set := book.Now()
	if len(set.Repos.Repos) != 0 || len(set.Repos.Orgs) != 0 || set.Backup.Folder != "" || set.Agents.AIMode != "off" ||
		set.Agents.StartLabel != "" || set.Agents.BotUser != "" || set.Agents.WriteBack.Enabled || set.Agents.Cleanup.Auto ||
		set.Agents.CI.Cancel || set.AIJobs.Flaky || set.AIJobs.CIExplain || set.Projects.ReopenOpenParents {
		t.Errorf("settings = %+v", set)
	}
	if on := set.Project("A").CloseDoneEpics; on == nil || *on {
		t.Error("an epic of the copy closes on its own")
	}
	withLog(filepath.Join(to, "data"), func(log *fleet.Records) {
		if marks, err := log.Records("read-marks"); err != nil || marks["A-1"] == nil {
			t.Errorf("read marks = %v, %v", marks, err)
		}
		for name, want := range map[string]string{"queue-lanes": `"entries":[]`, "queue-autopilot": `"mode":"off"`,
			"queue-autopilot-items": "", "jobs": `"enabled":false`} {
			all, err := log.Records(name)
			if err != nil || (want == "") != (len(all) == 0) {
				t.Errorf("%s = %s, %v", name, all, err)
			}
			for _, record := range all {
				if !strings.Contains(string(record), want) {
					t.Errorf("%s = %s", name, record)
				}
			}
		}
	})
	if got := readText(t, filepath.Join(real, "settings.json")); got != settingsBefore {
		t.Errorf("the settings of the installed home changed: %s", got)
	}

	f := newFolder(t)
	f.project("FRITZ", pidF, v1Item(fid(1), 1, "FRITZ-backlog"))
	f.mustLoad(to, "FRITZ")
	if err := (&Copy{To: to, Lookup: lookup, Out: io.Discard}).Run(context.Background()); err == nil {
		t.Error("a second copy wrote into a folder with data")
	}
}

func TestLoadRefusesReal(t *testing.T) {
	for _, tc := range []struct {
		name          string
		installed     bool // the home of the installed daemon
		real, console bool
		typed         string
		prepare       func(t *testing.T, f folder, home string)
		want          string
	}{
		{name: "the real data with no --real", installed: true, want: "installed daemon"},
		{name: "no terminal", installed: true, real: true, want: "needs a terminal"},
		{name: "a wrong name", installed: true, real: true, console: true, typed: "SLING\n", want: "Nothing changed"},
		{name: "a second real load", real: true, console: true, typed: "FRITZ\n", want: "has the project FRITZ already",
			prepare: func(t *testing.T, f folder, home string) { f.mustLoad(home, "FRITZ") }},
		{name: "a running daemon", want: "core.db", prepare: func(t *testing.T, _ folder, home string) {
			d, err := openData(context.Background(), filepath.Join(home, "data"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = d.close() })
		}},
		{name: "an open order", want: "the work order o1 is not done", prepare: func(t *testing.T, _ folder, home string) {
			order := obj{"state": "queued", "item": itemRefOf(refOf("plane", "acme", pidF), fid(1), "FRITZ-1")}
			withRecords(t, home, func(log *fleet.Records) {
				_, err := log.Apply([]fleet.StoreOp{{Schema: fleet.StoreSchema, Collection: "work-orders", ID: "o1",
					Op: fleet.StorePut, Record: []byte(marshal(t, order)), HLC: "000000000000001-000000-mbp", Device: "mbp"}})
				if err != nil {
					t.Fatal(err)
				}
			})
		}},
		{name: "a pull that is not complete", want: "not complete", prepare: func(_ *testing.T, f folder, _ string) {
			f.put("FRITZ/pull.json", marker{Project: "FRITZ", ProjectID: pidF, Workspace: "acme"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testHome(t)
			if tc.installed {
				user, err := os.UserHomeDir()
				if err != nil {
					t.Fatal(err)
				}
				home = filepath.Join(user, ".config", "oversire", "daemon")
				writeFile(t, filepath.Join(home, "config.json"), `{"serve":{"tailscale":false}}`)
			}
			f := fullPulls(t)
			if tc.prepare != nil {
				tc.prepare(t, f, home)
			}
			l := &Load{Projects: []string{"FRITZ"}, Dir: f.dir, Home: home, Real: tc.real, Terminal: tc.console,
				In: strings.NewReader(tc.typed), Out: io.Discard}
			if _, err := l.Run(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v", err)
			}
		})
	}
}
