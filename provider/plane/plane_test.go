package plane_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/plane"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

var ctx = context.Background()

var account = wire.AccountID{Provider: "plane", ID: "acme"}

var project = wire.ProjectRef{Account: account, ID: "P1", Key: "ENG"}

func ref(id string) wire.ItemRef {
	return wire.ItemRef{Project: project, ID: id, Key: "ENG-1", URL: "https://app.plane.so/acme/browse/ENG-1/"}
}

type clock struct {
	mu sync.Mutex
	at time.Time
}

func newClock() *clock { return &clock{at: time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// env has a gate with its own clock, so that a test does not wait for a token.
func env(h provider.HTTP, c *clock) provider.Env {
	gate := newClock()
	gates := provider.NewGates(provider.GatesOptions{Now: gate.now, Sleep: func(_ context.Context, d time.Duration) error {
		gate.add(d)
		return nil
	}})
	return provider.Env{HTTP: h, Gates: gates, Now: c.now, Log: slog.New(slog.DiscardHandler)}
}

type tracker interface {
	provider.Tracker
	provider.MemberLister
	provider.IntakeTriager
	provider.AttachmentReader
	provider.AssetResolver
	provider.TimelineReader
	provider.LabelManager
	provider.LinkManager
	provider.RelationManager
	provider.ItemSearcher
	provider.ItemKeyResolver
	provider.EpicTracker
	provider.SettingsEditor
	provider.IntakeCreator
	provider.AttachmentUploader
	provider.WebhookManager
	provider.BlockWriter
}

func build(t *testing.T, a provider.Account, e provider.Env) tracker {
	t.Helper()
	p, err := plane.Descriptor().Make(a, e)
	if err != nil {
		t.Fatal(err)
	}
	return p.(tracker)
}

func acct(host string) provider.Account {
	return provider.Account{ID: account, Token: token, Values: map[string]string{"host": host}}
}

func start(t *testing.T) (*server, *clock, tracker) {
	t.Helper()
	s, c := newServer(t), newClock()
	return s, c, build(t, acct(s.url), env(client, c))
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func equal(t *testing.T, name string, got any, want string) {
	t.Helper()
	data, err := json.Marshal(got)
	check(t, err)
	if string(data) != want {
		t.Errorf("%s:\n got %s\nwant %s", name, data, want)
	}
}

func pick[T any](list []T, f func(T) string) []string {
	out := []string{}
	for _, v := range list {
		out = append(out, f(v))
	}
	return out
}

func keys(list []provider.Item) []string {
	return pick(list, func(i provider.Item) string { return i.Key })
}

func count(calls []string, part string) int {
	return len(slices.DeleteFunc(slices.Clone(calls), func(c string) bool { return !strings.Contains(c, part) }))
}

func TestMake(t *testing.T) {
	for _, c := range []struct {
		name      string
		id        string
		values    map[string]string
		workspace string // "": Make fails
	}{
		{"value", "other", map[string]string{"workspace": "acme"}, "acme"},
		{"only a host", "acme", map[string]string{}, "acme"},
		{"empty value", "acme", map[string]string{"workspace": ""}, "acme"},
		{"neither", "", nil, ""},
		{"bad host", "acme", map[string]string{"host": "ftp://x.dev"}, ""},
		{"no scheme", "acme", map[string]string{"host": "x.dev"}, ""},
	} {
		a := provider.Account{ID: wire.AccountID{Provider: "plane", ID: c.id}, Values: c.values}
		answers := providertest.NewAnswers()
		p, err := plane.Descriptor().Make(a, env(answers, newClock()))
		if c.workspace == "" {
			if err == nil {
				t.Errorf("%s: no error", c.name)
			}
			continue
		}
		check(t, err)
		_, _ = p.(provider.Tracker).Projects(ctx)
		path := answers.Requests()[0].URL.String()
		if p.Account().ID != c.workspace || path != "https://api.plane.so/api/v1/workspaces/"+c.workspace+"/projects/?per_page=100" {
			t.Errorf("%s: account %v, path %s", c.name, p.Account(), path)
		}
	}
}

func TestConformance(t *testing.T) {
	s := newServer(t)
	mk := func(sc providertest.Scenario) (provider.Provider, error) {
		a := acct(s.url)
		if sc == providertest.Unauthorized {
			a.Token = "wrong"
		}
		return plane.Descriptor().Make(a, env(client, newClock()))
	}
	check(t, providertest.Provider(ctx, mk))
	p, err := mk(providertest.Normal)
	check(t, err)
	check(t, providertest.Tracker(ctx, p.(provider.Tracker)))
}

const host = "https://api.plane.so/api/v1/workspaces/ocral"
const host2 = "https://api.plane.so/api/v2/workspaces/ocral"
const pid = "9ba476d7-ad30-44cf-b9ef-3fa1e42ed926"
const sling = "cc2b9146-9b9c-4323-91ca-7829436687dc"

var ocral = wire.ProjectRef{Account: wire.AccountID{Provider: "plane", ID: "ocral"}, ID: pid, Key: "OVERSIRE"}

// fixtures answers each URL with a file of testdata, or with the text itself.
func fixtures(t *testing.T, files map[string]string) (*providertest.Answers, tracker) {
	t.Helper()
	answers := providertest.NewAnswers()
	for url, name := range files {
		body := name
		if !strings.ContainsAny(name, "{[") {
			data, err := os.ReadFile("testdata/" + name + ".json")
			check(t, err)
			body = string(data)
		}
		answers.On("GET", url, providertest.Answer{Body: body})
	}
	a := provider.Account{ID: ocral.Account, Token: token}
	return answers, build(t, a, env(answers, newClock()))
}

func TestFixtures(t *testing.T) {
	base := host + "/projects/" + pid + "/"
	work := wire.ItemRef{Project: ocral, ID: "d8138b63", Key: "OVERSIRE-308"}
	members := host + "/members/"
	for _, c := range []struct {
		name  string
		files map[string]string
		read  func(tracker) (any, error)
		want  string
	}{
		{"projects", map[string]string{host + "/projects/?per_page=100": "projects"}, func(p tracker) (any, error) {
			list, err := p.Projects(ctx)
			return pick(list, func(p provider.Project) string { return p.Identifier }), err
		}, `["OVERSIRE","SLING","TREBI"]`},
		{"item", map[string]string{members: `[]`, base + "issues/d8138b63/?expand=assignees%2Clabels": `{"id":"d8138b63","name":"Fix",` +
			`"priority":"urgent","start_date":"2026-10-01","created_at":"2026-09-30T08:00:00Z",` +
			`"assignees":[{"id":"u1","display_name":"Ada"}],"labels":[{"name":"bug"}]}`}, func(p tracker) (any, error) {
			i, err := p.Item(ctx, work)
			return []any{i.Assignees, i.Labels, i.Fields, i.CreatedAt}, err
		}, `[["Ada"],["bug"],{"Priority":"Urgent","Start":"2026-10-01"},"2026-09-30T08:00:00Z"]`},
		{"states", map[string]string{base + "states/?per_page=100": "states"}, func(p tracker) (any, error) {
			list, err := p.Statuses(ctx, ocral)
			return pick(list, func(s provider.StatusOption) string { return s.Name }), err
		}, `["Backlog","Todo","In Progress","Done","Cancelled"]`},
		{"labels", map[string]string{base + "labels/?per_page=100": "labels"}, func(p tracker) (any, error) {
			list, err := p.Labels(ctx, ocral)
			return pick(list, func(s provider.StatusOption) string { return s.Name }), err
		}, `["session:done","session:needs-input","session:working"]`},
		{"attachments", map[string]string{
			host2 + "/projects/" + pid + "/work-items/d8138b63/attachments/?per_page=100": "attachments",
		}, func(p tracker) (any, error) {
			list, err := p.Attachments(ctx, work)
			if err != nil {
				return nil, err
			}
			return []any{list[0].Name, list[1].ID, list[1].Size, list[1].MimeType}, nil
		}, `["pasted-7.png","3033dfe9-9db9-47f5-ab83-aea7967495b5",129295,"image/png"]`},
		{"search", map[string]string{
			host + "/work-items/search/?limit=3&project_id=" + pid + "&search=contract&workspace_search=false": "search",
		}, func(p tracker) (any, error) {
			list, err := p.SearchItems(ctx, " contract ", []wire.ProjectRef{ocral}, 3)
			if err != nil {
				return nil, err
			}
			return []any{keys(list), list[0].URL, list[0].StatusOptionID, list[0].UpdatedAt.IsZero()}, nil
		}, `[["OVERSIRE-263","OVERSIRE-243","OVERSIRE-180"],"https://app.plane.so/ocral/browse/OVERSIRE-263/","",true]`},
		{"members", map[string]string{members: "project-members"}, func(p tracker) (any, error) {
			return p.Members(ctx)
		}, `[{"id":"6008c025-3b03-4263-89fc-62f1153bfa27","name":"flarco","login":"flarco","email":"user@example.com","sources":["plane:ocral"]}]`},
		{"settings", map[string]string{
			base: "project", base + "states/?per_page=100": "states", base + "labels/?per_page=100": "labels",
			base + "members/?per_page=100": "project-members",
		}, func(p tracker) (any, error) {
			s, err := p.Settings(ctx, ocral)
			return []any{s.Name, s.Key, s.Description, s.Logo, s.Lead, s.DefaultAssignee.ID, s.Visibility,
				len(s.Statuses), len(s.Labels), s.Priorities, pick(s.Members, func(m provider.ProjectMember) string { return m.Person.Name + " " + m.Role }),
				s.Features, s.ReadOnlyFeatures}, err
		}, `["oversire","OVERSIRE","",{"kind":"icon","value":"check_circle","color":"#02b5ed"},` +
			`{"id":"6008c025-3b03-4263-89fc-62f1153bfa27","name":"flarco","login":"flarco"},"6008c025-3b03-4263-89fc-62f1153bfa27","public",5,3,` +
			`["urgent","high","medium","low","none"],["flarco admin"],` +
			`{"estimates":false,"intake":true,"iterations":false,"modules":false,"pages":true,"timeTracking":false},["estimates"]]`},
		{"modules", map[string]string{base: `{"id":"x","module_view":true}`, host2 + "/projects/" + pid + "/modules/?offset=0&per_page=100": "modules"},
			func(p tracker) (any, error) {
				list, err := p.Epics(ctx, ocral)
				if err != nil {
					return nil, err
				}
				a := list[0]
				return []any{pick(list, func(e provider.Epic) string { return e.ID + " " + string(e.State) + " " + e.NativeState }),
					a.Title, a.Goal, a.Lead, a.StartDate.Format("2006-01-02 15:04"), a.TargetDate.Format(time.DateOnly), a.URL}, nil
			}, `[["m1 planned backlog","m2 planned planned","m3 active in-progress","m4 paused paused","m5 done completed","m6 canceled cancelled"],` +
				`"Alpha","Ship **alpha**","u1","2026-10-01 00:00","2026-12-01","https://app.plane.so/ocral/projects/` + pid + `/modules/m1/"]`},
		{"index with two modules", map[string]string{
			members: `[]`, base + "issues/?fields=id%2Cparent%2Cstate%2Clast_activity_at%2Csequence_id&per_page=100": "issues-index",
			host2 + "/projects/" + pid + "/work-items/?fields=id%2Cmodule_ids&module_id__isnull=false&offset=0&per_page=200": "work-items-v2",
			host2 + "/projects/" + pid + "/modules/?offset=0&per_page=100":                                                   "modules",
		}, func(p tracker) (any, error) {
			list, err := p.Index(ctx, ocral)
			return pick(list, func(s provider.ItemStub) string { return s.Key + " " + s.ParentID + " " + s.EpicID }), err
		}, `["OVERSIRE-1  m1","OVERSIRE-2 i1 m3","OVERSIRE-3  "]`},
		{"relations", map[string]string{
			base + "work-items/a/relations/": "relations",
			base + "work-items/2a8bef3d-61fd-48c6-93e0-5df1836b50d5/?fields=id%2Csequence_id": "item-80",
			base + "work-items/dacfb6d2-fbf5-469a-adc1-aabe33eacb73/?fields=id%2Csequence_id": "item-88",
		}, func(p tracker) (any, error) {
			list, err := p.Relations(ctx, wire.ItemRef{Project: ocral, ID: "a"})
			return pick(list, func(r wire.ItemRelation) string { return string(r.Kind) + " " + r.Item.Key + " " + r.Item.URL }), err
		}, `["blockedBy OVERSIRE-80 https://app.plane.so/ocral/browse/OVERSIRE-80/","blocks OVERSIRE-88 https://app.plane.so/ocral/browse/OVERSIRE-88/"]`},
		{"a relation in another project", map[string]string{
			base + "work-items/a/relations/": "relations-cross",
			base + "work-items/a041a479-0dfb-4ea7-8b88-01f5f728df05/?fields=id%2Csequence_id": `{"sequence_id":1037}`,
			host + "/projects/?per_page=100": "projects",
			base + "work-items/c8a0c7f9-83ef-4d78-bf2b-7ba13911695c/?fields=id%2Csequence_id":                         `{}`,
			host + "/projects/" + sling + "/work-items/c8a0c7f9-83ef-4d78-bf2b-7ba13911695c/?fields=id%2Csequence_id": "item-cross",
		}, func(p tracker) (any, error) {
			list, err := p.Relations(ctx, wire.ItemRef{Project: ocral, ID: "a"})
			return pick(list, func(r wire.ItemRelation) string { return r.Item.Key + " " + r.Item.Project.ID }), err
		}, `["OVERSIRE-1037 ` + pid + `","SLING-924 ` + sling + `"]`},
		{"work item by key", map[string]string{host2 + "/work-items/SLING-924/": "work-item-by-key"}, func(p tracker) (any, error) {
			return p.ItemByKey(ctx, "sling-924")
		}, `{"project":{"account":{"provider":"plane","id":"ocral"},"id":"` + sling + `","key":"SLING"},` +
			`"id":"c8a0c7f9-83ef-4d78-bf2b-7ba13911695c","key":"SLING-924","url":"https://app.plane.so/ocral/browse/SLING-924/"}`},
	} {
		_, p := fixtures(t, c.files)
		got, err := c.read(p)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		equal(t, c.name, got, c.want)
	}
}

func TestErrors(t *testing.T) {
	url := "https://api.plane.so/api/v1/workspaces/acme/projects/P1/labels/?per_page=100"
	for _, c := range []struct {
		name       string
		status     int
		body, want string
		kind       error
	}{
		{"401", 401, `{}`, "The token is not valid", provider.ErrUnauthorized},
		{"403", 403, `{}`, "No access", provider.ErrForbidden},
		{"404", 404, `{"detail":"Not found"}`, "Not found", provider.ErrNotFound},
		{"pending", 404, `{"error":"Work item is pending intake","error_code":"WORK_ITEM_PENDING_INTAKE"}`, "Work item is pending intake", provider.ErrVendor},
		{"429", 429, `{}`, "Rate limit hit", provider.ErrRateLimited},
		{"500 with detail", 500, `{"detail":"boom ` + token + `"}`, "Plane: boom ***", provider.ErrVendor},
		{"long text", 400, `{"message":"` + strings.Repeat("x", 200) + `"}`, "Plane: " + strings.Repeat("x", 160), provider.ErrVendor},
		{"500 with HTML", 500, `<html>` + token, "Plane gave HTTP 500", provider.ErrVendor},
		{"200 with HTML", 200, `<html>`, "Bad answer: the answer of Plane has a wrong form", provider.ErrDecoding},
		{"200 with no list", 200, `{"ok":true}`, "Bad answer: the answer of Plane has no list", provider.ErrDecoding},
		{"a wrong type", 200, `[{"id":"l1","name":7}]`, "Bad answer: a row of a Plane list has a wrong type", provider.ErrDecoding},
	} {
		answers := providertest.NewAnswers()
		answers.On("GET", url, providertest.Answer{Status: c.status, Body: c.body, Header: http.Header{"Retry-After": {"120"}}})
		p := build(t, provider.Account{ID: account, Token: token}, env(answers, newClock()))
		_, err := p.Labels(ctx, project)
		var e *provider.Error
		if !errors.Is(err, c.kind) || !errors.As(err, &e) || err.Error() != c.want {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.kind == provider.ErrRateLimited && e.RetryAfter != 2*time.Minute {
			t.Errorf("%s: retry after %s", c.name, e.RetryAfter)
		}
		if c.name == "pending" && e.Code != provider.CodePendingIntake {
			t.Errorf("%s: code %q", c.name, e.Code)
		}
	}
}

func TestRedirect(t *testing.T) {
	calls := 0
	second := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer second.Close()
	first := httptest.NewServer(http.RedirectHandler(second.URL+"/x", http.StatusFound))
	defer first.Close()
	_, err := build(t, acct(first.URL), env(client, newClock())).Projects(ctx)
	if want := "Plane moved to " + second.URL + ". Set it as the host."; err == nil || err.Error() != want || calls != 0 {
		t.Fatal(err, calls)
	}
}

type hang struct{}

func (hang) Do(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gates := provider.NewGates(provider.GatesOptions{})
		p := build(t, provider.Account{ID: account}, provider.Env{HTTP: hang{}, Gates: gates, Now: time.Now, Log: slog.New(slog.DiscardHandler)})
		for _, c := range []struct {
			block, want time.Duration
		}{{0, 30 * time.Second}, {40 * time.Second, 72500 * time.Millisecond}} {
			if c.block > 0 {
				gates.Get("plane:acme", provider.Limits{}).Block(provider.BlockSecondary, c.block, time.Time{})
			}
			from := time.Now()
			_, err := p.Probe(ctx)
			if took := time.Since(from); !errors.Is(err, provider.ErrTransport) || took.Round(100*time.Millisecond) != c.want {
				t.Errorf("block %s: %v after %s", c.block, err, took)
			}
		}
	})
}

func many(n int) []obj {
	out := []obj{}
	for i := range n {
		out = append(out, item("x"+strconv.Itoa(i), i+1, "s1", 1))
	}
	return out
}

func TestPaging(t *testing.T) {
	for _, c := range []struct {
		name         string
		rows         []obj
		body         string // the answer of the index, else the rows in pages
		items, pages int
	}{
		{"none", []obj{}, "", 0, 1},
		{"one page", many(100), "", 100, 1},
		{"two pages", many(101), "", 101, 2},
		{"over 20 pages", many(2100), "", 2100, 21},
		{"no next page with a cursor", nil, `{"results":[{"id":"a"}],"next_page_results":false,"next_cursor":"100:1"}`, 1, 1},
		{"a plain array", nil, `[{"id":"a"},{"id":"b"}]`, 2, 1},
		{"a repeated row", append(many(100), many(1)...), "", 100, 2},
		{"the limit", many(5001), "", 5000, 50},
	} {
		s, _, p := start(t)
		s.set(p1+"issues/", c.rows...)
		if c.body != "" {
			s.fail(p1+"issues/?fields", 200, c.body)
		}
		list, err := p.Index(ctx, project)
		check(t, err)
		if pages := count(s.taken(), p1+"issues/?"); len(list) != c.items || pages != c.pages {
			t.Errorf("%s: %d items in %d pages", c.name, len(list), pages)
		}
	}
	s, _, p := start(t)
	s.set(p1v2+"modules/", obj{"id": "a", "name": "A"}, obj{"id": "b", "name": "B"})
	list, err := p.Epics(ctx, project)
	check(t, err)
	if n := count(s.taken(), "modules/"); len(list) != 2 || n != 1 {
		t.Errorf("a short v2 page: %d epics in %d pages", len(list), n)
	}
}

// loads gives the reads of full items: "list" or an item id.
func loads(calls []string) []string {
	out := []string{}
	for _, c := range calls {
		path, query, _ := strings.Cut(c, "?")
		if rest, ok := strings.CutPrefix(path, p1+"issues/"); ok && strings.Contains(query, "expand") {
			if rest == "" && !strings.Contains(query, "order_by=-updated_at") {
				rest = "unordered "
			}
			if rest == "" {
				rest = "list/"
			}
			out = append(out, strings.TrimSuffix(rest, "/"))
		}
	}
	return out
}

func open(n, hour int) obj { return item("i"+strconv.Itoa(n), n, "s1", hour) }

func done(n, hour int, more ...any) obj {
	return item("i"+strconv.Itoa(n), n, "s2", hour, more...)
}

func TestItems(t *testing.T) {
	five := []obj{open(1, 5), open(2, 4), open(3, 3), open(4, 2), open(5, 1)}
	changed := []obj{open(1, 9), open(2, 8), open(3, 7), open(4, 6), open(5, 1)}
	// The list is by creation: i15 is first and i1 is last.
	fifteen := func(hour func(n int) int) (out []obj) {
		for n := 15; n > 0; n-- {
			out = append(out, open(n, hour(n)))
		}
		return out
	}
	// The one open item below the limit is on page 2 of 3.
	long := []obj{done(1, 9)}
	for n := 2; n <= 250; n++ {
		long = append(long, done(n, 8))
	}
	long[149] = open(150, 1)
	for _, c := range []struct {
		name   string
		first  []obj // the read before; nil: none
		rows   []obj
		limit  int
		since  time.Time
		change func(*server, *clock)
		keys   string
		loads  string
		err    error
	}{
		{name: "first read", rows: five, keys: `["ENG-1","ENG-2","ENG-3","ENG-4","ENG-5"]`, loads: `["list"]`},
		{name: "nothing new", first: five, rows: five, keys: `["ENG-1","ENG-2","ENG-3","ENG-4","ENG-5"]`, loads: `[]`},
		{name: "one changed", first: five, rows: []obj{open(1, 5), open(2, 4), open(3, 9), open(4, 2), open(5, 1)},
			keys: `["ENG-3","ENG-1","ENG-2","ENG-4","ENG-5"]`, loads: `["i3"]`},
		{name: "four changed", first: five, rows: changed, keys: `["ENG-1","ENG-2","ENG-3","ENG-4","ENG-5"]`, loads: `["list"]`},
		{name: "a full list after 10 minutes", first: five, rows: five, change: func(_ *server, c *clock) { c.add(11 * time.Minute) },
			keys: `["ENG-1","ENG-2","ENG-3","ENG-4","ENG-5"]`, loads: `["list"]`},
		{name: "an old open item below the limit", rows: []obj{done(1, 9), done(2, 8), done(3, 7), open(4, 1)}, limit: 1,
			keys: `["ENG-1","ENG-4"]`, loads: `["list"]`},
		{name: "a tree", rows: []obj{done(1, 9, "parent", "i3"), done(2, 8), done(3, 2), done(4, 1, "parent", "i3")}, limit: 1,
			keys: `["ENG-1","ENG-3","ENG-4"]`, loads: `["list"]`},
		{name: "a failed single load", first: five, rows: []obj{open(1, 5), open(2, 9), open(3, 3), open(4, 2), open(5, 1)},
			change: func(s *server, _ *clock) { s.fail("issues/i2/", 500, `{}`) },
			keys:   `["ENG-1","ENG-2","ENG-3","ENG-4","ENG-5"]`, loads: `["i2"]`},
		{name: "a 404", first: five, rows: []obj{open(1, 5), open(2, 9), open(3, 3), open(4, 2), open(5, 1)},
			change: func(s *server, _ *clock) { s.fail("issues/i2/", 404, `{}`) },
			keys:   `["ENG-1","ENG-3","ENG-4","ENG-5"]`, loads: `["i2"]`},
		{name: "a pending parent", rows: []obj{done(1, 9, "parent", "w9")}, keys: `["ENG-1"]`, loads: `["list","w9"]`},
		{name: "a known pending parent", first: []obj{done(1, 9, "parent", "w9")}, rows: []obj{done(1, 9, "parent", "w9")},
			keys: `["ENG-1"]`, loads: `[]`},
		{name: "a rate limit", first: five, rows: []obj{open(1, 5), open(2, 9), open(3, 3), open(4, 2), open(5, 1)},
			change: func(s *server, _ *clock) { s.fail("issues/i2/", 429, `{}`) }, loads: `["i2"]`, err: provider.ErrRateLimited},
		{name: "an unknown state is open", rows: []obj{done(1, 9), item("i2", 2, "gone", 1)}, limit: 1,
			keys: `["ENG-1","ENG-2"]`, loads: `["list"]`},
		{name: "only the limit when the states fail", rows: []obj{done(1, 9), open(2, 1)}, limit: 1,
			change: func(s *server, _ *clock) { s.fail("states/", 500, `{}`) }, keys: `["ENG-1"]`, loads: `["list"]`},
		{name: "since", rows: []obj{open(1, 9), open(2, 1)}, since: time.Date(2026, 10, 16, 5, 0, 0, 0, time.UTC),
			keys: `["ENG-1"]`, loads: `["list"]`},
		{name: "a changed item below the list depth", first: fifteen(func(int) int { return 9 }),
			rows: fifteen(func(n int) int {
				switch {
				case n == 1:
					return 12
				case n >= 12:
					return 11
				}
				return 9
			}),
			keys: `["ENG-1","ENG-12","ENG-13","ENG-14","ENG-15","ENG-10","ENG-11",` +
				`"ENG-2","ENG-3","ENG-4","ENG-5","ENG-6","ENG-7","ENG-8","ENG-9"]`, loads: `["list","i1"]`},
		{name: "the list stops at the last wanted item", rows: long, limit: 1,
			keys: `["ENG-1","ENG-150"]`, loads: `["list","list"]`},
		{name: "an archived item", rows: []obj{open(1, 5), item("i2", 2, "s1", 4, "archived_at", at(1))}, keys: `["ENG-1"]`, loads: `["list"]`},
	} {
		s, clk, p := start(t)
		s.set(p1v2 + "work-items/")
		limit := cmp.Or(c.limit, 50)
		if c.first != nil {
			s.set(p1+"issues/", c.first...)
			_, err := p.Items(ctx, project, time.Time{}, limit)
			check(t, err)
			s.taken()
		}
		s.set(p1+"issues/", c.rows...)
		if c.change != nil {
			c.change(s, clk)
		}
		list, err := p.Items(ctx, project, c.since, limit)
		if !errors.Is(err, c.err) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		equal(t, c.name+" loads", loads(s.taken()), c.loads)
		if c.err == nil {
			equal(t, c.name, keys(list), c.keys)
		}
	}
}

func TestItemsStale(t *testing.T) {
	const index, epics = "fields=id,parent", "projects/P1/work-items/?"
	members := v1 + "/members/"
	for _, c := range []struct {
		name  string
		first bool
		fail  string
		code  int
		err   error
		want  string // author of the newest item, epic of i1
	}{
		{name: "a failed first index", fail: index, code: 500, want: `["Ada",""]`},
		{name: "a failed index after a good one", first: true, fail: index, code: 500, err: provider.ErrVendor},
		{name: "a failed first members of epics", fail: epics, code: 400, want: `["Ada",""]`},
		{name: "failed members of epics after a good read", first: true, fail: epics, code: 500, err: provider.ErrVendor},
		{name: "no access to the members", fail: members, code: 403, want: `["u1","m1"]`},
		{name: "failed members", fail: members, code: 500, err: provider.ErrVendor},
		{name: "failed members after a good read", first: true, fail: members, code: 500, want: `["Ada","m1"]`},
		{name: "a new item comes at once", first: true, want: `["Ada","m1"]`},
	} {
		s, clk, p := start(t)
		s.set(p1+"issues/", item("i1", 1, "s1", 5, "created_by", "u1"))
		if c.first {
			_, err := p.Items(ctx, project, time.Time{}, 50)
			check(t, err)
			clk.add(2 * time.Hour)
		}
		if c.fail != "" {
			s.fail(c.fail, c.code, `{}`)
		} else {
			s.set(p1+"issues/", item("i1", 1, "s1", 5, "created_by", "u1"), item("i2", 2, "s1", 6, "created_by", "u1"))
		}
		list, err := p.Items(ctx, project, time.Time{}, 50)
		if !errors.Is(err, c.err) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.err != nil {
			continue
		}
		i := slices.IndexFunc(list, func(i provider.Item) bool { return i.ID == "i1" })
		equal(t, c.name, []string{list[0].Author, list[i].EpicID}, c.want)
		if c.fail == "" && len(list) != 2 {
			t.Errorf("%s: %v", c.name, keys(list))
		}
	}
}

func TestIntake(t *testing.T) {
	s, _, p := start(t)
	s.set(p1v2+"intake-issues/",
		obj{"id": "n1", "work_item_id": "w9", "status": -2},
		obj{"id": "n2", "work_item_id": "w2", "name": "Ask", "priority": "high", "created_by_id": "u1", "created_at": at(2), "status": -2},
		obj{"id": "n3", "work_item_id": "w3", "name": "Later", "priority": "none", "created_at": at(3), "status": 0, "snoozed_till": at(20)},
		obj{"id": "n4", "name": "no work item", "status": -2})
	list, err := p.Intake(ctx, project)
	check(t, err)
	equal(t, "pending", pick(list, func(i provider.IntakeItem) string {
		return i.Name + " " + i.Priority + " " + i.Author + " " + string(i.Status)
	}), `["Untitled   ","Ask High Ada "]`)
	both, err := p.Intake(ctx, project, provider.IntakeSnoozed, provider.IntakePending)
	check(t, err)
	equal(t, "both", pick(both, func(i provider.IntakeItem) string {
		return i.ID + " " + string(i.Status) + " " + i.SnoozedUntil.Format(time.RFC3339)
	}), `["n1  0001-01-01T00:00:00Z","n2  0001-01-01T00:00:00Z","n3 snoozed 2026-10-16T20:00:00Z"]`)

	s.set(p1+"issues/", done(1, 9, "parent", "w9"))
	s.taken()
	_, err = p.Items(ctx, project, time.Time{}, 50)
	check(t, err)
	if n := count(s.taken(), "issues/w9/"); n != 0 {
		t.Errorf("a pending item was asked %d times", n)
	}

	s.object(p1+"intake-issues/w2/", obj{"issue_detail": obj{"sequence_id": 12, "description_html": "<p><b>Two</b></p>", "labels": []obj{{"name": "bug"}}}})
	detail, err := p.IntakeDetail(ctx, project, list[1])
	check(t, err)
	equal(t, "detail", detail, `{"sequence":12,"body":"**Two**","labels":["bug"]}`)
	s.set(p1+"intake-issues/",
		obj{"issue": "w2", "status": -2, "issue_detail": obj{"sequence_id": 12, "description_html": "<p>x</p>", "labels": []string{"l1", "gone"}}},
		obj{"issue": "w5", "status": 1, "issue_detail": obj{"description_html": "<p>y</p>"}},
		obj{"issue": "w6", "status": -2, "issue_detail": obj{"sequence_id": 14}})
	all, err := p.IntakeDetails(ctx, project)
	check(t, err)
	equal(t, "details", all, `{"w2":{"sequence":12,"body":"x","labels":["bug"]}}`)
	numbers, err := p.IntakeNumbers(ctx, project)
	check(t, err)
	equal(t, "numbers", numbers, `{"w2":12,"w6":14}`)
	if got := p.IntakeURL(project); got != s.url+"/acme/projects/P1/intake" {
		t.Error(got)
	}
}

func TestEpics(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   string
		err    error
	}{
		{name: "on", status: 200, body: `{"id":"P1","module_view":true}`, want: `["second","first","last"]`},
		{name: "off", status: 200, body: `{"id":"P1","module_view":false}`, err: provider.ErrUnsupported},
		{name: "a failed switch counts as on", status: 500, body: `{}`, want: `["second","first","last"]`},
		{name: "a rate limit", status: 429, body: `{}`, err: provider.ErrRateLimited},
	} {
		s, _, p := start(t)
		s.set(p1v2+"modules/",
			obj{"id": "a", "name": "last"}, obj{"id": "b", "name": "first", "sort_order": 1, "created_at": at(2)},
			obj{"id": "c", "name": "second", "sort_order": 1, "created_at": at(1)}, obj{"id": "d", "name": "old", "archived_at": at(1)})
		s.fail(p1+"?", c.status, c.body)
		list, err := p.Epics(ctx, project)
		if !errors.Is(err, c.err) {
			t.Errorf("%s: %v", c.name, err)
		} else if err == nil {
			equal(t, c.name, pick(list, func(e provider.Epic) string { return e.Title }), c.want)
		}
		s.taken()
		_, err = p.Index(ctx, project)
		if n := count(s.taken(), "P1/work-items/"); c.name == "off" && (err != nil || n != 0) {
			t.Errorf("%s: %d reads of epic members, %v", c.name, n, err)
		}
	}
	s, _, p := start(t)
	s.set(p1v2+"work-items/", obj{"id": "i1", "module_ids": []string{"m2", "m1"}})
	s.set(p1v2+"modules/", obj{"id": "m1", "name": "A", "sort_order": 1}, obj{"id": "m2", "name": "B", "sort_order": 2})
	list, err := p.Items(ctx, project, time.Time{}, 50)
	check(t, err)
	equal(t, "an item in two modules", []any{list[0].ID, list[0].EpicID, list[0].OtherEpicIDs}, `["i1","m1",["m2"]]`)
}

func TestRelations(t *testing.T) {
	const get = "/work-items/x/?"
	s, clk, p := start(t)
	s.object(p1+"work-items/a/relations/", obj{"relates_to": []string{"i2"}, "duplicate": []string{"i1"}, "blocking": []string{"x"}, "start_after": []string{"i1"}})
	_, err := p.Index(ctx, project)
	check(t, err)
	s.taken()
	rels, err := p.Relations(ctx, ref("a"))
	check(t, err)
	equal(t, "from the index", pick(rels, func(r wire.ItemRelation) string { return string(r.Kind) + " " + r.Item.Key }),
		`["duplicate ENG-1","relatesTo ENG-2"]`)
	for _, c := range []struct {
		name string
		add  time.Duration
		gets int
	}{{"a miss is kept", 0, 0}, {"an old miss asks again", 2 * time.Hour, 2}} {
		s.taken()
		clk.add(c.add)
		_, err = p.Relations(ctx, ref("a"))
		check(t, err)
		if n := count(s.taken(), get); n != c.gets {
			t.Errorf("%s: %d GETs", c.name, n)
		}
	}

	many := []obj{{"id": "P1", "name": "Engine", "identifier": "ENG"}}
	for i := range 12 {
		many = append(many, obj{"id": "Q" + string(rune('a'+i)), "name": "Q", "identifier": "Q" + string(rune('A'+i))})
	}
	s, _, p = start(t)
	s.set(v1+"/projects/", many...)
	s.object(p1+"work-items/a/relations/", obj{"blocked_by": []string{"x"}})
	for range 2 {
		s.taken()
		_, err = p.Relations(ctx, ref("a"))
		check(t, err)
		if n := count(s.taken(), get); n != 9 { // one in the project, 8 in others; no miss
			t.Errorf("probe limit: %d GETs", n)
		}
	}
	s.fail("projects/Qa/work-items/", 429, `{}`)
	if _, err = p.Relations(ctx, ref("a")); !errors.Is(err, provider.ErrRateLimited) {
		t.Error("rate limit:", err)
	}
}

func TestTimeline(t *testing.T) {
	s, _, p := start(t)
	s.set(p1+"issues/i1/activities/",
		obj{"id": "1", "verb": "created", "actor": "u1", "created_at": at(1)},
		obj{"id": "2", "verb": "updated", "field": "state", "old_value": "Todo", "created_at": at(2)},
		obj{"id": "3", "verb": "updated", "field": "state", "old_value": "Doing", "new_value": nil, "new_identifier": "gone", "created_at": at(3)},
		obj{"id": "4", "verb": "updated", "field": "assignees", "new_value": "", "new_identifier": "u1", "created_at": at(4)},
		obj{"id": "5", "verb": "updated", "field": "assignees", "old_value": "Bot", "created_at": at(5)},
		obj{"id": "6", "verb": "updated", "field": "priority", "old_value": "low", "new_value": "urgent", "created_at": at(6)},
		obj{"id": "7", "verb": "updated", "field": "description", "created_at": at(7)},
		obj{"id": "8", "verb": "updated", "field": "archived_at", "new_value": "2026-10-16", "created_at": at(8)},
		obj{"id": "9", "verb": "updated", "field": "archived_at", "created_at": at(9)},
		obj{"id": "10", "verb": "updated", "field": "target_date", "new_value": "2026-11-01", "created_at": at(10)})
	list, err := p.Timeline(ctx, ref("i1"), []provider.StatusOption{{ID: "s2", Name: "Done"}}, "Done")
	check(t, err)
	equal(t, "timeline", pick(list, func(e provider.ActivityEntry) string { return e.Text }),
		`["Added","Status: Todo → Doing","Status: Doing → Done","Assigned Ada","Unassigned Bot","Priority: Low → Urgent",`+
			`"Closed","Reopened","Due: none → 2026-11-01","New comment by Bot"]`)
	if e := list[0]; e.Actor != "Ada" || e.ID != "|i1|Added|"+"1792112400" || e.URL != ref("i1").URL {
		t.Error("entry:", e.Actor, e.ID, e.URL)
	}
	s.fail("comments/", 500, `{}`)
	list, err = p.Timeline(ctx, ref("i1"), nil, "")
	if err != nil || len(list) != 9 {
		t.Error("failed comments:", len(list), err)
	}
}

func TestSearch(t *testing.T) {
	s, _, p := start(t)
	s.object(v2+"/work-items/ENG-7/", obj{"id": "i7", "sequence_id": 7})
	s.fail("work-items/ENG-8/", 404, `{"error_code":"WORK_ITEM_PENDING_INTAKE"}`)
	for _, c := range []struct {
		key, want string
		calls     int
	}{
		{"foo bar", "", 0}, {"ENG-1 ", "", 0}, {"eng-7", "i7", 2}, {"ENG-7", "i7", 0}, {"ENG-8", "", 1}, {"ENG-9", "", 1},
	} {
		got, err := p.ItemByKey(ctx, c.key)
		if n := len(s.taken()); got.ID != c.want || n != c.calls || (c.want == "") != errors.Is(err, provider.ErrNotFound) {
			t.Errorf("%q: %q in %d calls, %v", c.key, got.ID, n, err)
		}
	}
	_, err := p.Items(ctx, project, time.Time{}, 50)
	check(t, err)
	s.object(v1+"/work-items/search/", obj{"issues": []obj{
		{"id": "i1", "project_id": "P1", "sequence_id": 1, "name": "hit"},
		{"id": "z", "project_id": "P3", "project__identifier": "ZED", "sequence_id": 3},
		{"id": "y", "project_id": "P9", "sequence_id": 4},
	}})
	other := []wire.ProjectRef{{ID: "P1"}, {ID: "P3"}}
	for _, c := range []struct {
		name     string
		query    string
		projects []wire.ProjectRef
		limit    int
		want     string
		sent     string
	}{
		{"empty", "  ", nil, 5, `[]`, ""},
		{"no projects", "x", []wire.ProjectRef{}, 5, `[]`, ""},
		{"no limit", "x", nil, 0, `[]`, ""},
		{"the workspace", "x", nil, 2, `["Item i1","ZED-3"]`, "limit=2&search=x&workspace_search=true"},
		{"two projects", "x", other, 5, `["Item i1","ZED-3"]`, "limit=50&search=x&workspace_search=true"},
	} {
		s.taken()
		list, err := p.SearchItems(ctx, c.query, c.projects, c.limit)
		check(t, err)
		equal(t, c.name, pick(list, func(i provider.Item) string { return i.Title }), c.want)
		if calls := s.taken(); c.sent == "" && len(calls) != 0 || c.sent != "" && (len(calls) != 1 || !strings.HasSuffix(calls[0], c.sent)) {
			t.Errorf("%s: %v", c.name, calls)
		}
	}
}

func TestSettings(t *testing.T) {
	s, _, p := start(t)
	s.set(p1 + "members/")
	s.object(p1, obj{"id": "P1", "name": "Engine", "identifier": "", "description_html": "<p><i>d</i></p>", "network": 0,
		"project_lead": "u1", "default_assignee": "u7", "estimate": "e1",
		"logo_props": obj{"in_use": "emoji", "emoji": obj{"value": "11088-65039"}}})
	got, err := p.Settings(ctx, project)
	check(t, err)
	equal(t, "settings", []any{got.Key, got.Description, got.Visibility, got.Logo, got.Lead, got.DefaultAssignee, got.Members, got.Features["estimates"]},
		`["","_d_","private",{"kind":"emoji","value":"⭐️"},{"id":"u1","name":"Ada"},{"id":"u7","name":"u7"},[],true]`)
	s.set(p1+"members/", obj{"member": obj{"id": "u3", "email": "c@x.dev"}, "role": 15}, obj{"id": "u4", "display_name": "Di", "role": 5},
		obj{"id": "u5", "is_bot": true})
	got, err = p.Settings(ctx, project)
	check(t, err)
	equal(t, "roles", pick(got.Members, func(m provider.ProjectMember) string { return m.Person.Name + " " + m.Role }),
		`["c@x.dev member","Di guest"]`)
}

func TestMembers(t *testing.T) {
	s, clk, p := start(t)
	for _, c := range []struct {
		name  string
		add   time.Duration
		fail  bool
		calls int
	}{{"first", 0, false, 1}, {"kept", time.Minute, false, 0}, {"old", 2 * time.Hour, false, 1}, {"failed", 2 * time.Hour, true, 1}} {
		clk.add(c.add)
		if c.fail {
			s.fail("/members/", 500, `{}`)
		}
		people, err := p.Members(ctx)
		check(t, err)
		equal(t, c.name, pick(people, func(p wire.PersonDetail) string { return p.Name }), `["Ada"]`)
		if n := count(s.taken(), "/members/"); n != c.calls {
			t.Errorf("%s: %d calls", c.name, n)
		}
	}
	comments, err := p.Comments(ctx, ref("i1"))
	check(t, err)
	equal(t, "a bot is an author", pick(comments, func(c provider.Comment) string { return c.Author + " " + c.Body + " " + c.URL }),
		`["Bot Hi `+ref("i1").URL+`"]`)
	links, err := p.Links(ctx, ref("i1"))
	check(t, err)
	labels, err := p.ItemLabelIDs(ctx, ref("i1"))
	check(t, err)
	url, err := p.AttachmentURL(ctx, ref("i1"), provider.Attachment{ID: "f1"})
	check(t, err)
	equal(t, "small reads", []any{links, labels, url, p.AssetIDs("a ![x](0b9f7c1e-1d2a-4c3b-8e4f-5a6b7c8d9e0f) ![y](https://x.dev/a.png)")},
		`[["https://x.dev"],[],"https://files.x.dev/f1",["0b9f7c1e-1d2a-4c3b-8e4f-5a6b7c8d9e0f"]]`)
	s.object(v1+"/assets/none/", obj{})
	if _, err := p.AssetURL(ctx, "none"); !errors.Is(err, provider.ErrNotFound) {
		t.Error("no address:", err)
	}
}

// The wanted values follow PlaneMarkup.swift. They are not compared with its output.
func TestBody(t *testing.T) {
	s, _, p := start(t)
	for _, c := range []struct{ name, html, want string }{
		{"rich text", `<h2>Context</h2><p>Hi <mention-component entity_identifier="u1" entity_name="user_mention"></mention-component>, see <a href="https://x.dev">this</a> &amp; <strong>that</strong>.</p><ul data-type="taskList"><li data-type="taskItem" data-checked="true"><p>one</p></li><li data-type="taskItem" data-checked="false"><p>two</p></li></ul><pre><code>let a = 1 &lt; 2</code></pre>`,
			"## Context\n\nHi @Ada, see [this](https://x.dev) & **that**.\n\n- [x] one\n- [ ] two\n\n```\nlet a = 1 < 2\n```"},
		{"table", "<p>Work items</p><table><tbody><tr><th colspan=\"1\" rowspan=\"1\"><p>Plane</p></th><th><p>Repo</p></th></tr><tr><td><p>TREBI-286</p></td><td><p>Connector <code>internal/host</code></p><p>a|b</p></td></tr></tbody></table><p>After</p>",
			"Work items\n\n| Plane | Repo |\n| --- | --- |\n| TREBI-286 | Connector `internal/host` a\\|b |\n\nAfter"},
		{"image", `<p>See</p><image-component src="a246509a-505b-46c2-80a1-7e0dd05b475d" width="200"></image-component>`,
			"See\n\n![](a246509a-505b-46c2-80a1-7e0dd05b475d)"},
		{"OverSire block", `<p>Text before.</p><p>OverSire block ▾ (OverSire updates this part)</p><ul><li><p>Status: working</p></li><li><p>PR: #12</p></li></ul><p>OverSire block ▴</p>`,
			"Text before.\n\nOverSire block ▾ (OverSire updates this part)\n\n- Status: working\n- PR: #12\n\nOverSire block ▴"},
		{"mentions", `<p><mention-component entity_identifier="zz" entity_name="Cy"></mention-component> <mention-component entity_identifier="zz" entity_name="user_mention"></mention-component></p>`,
			"@Cy @someone"},
		{"nested list", `<ol><li><p>a</p><ul><li><p>b<br>c</p></li></ul></li><li><p>d</p></li></ol>`, "1. a\n   - b\n     c\n2. d"},
		{"quote and rule", `<blockquote><p>one</p><p>two</p></blockquote><hr><h6>h</h6>`, "> one\n>\n> two\n\n---\n\n###### h"},
		{"entities", `<p>&copy; &nbsp;x&#39;&amp;lt; &lt;b&gt;</p>`, "&copy;  x'&lt; <b>"},
		{"open angle", `<p>a < b`, "a < b"},
		{"code with a language", `<pre><code class="language-go">x := 1
</code></pre>`, "```\nx := 1\n```"},
		{"pre with a language", `<pre class='language-sh'>ls</pre><div><em>e</em> <s>s</s></div>`, "```sh\nls\n```\n\n_e_ ~~s~~"},
		{"empty", ``, ""},
	} {
		s.set(p1+"issues/", item("i1", 1, "s1", 1, "description_html", c.html))
		got, err := p.Item(ctx, ref("i1"))
		check(t, err)
		if got.Body != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got.Body, c.want)
		}
	}
}

