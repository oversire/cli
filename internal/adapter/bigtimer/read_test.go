package bigtimer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	acme    = "019a0000-0000-7000-8000-0000000000a1"
	invoice = "019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6071"
	me      = `{"items":[{"uuid":"019a0000-0000-7000-8000-000000000001","name":"Ada","status":"active"},` +
		`{"uuid":"019a0000-0000-7000-8000-000000000002","name":"Bob","status":"deactivated"}]}`
)

func testdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func localZone(t *testing.T, hours int) {
	old := time.Local
	time.Local = time.FixedZone("test", hours*3600)
	t.Cleanup(func() { time.Local = old })
}

func TestFixtures(t *testing.T) {
	localZone(t, 2)
	ctx := context.Background()
	answers := adaptertest.NewAnswers()
	on := func(path, body string) { answers.On("GET", host+path, adaptertest.Answer{Body: body}) }
	items := "/v1/issues?kind=issue&limit=500&order=activity&project=" + acme
	on(items+"&status=open%2Cin_progress%2Cblocked%2Cclient_reviewing", testdata(t, "issue_page"))
	on(strings.Replace(items, "limit=500", "limit=10", 1), testdata(t, "issue_page"))
	on("/v1/issues?kind=epic&limit=500&project="+acme, testdata(t, "issue_page"))
	on("/v1/members", me)
	on("/v1/projects?limit=500", `{"items":[{"uuid":"`+acme+`","name":"Acme","issue_prefix":"ACME"}]}`)
	on("/v1/issues/"+invoice+"/history", testdata(t, "issue_history"))
	on("/v1/issues/"+invoice+"/comments", `{"items":[{"uuid":"c1","author_uuid":"019a0000-0000-7000-8000-000000000001","created_at":"2026-10-26T09:00:00Z"}]}`)
	on("/v1/issues/"+invoice+"/relations", testdata(t, "issue_relation_list"))
	changes := "/v1/changes?entity=issue%2Cissue_comment%2Cissue_relation&limit=500&since="
	on(changes+"9810", testdata(t, "changes_page"))
	on(changes+"9814", `{"changes":[{"seq":9815,"entity":"issue_relation","op":"upsert","record":`+testdata(t, "issue_relation")+`}],"next":9815,"head":9815}`)
	on("/v1/issues/019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6073", `{"uuid":"019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6073","project_uuid":"`+acme+`","number":9,"key":"ACME-9"}`)

	a := fixed(t, answers, &clock{at: time.Unix(1_790_000_000, 0)})
	p := vendors.ProjectRef{Account: a.raw.Account(), ID: acme, Key: "ACME"}
	ref := vendors.ItemRef{Project: p, ID: invoice, Key: "ACME-142", URL: "bigtimer://issue/ACME-142"}
	list, err := a.Items(ctx, p, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]source.Item{}
	for _, i := range list {
		byKey[i.Key] = i
	}
	epics, err := a.Epics(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	timeline, err := a.Timeline(ctx, ref, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	relations, err := a.Relations(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	feed, err := a.Poll(ctx, "9810")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := a.Poll(ctx, feed.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	const epicID = "019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6070"
	account := `{"provider":"bigtimer","id":"bt.example"}`
	for _, c := range []struct {
		name string
		got  any
		want string
	}{
		{"item with an epic", byKey["ACME-142"], `{"id":"` + invoice + `","key":"ACME-142","title":"Fix the invoice export","url":"bigtimer://issue/ACME-142","statusOptionId":"open","fields":{"Start":"2026-10-26"},"assignees":[],"labels":[],"author":"Ada","updatedBy":"Bob","updatedAt":"2026-10-23T14:02:11Z","activityAt":"2026-10-25T08:30:00Z","commentCount":2,"mentionsMe":false,"epicId":"` + epicID + `","createdAt":"2026-10-20T09:12:00Z"}`},
		{"sub-item", byKey["ACME-143"].EpicID, `"` + epicID + `"`},
		{"epic", epics[slices.IndexFunc(epics, func(e source.Epic) bool { return e.ID == epicID })],
			`{"id":"` + epicID + `","key":"ACME-140","title":"Invoicing v2","state":"active","nativeState":"in_progress","lead":"019a0000-0000-7000-8000-000000000002","startDate":"2026-10-18T22:00:00Z","targetDate":"2026-12-14T22:00:00Z","url":"bigtimer://issue/ACME-140","project":{"account":` + account + `,"id":"` + acme + `","key":"ACME"},"createdAt":"2026-10-19T09:00:00Z","updatedAt":"2026-10-24T09:00:00Z","health":"at_risk","counts":{"total":2,"done":0,"inProgress":0,"blocked":0,"estimateMinutes":0}}`},
		{"timeline", lines(timeline), `["2026-10-20T09:00:00Z|Status: none → Open|Ada","2026-10-24T10:12:00Z|Status: Open → In progress|Ada","2026-10-25T16:40:00Z|Assigned Bob|mcp",` +
			`"2026-10-25T17:00:00Z|Unassigned Bob|app","2026-10-25T17:01:00Z|Due: none → 2026-12-01|app",` +
			`"2026-10-25T17:02:00Z|Estimate: none → M|app","2026-10-26T09:00:00Z|New comment by Ada|Ada"]`},
		{"relation of another project", relations, `[{"kind":"blockedBy","item":{"project":{"account":` + account + `,"id":"019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6010","key":"ACME"},"id":"019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6073","key":"ACME-9","url":"bigtimer://issue/ACME-9"}}]`},
		{"changes", events(t, feed), `["item updated ACME-142 bigtimer-issue-` + invoice + `-v4 2026-10-23T14:02:11Z"]`},
		{"link record", events(t, linked), `["item updated ACME-9 bigtimer-issue_relation-019a1b2c-3d4e-7f80-9a1b-2c3d4e5f60b1-v1-019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6073 2026-10-26T08:30:00Z","item updated ACME-142 bigtimer-issue_relation-019a1b2c-3d4e-7f80-9a1b-2c3d4e5f60b1-v1-` + invoice + ` 2026-10-26T08:30:00Z"]`},
	} {
		if got := asJSON(t, c.got); got != c.want {
			t.Errorf("%s:\n%s", c.name, got)
		}
	}
}

func lines(list []source.ActivityEntry) []string {
	var out []string
	for _, e := range list {
		out = append(out, e.At.Format(time.RFC3339)+"|"+e.Text+"|"+e.Actor)
	}
	return out
}

// events gives "kind action key id at" of each event.
func events(t *testing.T, page vendors.EventPage) []string {
	t.Helper()
	out := []string{}
	for _, e := range page.Events {
		var ref vendors.ItemRef
		if err := json.Unmarshal(e.Subject.Ref, &ref); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join([]string{e.Kind, e.Action, ref.Key, e.ID, e.At.Format(time.RFC3339)}, " "))
	}
	return out
}

func titles(list []source.Item) string {
	var out []string
	for _, i := range list {
		out = append(out, i.Title)
	}
	return strings.Join(out, " ")
}

func TestItems(t *testing.T) {
	ctx, s := context.Background(), newServer(t)
	epic := s.add("p1", "epic", obj{"kind": "epic"})
	parent := s.add("p1", "a", obj{"epic_uuid": epic})
	s.add("p1", "old", obj{"status": "done"})
	s.add("p1", "b", obj{"status": "blocked"})
	s.add("p1", "c", obj{"status": "client_reviewing"})
	s.add("p1", "new", obj{"status": "done"})
	s.add("p2", "other", nil)
	sub := s.add("p1", "sub", obj{"parent_uuid": parent, "epic_key": "ACME-1", "status": "done"})
	a := adapter(t, s.URL, token, &clock{})
	p := s.project("p1")
	for _, c := range []struct {
		name  string
		since time.Time
		limit int
		page  int // the page size of the server
		want  string
	}{
		{"open items above the limit", time.Time{}, 1, 2, "sub c b a"},
		{"a limit below 1", time.Time{}, 0, 2, "sub c b a"},
		{"no repeat", time.Time{}, 50, 500, "sub new c b old a"},
		{"since", time.Unix(1_790_000_009, 5e8).In(time.FixedZone("x", 3600)), 50, 500, "sub new c"},
	} {
		s.pageSize = c.page
		s.calls()
		list, err := a.Items(ctx, p, c.since, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		if got := titles(list); got != c.want {
			t.Errorf("%s: %s", c.name, got)
		}
		if !c.since.IsZero() {
			queries := 0
			for _, r := range s.requests {
				if strings.Contains(r.query, "updated_since=2026-09-21T14%3A13%3A29Z") {
					queries++
				}
			}
			if queries < 2 {
				t.Errorf("%s: %d calls have since", c.name, queries)
			}
		}
	}

	// The sub-item has the epic of its parent when the answer has the parent, and its own once the epic is known.
	alone := adapter(t, s.URL, token, &clock{})
	one, err := alone.Item(ctx, s.ref(sub))
	if err != nil || one.EpicID != "" {
		t.Error("before the epics:", one.EpicID, err)
	}
	list, _ := alone.Items(ctx, p, time.Time{}, 50)
	if got, _ := find(list, sub); got.EpicID != epic {
		t.Error("with the parent:", got.EpicID)
	}
	if _, err := alone.Epics(ctx, p); err != nil {
		t.Fatal(err)
	}
	if one, _ = alone.Item(ctx, s.ref(sub)); one.EpicID != epic {
		t.Error("after the epics:", one.EpicID)
	}
}

func find(list []source.Item, id string) (source.Item, bool) {
	n := slices.IndexFunc(list, func(i source.Item) bool { return i.ID == id })
	if n < 0 {
		return source.Item{}, false
	}
	return list[n], true
}

func TestEpicStates(t *testing.T) {
	s := newServer(t)
	for _, status := range []string{"open", "later", "blocked", "cancelled", "client_reviewing"} {
		s.add("p1", status, obj{"kind": "epic", "status": status})
	}
	epics, err := adapter(t, s.URL, token, &clock{}).Epics(context.Background(), s.project("p1"))
	var got []string
	for _, e := range epics {
		got = append(got, e.Title+" "+string(e.State))
	}
	want := []string{"open planned", "later planned", "blocked paused", "cancelled canceled", "client_reviewing active"}
	if err != nil || !slices.Equal(got, want) {
		t.Error(got, err)
	}
}

func TestIndex(t *testing.T) {
	ctx := context.Background()
	for _, count := range []int{0, 501, 5001} {
		s := newServer(t)
		epic := s.add("p1", "epic", obj{"kind": "epic"})
		var first string
		for n := range count {
			with := obj{}
			switch n {
			case 0:
				with["epic_uuid"] = epic
			case 1:
				with["parent_uuid"] = first
			}
			id := s.add("p1", "x", with)
			if n == 0 {
				first = id
			}
		}
		a := adapter(t, s.URL, token, &clock{})
		stubs, err := a.Index(ctx, s.project("p1"))
		if count > 5000 {
			if vendors.Code(err) != "index_truncated" || stubs != nil {
				t.Error(count, len(stubs), err)
			}
			continue
		}
		if err != nil || len(stubs) != count {
			t.Fatal(count, len(stubs), err)
		}
		if count > 1 && (stubs[1].EpicID != epic || stubs[1].ParentID != first || stubs[1].Key != "ACME-3" || stubs[1].StateID != "open") {
			t.Errorf("%d: %+v", count, stubs[1])
		}
		s.add("p1", "late", nil)
		if stubs, err = a.Index(ctx, s.project("p1")); err != nil || len(stubs) != count+1 {
			t.Error(count, "a new issue:", len(stubs), err)
		}
	}
}

func TestMembersFail(t *testing.T) {
	ctx, s, c := context.Background(), newServer(t), &clock{at: time.Unix(1_790_000_000, 0)}
	s.members = append(s.members, obj{"uuid": "m2", "name": "Bob", "status": "deactivated"}, obj{"uuid": "m3", "name": "Cy", "status": "invited"})
	gone := s.ref(s.add("p1", "gone", obj{"assignee_uuid": "m2"}))
	invited := s.ref(s.add("p1", "invited", obj{"assignee_uuid": "m3"}))
	a := adapter(t, s.URL, token, c)
	down := func(w http.ResponseWriter, _ *http.Request) { problem(w, 500, "boom", "Down.") }
	for _, step := range []struct {
		name string
		down bool
		ref  vendors.ItemRef
		want string // the assignee, or the code of the error
	}{
		{"the first read fails", true, gone, "boom"},
		{"a deactivated person has a name", false, gone, "Bob"},
		{"an invited one has none", false, invited, "Unknown"},
		{"a later read fails", true, gone, "Bob"},
	} {
		s.fixed = map[string]http.HandlerFunc{}
		if step.down {
			s.fixed["GET /v1/members"] = down
		}
		c.at = c.at.Add(2 * time.Hour)
		i, err := a.Item(ctx, step.ref)
		got := vendors.Code(err)
		if err == nil {
			got = strings.Join(i.Assignees, ",")
		}
		if got != step.want {
			t.Errorf("%s: %s", step.name, got)
		}
	}
	people, err := a.Members(ctx)
	if want := `[{"id":"m1","name":"Ada","email":"ada@example.com","sources":["bigtimer:` + a.raw.Account().ID + `"]}]`; err != nil || asJSON(t, people) != want {
		t.Error(asJSON(t, people), err)
	}
}

func TestFind(t *testing.T) {
	ctx, s := context.Background(), newServer(t)
	s.add("p1", "a + b", nil)                // ACME-1
	s.add("p1", "big", obj{"kind": "epic"})  // ACME-2
	s.add("p2", "see acme-1 and a + b", nil) // BETA-1
	a := adapter(t, s.URL, token, &clock{})
	both := []vendors.ProjectRef{s.project("p1"), s.project("p2")}
	for _, c := range []struct {
		name, text string
		projects   []vendors.ProjectRef
		limit      int
		byKey      string // the key that ItemByKey gives, "" for ErrNotFound
		want       string // the titles of the search
		calls      int    // of the search, without the members
	}{
		{name: "key", text: "acme-1", limit: 10, byKey: "ACME-1", want: "a + b|see acme-1 and a + b", calls: 2},
		{name: "one item", text: "acme-1", limit: 1, byKey: "ACME-1", want: "a + b", calls: 2},
		{name: "unknown key", text: "ACME-99", limit: 10, calls: 2},
		{name: "epic key", text: "ACME-2", limit: 10, calls: 2},
		{name: "text", text: " a + b ", projects: both, limit: 10, want: "see acme-1 and a + b|a + b", calls: 1},
		{name: "one project", text: "a + b", projects: both[1:], limit: 10, want: "see acme-1 and a + b", calls: 1},
		{name: "empty text", text: "  ", limit: 10},
		{name: "no projects", text: "a", projects: []vendors.ProjectRef{}, limit: 10},
		{name: "no limit", text: "a"},
	} {
		ref, err := a.ItemByKey(ctx, c.text)
		if ref.Key != c.byKey || c.byKey == "" && !errors.Is(err, vendors.ErrNotFound) || c.byKey != "" && ref.Project.Key != "ACME" {
			t.Errorf("%s: by key %v %v", c.name, ref, err)
		}
		_, _ = a.Members(ctx)
		s.calls()
		list, err := a.SearchItems(ctx, c.text, c.projects, c.limit)
		if got := strings.ReplaceAll(fmt.Sprint(joined(list)), "\n", "|"); err != nil || got != c.want {
			t.Errorf("%s: %q %v", c.name, got, err)
		}
		if got := s.calls(); len(got) != c.calls {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func joined(list []source.Item) string {
	var out []string
	for _, i := range list {
		out = append(out, i.Title)
	}
	return strings.Join(out, "\n")
}

func TestRelations(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		stored string
		from   bool // the item is the first end
		want   source.RelationKind
	}{
		{"blocks", true, source.RelBlocks},
		{"blocks", false, source.RelBlockedBy},
		{"relates", true, source.RelRelatesTo},
		{"duplicates", true, source.RelDuplicate},
		{"duplicates", false, source.RelDuplicate},
		{"clones", true, ""},
	} {
		s := newServer(t)
		item, other := s.add("p1", "item", nil), s.add("p2", "other", nil)
		ends := []string{item, other}
		if !c.from {
			ends = []string{other, item}
		}
		a := adapter(t, s.URL, token, &clock{})
		first, _ := a.Poll(ctx, "")
		link := s.link(c.stored, ends[0], ends[1])
		list, err := a.Relations(ctx, s.ref(item))
		if err != nil || c.want == "" && len(list) != 0 || c.want != "" && (len(list) != 1 || list[0].Kind != c.want || list[0].Item.Key != "BETA-1") {
			t.Errorf("%s %v: %v %v", c.stored, c.from, list, err)
		}
		if c.want == "" {
			continue
		}
		// The delete row has no ends. Relations kept them.
		s.changes = nil
		s.remove(link)
		page, err := a.Poll(ctx, first.Cursor)
		if err != nil || len(page.Events) != 2 {
			t.Errorf("%s %v: a deleted link gave %v %v", c.stored, c.from, events(t, page), err)
		}
	}
	for status, want := range map[int]error{404: nil, 403: vendors.ErrForbidden} {
		s := newServer(t)
		s.fixed["GET /v1/issues/x/relations"] = func(w http.ResponseWriter, _ *http.Request) { problem(w, status, "no", "No.") }
		list, err := adapter(t, s.URL, token, &clock{}).Relations(ctx, vendors.ItemRef{ID: "x"})
		if !errors.Is(err, want) || len(list) != 0 {
			t.Error(status, list, err)
		}
	}
}
