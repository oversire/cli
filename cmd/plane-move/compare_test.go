package main

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const tid = "70000000-0000-4000-8000-000000000001" // an item of TREBI, which does not move

// comparePulls are fullPulls with a row for each kind of the report.
func comparePulls(t *testing.T) folder {
	t.Helper()
	f := fullPulls(t)
	f.put("FRITZ/intake-v1/0002.json", v1List(
		// A second item shows a picture of the first one.
		obj{"id": "in6", "issue": fid(6), "status": -1, "issue_detail": v1Item(fid(6), 6, "FRITZ-triage",
			"description_html", "<p>Write [title](url) for a link</p><image-component src=\""+asset4+"\"></image-component>"+
				"<ol><li><p>a<br>b</p><ul><li><p>c</p><pre><code>- d<br></code></pre></li></ul></li></ol><p>e<br></p>")},
		obj{"id": "in7", "issue": fid(7), "status": 0, "issue_detail": v1Item(fid(7), 7, "FRITZ-triage",
			// Plane can have Markdown as words: a split fence, the number of a list and a picture in code.
			"description_html", "<p><code></code>`kotlin<br>val x<br>```</p><p><strong>2.</strong> two</p><p>Only 0. zero</p>"+
				"<p><code>![a label](https://example.com/p.png)</code></p>"+
				// The fence of an inline code, entities as words and an address with no host.
				"<p><code></code><code></code> <code></code><code>t-chart </code><code></code>`</p><ul><li><p>a</p></li></ul>"+
				"<p><code>&amp;#x20; &amp;amp; &amp;lt;b&amp;gt;</code> ?a=1&amp;note=2 <code>https://</code></p>"+
				// A fence in an inline code.
				"<p><code>```kotlin</code> and <code>a ```go`</code></p>")},
	))
	f.put("FRITZ/item/"+fid(3)+"/relations.json", obj{"duplicate": []any{fid(4)}, "relates_to": []any{tid}})
	f.project("TREBI", pidX, v1Item(tid, 1, "TREBI-backlog"))
	return f
}