func TestPoll(t *testing.T) {
	s, _, p := start(t)
	old := item("i1", 1, "s1", 10)
	s.set(p1+"issues/", old)
	first, err := p.Poll(ctx, "")
	check(t, err)
	s.set(p1+"issues/", item("i3", 3, "s1", 11, "created_at", at(11)), item("i1", 1, "s1", 12), item("i0", 4, "s1", 9))
	second, err := p.Poll(ctx, first.Cursor)
	check(t, err)
	third, err := p.Poll(ctx, second.Cursor)
	check(t, err)
	bad, err := p.Poll(ctx, "{")
	check(t, err)
	equal(t, "baselines", []any{first.Baseline, len(first.Events), second.Baseline, len(third.Events), bad.Baseline, len(bad.Events)},
		`[true,0,false,0,true,0]`)
	equal(t, "events", pick(second.Events, func(e wire.ProviderEvent) string {
		return e.ID + " " + e.Subject.Kind + " " + string(e.Subject.Ref) + " " + e.Summary.Title
	}), `["plane-i3-created-1792148400 project {\"account\":{\"provider\":\"plane\",\"id\":\"acme\"},\"id\":\"P1\",\"key\":\"ENG\"} Item i3",`+
		`"plane-i1-updated-1792152000 project {\"account\":{\"provider\":\"plane\",\"id\":\"acme\"},\"id\":\"P1\",\"key\":\"ENG\"} Item i1"]`)
	if n := count(s.taken(), "P2/issues/"); n != 0 {
		t.Error("an archived project was polled")
	}
}