func TestCompareFindsEach(t *testing.T) {
	home := testHome(t)
	writeReferences(t, home)
	f := comparePulls(t)
	f.mustLoad(home, "FRITZ", "SLING")

	compare := func(t *testing.T, home string) Comparison {
		t.Helper()
		out, err := (&Compare{Projects: []string{"fritz", "SLING"}, Dir: f.dir, Home: home}).Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	clean := compare(t, home)
	var kinds []string
	unmoved := map[string]int{}
	for _, l := range clean.Lines {
		if l.Project != "FRITZ" {
			continue
		}
		if name, ok := strings.CutSuffix(l.Kind, " (do not move)"); ok {
			unmoved[name] = l.Plane
			continue
		}
		kinds = append(kinds, l.Kind)
		if l.Plane == 0 {
			t.Errorf("the fixtures have no %s", l.Kind)
		}
	}
	for _, l := range clean.Lines {
		if len(l.Differences) > 0 {
			t.Errorf("after a load, %s %s: %q", l.Project, l.Kind, l.Differences)
		}
	}
	if !slices.Equal(kinds, compareKinds) {
		t.Fatalf("kinds = %q", kinds)
	}
	want := map[string]int{"relations start_before": 1, "relations finish_before": 0, "relations implements": 0}
	if !maps.Equal(unmoved, want) {
		t.Errorf("the kinds that do not move = %v", unmoved)
	}

	sqlDamage := func(statement string) func(*testing.T, string) {
		return func(t *testing.T, home string) {
			t.Helper()
			db, err := sql.Open("sqlite", filepath.Join(home, "data", "core.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			result, err := db.Exec(statement)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("%s: %d rows, %v", statement, n, err)
			}
		}
	}
	item := func(set string, number string) func(*testing.T, string) {
		return sqlDamage("UPDATE items SET " + set + " WHERE project_id = '" + pidF + "' AND number = " + number)
	}
	// A ref to an item that the store does not have.
	lost := itemRefOf(refOf(builtinProvider, builtinID, pidF), fid(1), "FRITZ-99")
	record := func(collection, id string, value obj) func(*testing.T, string) {
		return func(t *testing.T, home string) {
			t.Helper()
			put(t, home, collection, id, value)
		}
	}
	key := builtinID + "/" + pidF

	damages := map[string]func(*testing.T, string){
		"items":             item("deleted_at = 1", "3"),
		"open items":        item("status_id = 'FRITZ-completed'", "1"),
		"numbers":           item("number = 99", "5"),
		"titles":            item("title = 'x'", "1"),
		"bodies":            item("body = body || ' more'", "1"),
		"hard breaks":       item("body = replace(body, 'a  ' || char(10), 'a' || char(10))", "6"),
		"list depth":        item("body = replace(body, '- c', 'c')", "6"),
		"states":            item("status_id = 'FRITZ-unstarted'", "5"),
		"priorities":        item("priority = 'low'", "1"),
		"labels on items":   sqlDamage("DELETE FROM item_labels"),
		"assignees":         sqlDamage("DELETE FROM item_people"),
		"dates":             item("due_day = '2027-01-01'", "1"),
		"parents":           item("parent_id = ''", "2"),
		"archived items":    item("archived_at = 0", "2"),
		"comments":          sqlDamage("DELETE FROM comments WHERE id = 'c3'"),
		"comment authors":   sqlDamage("UPDATE comments SET author = 'u-x' WHERE id = 'c1'"),
		"comment times":     sqlDamage("UPDATE comments SET created_at = 1 WHERE id = 'c1'"),
		"files":             sqlDamage("DELETE FROM files WHERE id = '" + asset1 + "'"),
		"pictures in texts": item("body = replace(body, '![]("+asset4+")', '')", "1"),
		"links":             sqlDamage("UPDATE links SET title = 'B'"),
		"bytes and hashes of files": sqlDamage(
			"UPDATE files SET sha256 = '0000' WHERE id = '" + asset1 + "'"),
		"relations blocks":    sqlDamage("DELETE FROM relations WHERE kind = 'blocks'"),
		"relations duplicate": sqlDamage("DELETE FROM relations WHERE kind = 'duplicate'"),
		"relations relatesTo": sqlDamage("DELETE FROM relations WHERE other_id = ''"),
		"relations to a linked item": sqlDamage(
			"DELETE FROM relations WHERE other_id = ''"),
		"cross-project relations inside the store": sqlDamage(
			"DELETE FROM relations WHERE kind = 'relatesTo' AND '" + fid(1) + "' IN (item_id, other_id) AND other_id != ''"),
		"epics":            sqlDamage("UPDATE epics SET deleted_at = 1 WHERE id = 'm2'"),
		"epic goals":       sqlDamage("UPDATE epics SET goal = 'x' WHERE id = 'm1'"),
		"epic dates":       sqlDamage("UPDATE epics SET target_day = '' WHERE id = 'm1'"),
		"epic members":     sqlDamage("UPDATE epic_items SET epic_id = 'm3'"),
		"intake pending":   item("triage = ''", "3"),
		"intake duplicate": item("triage = ''", "4"),
		"intake declined":  item("triage = ''", "6"),
		"intake snoozed":   item("triage = ''", "7"),
		// The data of a duplicate and of a declined item, which OverSire does not show.
		"intake duplicate: the target": item("duplicate_of = ''", "4"),
		"titles: a duplicate item":     item("title = 'x'", "4"),
		"bodies: a declined item":      item("body = body || ' more'", "6"),
		"old activities":               sqlDamage("DELETE FROM old_activity WHERE kind = 'created'"),
		"origins":                      sqlDamage("DELETE FROM origins WHERE kind = 'comment' AND old_id = 'c1'"),
		"next number":                  sqlDamage("UPDATE projects SET next_number = 3 WHERE id = '" + pidF + "'"),
		"areas": record("item-areas", key+"/"+fid(1),
			obj{"id": key + "/" + fid(1), "item": lost, "areas": []string{}, "source": "user", "updatedAt": t0}),
		"favorites":  record("pins", "item:FRITZ-1", obj{"id": "item:FRITZ-1", "subject": subjectOf("item", lost)}),
		"read marks": record("read-marks", "FRITZ-99", obj{"id": "FRITZ-99", "readAt": t0}),
		"north stars": record("memory", "vision-"+key, obj{"id": "vision-" + key, "scope": "project",
			"scopeRef": subjectOf("project", refOf("plane", "acme", pidF)), "text": "x", "kind": "vision", "source": "user",
			"updatedAt": t0}),
		"suggestions": record("suggestions", "s1", obj{"id": "s1", "subject": subjectOf("item", lost), "kind": "plan",
			"title": "x", "body": "", "state": "open", "dedupeKey": "d", "subjectVersion": "1", "createdAt": t0,
			"expiresAt": t0}),
		"other references": record("changed-paths", key+"/"+fid(1),
			obj{"id": key + "/" + fid(1), "subject": subjectOf("item", lost), "paths": []string{}, "at": t0}),
	}
	for _, kind := range compareKinds {
		if damages[kind] == nil {
			t.Errorf("no damage for the kind %s", kind)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(damages)) {
		t.Run(name, func(t *testing.T) {
			kind, _, _ := strings.Cut(name, ": ")
			damage := damages[name]
			damaged := t.TempDir()
			if err := os.CopyFS(damaged, os.DirFS(home)); err != nil {
				t.Fatal(err)
			}
			damage(t, damaged)
			for _, l := range compare(t, damaged).Lines {
				if l.Project == "FRITZ" && l.Kind == kind && len(l.Differences) != 1 {
					t.Errorf("differences = %q", l.Differences)
				}
			}
		})
	}
}

// compare reads through a daemon that loads only some items of a large project.
func TestCompareShow(t *testing.T) {
	home := testHome(t)
	f := comparePulls(t)
	f.mustLoad(home, "FRITZ")
	// An open connection is the sign of a daemon that runs.
	db, err := sql.Open("sqlite", filepath.Join(home, "data", "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("SELECT count(*) FROM items"); err != nil {
		t.Fatal(err)
	}

	epics := map[string]string{"m1": "Release", "m2": "Old"}
	var listed, asked []string
	c := &Compare{Projects: []string{"FRITZ"}, Dir: f.dir, Home: home,
		Show: func(_ context.Context, args ...string) ([]byte, error) {
			switch args[0] + " " + args[1] {
			case "epic show":
				return []byte(`{"status":"ok","data":{"title":"` + epics[args[2]] + `"}}`), nil
			case "item list": // a page of one item
				offset, err := strconv.Atoi(args[slices.Index(args, "--offset")+1])
				if err != nil {
					return nil, err
				}
				listed = append(listed, strconv.Itoa(offset))
				page := []string{`{"key":"FRITZ-1"}`, `{"key":"FRITZ-99"}`}
				return []byte(`{"status":"ok","data":{"total":2,"items":[` + page[offset] + `]}}`), nil
			}
			asked = append(asked, args[0]+" "+args[2])
			if args[0] == "intake" && args[2] == "FRITZ-3" { // it opens in the intake
				return []byte(`{"status":"ok","data":{"total":1,"items":[{"title":"Item 3"}]}}`), nil
			}
			return nil, errors.New("exit status 1: oversire: OverSire has no loaded item " + args[2] + ".")
		}}
	out, err := c.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(listed, []string{"0", "1"}) {
		t.Errorf("pages = %q", listed)
	}
	seen := 0
	for _, l := range out.Lines {
		switch l.Kind {
		case "oversire item list":
			seen++
			if !slices.Contains(l.Differences, "FRITZ-99: only in the list") || slices.Contains(l.Differences, "FRITZ-1: not in the list") ||
				len(l.Differences) != l.Plane {
				t.Errorf("item list = %d, %q", l.Plane, l.Differences)
			}
		case "oversire item show":
			seen++
			if l.Store != 1 || len(l.Differences) != l.Plane-1 || !strings.HasPrefix(l.Differences[0], "FRITZ-1: does not open: ") {
				t.Errorf("item show = %d, %d, %q", l.Plane, l.Store, l.Differences)
			}
		case "oversire epic show":
			seen++
			if l.Store != 2 || len(l.Differences) > 0 {
				t.Errorf("epic show = %d, %q", l.Store, l.Differences)
			}
		}
	}
	if seen != 3 {
		t.Errorf("lines of oversire = %d", seen)
	}
	for _, not := range []string{"intake FRITZ-1", "item FRITZ-4", "item FRITZ-6"} { // FRITZ-4 is a duplicate, FRITZ-6 declined
		if slices.Contains(asked, not) {
			t.Errorf("%s was read: %q", not, asked)
		}
	}
	if note := "FRITZ: 2 declined and duplicate items compared in the store only"; !slices.Contains(out.Notes, note) {
		t.Errorf("notes = %q", out.Notes)
	}
}