// getOnly refuses each method that can change data.
type getOnly struct{}

func (getOnly) Do(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		return nil, errors.New("the live test only reads")
	}
	return client.Do(r)
}

func TestLive(t *testing.T) {
	key := os.Getenv("PLANE_TOKEN_ocral")
	if os.Getenv("OVERSIRE_LIVE") != "1" || key == "" {
		t.Skip("set OVERSIRE_LIVE=1 and PLANE_TOKEN_ocral")
	}
	e := provider.Env{HTTP: getOnly{}, Gates: provider.NewGates(provider.GatesOptions{}), Now: time.Now, Log: slog.Default()}
	p := build(t, provider.Account{ID: ocral.Account, Token: key}, e)
	check(t, providertest.TrackerReads(ctx, p))
	list, err := p.Items(ctx, ocral, time.Time{}, 20)
	check(t, err)
	states, err := p.Statuses(ctx, ocral)
	check(t, err)
	index, err := p.Index(ctx, ocral)
	check(t, err)
	for _, s := range states {
		for _, stub := range index {
			if stub.StateID == s.ID && s.Category() != provider.StatusDone &&
				!slices.ContainsFunc(list, func(i provider.Item) bool { return i.ID == stub.ID }) {
				t.Errorf("the open item %s did not load", stub.Key)
			}
		}
	}
	holder, err := p.ItemByKey(ctx, "OVERSIRE-1039")
	check(t, err)
	rels, err := p.Relations(ctx, holder)
	check(t, err)
	if !slices.ContainsFunc(rels, func(r wire.ItemRelation) bool { return r.Item.Key == "SLING-924" }) {
		t.Error("no relation to SLING-924:", len(rels))
	}
	found, err := p.ItemByKey(ctx, "SLING-924")
	if err != nil || found.Key != "SLING-924" {
		t.Error(found.Key, err)
	}
}
