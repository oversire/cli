package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

var t0 = time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	return openClock(t, func() time.Time { return t0.Add(time.Hour) })
}

// openClock is eventstest.Open for the tests of this package, which cannot import it.
func openClock(t *testing.T, clock func() time.Time) *Store {
	t.Helper()
	dir := t.TempDir()
	file := func(name string) *store.DB {
		db, err := store.Open(context.Background(), filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	s, err := New(context.Background(), file("core.db"), file("telemetry.db"), clock)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func draft(id, kind, item string) wire.EventDraft {
	return wire.EventDraft{ID: id, At: t0, Kind: kind, Item: item, ActorType: wire.ActorAgent, Actor: "claude/opus-5-5",
		Via: "hook", Summary: kind + " " + item, Payload: json.RawMessage(`{"turn":1}`)}
}

func TestAppendDropsARepeat(t *testing.T) {
	s, ctx := open(t), context.Background()
	rows, err := s.Append(ctx, []wire.EventDraft{draft("hook:a", "turn.ended", "oversire-374"), draft("hook:a", "turn.ended", "OVERSIRE-374")})
	if err != nil || len(rows) != 1 || rows[0].Item != "OVERSIRE-374" || rows[0].Seq != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	rows, _ = s.Append(ctx, []wire.EventDraft{draft("hook:a", "turn.ended", "OVERSIRE-374")})
	if len(rows) != 0 {
		t.Fatalf("a repeat is new: %+v", rows)
	}
	if h, _ := s.Head(ctx); h != 1 {
		t.Fatalf("head %d", h)
	}
}

func TestNormalize(t *testing.T) {
	d := draft("hook:b", "turn.ended", "X-1")
	d.Summary = strings.Repeat("é", 300)
	d.Payload = json.RawMessage(`{"a":"` + strings.Repeat("x", MaxEventPayloadForTest) + `"}`)
	n, err := Normalize(d)
	if err != nil || len([]rune(n.Summary)) != wire.MaxEventSummary || string(n.Payload) != "{}" {
		t.Fatalf("%d %s %v", len([]rune(n.Summary)), n.Payload, err)
	}
	for _, bad := range []func(*wire.EventDraft){
		func(d *wire.EventDraft) { d.ID = "nosource" },
		func(d *wire.EventDraft) { d.Kind = "Turn" },
		func(d *wire.EventDraft) { d.ActorType = "robot" },
		func(d *wire.EventDraft) { d.Via = "" },
	} {
		d := draft("hook:c", "turn.ended", "X-1")
		bad(&d)
		if _, err := Normalize(d); err == nil {
			t.Fatalf("no error for %+v", d)
		}
	}
}

const MaxEventPayloadForTest = wire.MaxEventPayload

func TestQueryByItemAndTree(t *testing.T) {
	s, ctx := open(t), context.Background()
	parent := draft("hook:p", "plan.started", "OVERSIRE-371")
	child := draft("hook:c", "turn.ended", "OVERSIRE-374")
	child.ParentItem = "OVERSIRE-371"
	late := draft("git:1", "git.commit", "OVERSIRE-375") // the link comes later
	other := draft("hook:o", "turn.ended", "OVERSIRE-9")
	if _, err := s.Append(ctx, []wire.EventDraft{parent, child, late, other}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-375", Parent: "OVERSIRE-371"}}); err != nil {
		t.Fatal(err)
	}
	page, err := s.Query(ctx, wire.EventQuery{Item: "oversire-371"})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	page, _ = s.Query(ctx, wire.EventQuery{Item: "OVERSIRE-371", Tree: true})
	if ids(page) != "hook:p hook:c git:1" || page.Events[2].ParentItem != "OVERSIRE-371" {
		t.Fatalf("tree %s %+v", ids(page), page.Events)
	}
	page, _ = s.Query(ctx, wire.EventQuery{Item: "OVERSIRE-371", Tree: true, Kinds: []string{"git.*", "plan.started"}})
	if ids(page) != "hook:p git:1" {
		t.Fatalf("kinds %s", ids(page))
	}
	page, _ = s.Query(ctx, wire.EventQuery{Item: "OVERSIRE-371", Tree: true, Limit: 1})
	if ids(page) != "hook:p" || !page.More || page.Next != 1 || page.Head != 4 {
		t.Fatalf("limit %+v", page)
	}
	page, _ = s.Query(ctx, wire.EventQuery{Item: "OVERSIRE-371", Tree: true, After: page.Next})
	if ids(page) != "hook:c git:1" || page.More {
		t.Fatalf("after %+v", page)
	}
	// A new row of a linked item gets its parent at write time.
	rows, _ := s.Append(ctx, []wire.EventDraft{draft("git:2", "git.push", "OVERSIRE-375")})
	if rows[0].ParentItem != "OVERSIRE-371" {
		t.Fatalf("%+v", rows[0])
	}
	// A move to another parent changes the old rows.
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-375", Parent: "OVERSIRE-300"}})
	page, _ = s.Query(ctx, wire.EventQuery{Item: "OVERSIRE-300", Tree: true})
	if ids(page) != "git:1 git:2" {
		t.Fatalf("moved %s", ids(page))
	}
}

// An epic row keeps the epic as its parent. A sub-item link, or no parent, must not replace it.
func TestSetLinksKeepsEpicRows(t *testing.T) {
	s, ctx := open(t), context.Background()
	added := draft("plane:epic-m1:add:a", "epic.item_added", "OVERSIRE-375")
	added.ParentItem = "EPIC-AB12"
	plain := draft("hook:x", "item.updated", "OVERSIRE-375")
	solo := draft("plane:epic-m1:add:b", "epic.item_added", "OVERSIRE-376")
	solo.ParentItem = "EPIC-AB12"
	if _, err := s.Append(ctx, []wire.EventDraft{added, plain, solo}); err != nil {
		t.Fatal(err)
	}
	n, err := s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-375", Parent: "OVERSIRE-371"}, {Item: "OVERSIRE-376"}})
	if err != nil || n != 1 {
		t.Fatalf("changed %d %v", n, err)
	}
	page, _ := s.Query(ctx, wire.EventQuery{Item: "OVERSIRE-375"})
	for _, e := range page.Events {
		if want := map[string]string{"hook:x": "OVERSIRE-371"}[e.ID]; want == "" && e.ParentItem != "EPIC-AB12" || want != "" && e.ParentItem != want {
			t.Fatalf("%s has parent %q", e.ID, e.ParentItem)
		}
	}
	page, _ = s.Query(ctx, wire.EventQuery{Item: "EPIC-AB12", Tree: true})
	if ids(page) != "plane:epic-m1:add:a plane:epic-m1:add:b" {
		t.Fatalf("epic rows lost their parent: %s", ids(page))
	}
}

func TestQueryTreeOnEpicKey(t *testing.T) {
	s, ctx := open(t), context.Background()
	created := draft("plane:epic-m1:created", "epic.created", "EPIC-AB12")
	added := draft("plane:epic-m1:add:a", "epic.item_added", "OVERSIRE-375")
	added.ParentItem = "EPIC-AB12"
	other := draft("hook:y", "turn.ended", "OVERSIRE-375")
	if _, err := s.Append(ctx, []wire.EventDraft{created, added, other}); err != nil {
		t.Fatal(err)
	}
	page, _ := s.Query(ctx, wire.EventQuery{Item: "EPIC-AB12", Tree: true})
	if ids(page) != "plane:epic-m1:created plane:epic-m1:add:a" {
		t.Fatalf("epic tree %s", ids(page))
	}
}

func ids(p wire.EventPage) string {
	var out []string
	for _, e := range p.Events {
		out = append(out, e.ID)
	}
	return strings.Join(out, " ")
}

func TestSpoolDrain(t *testing.T) {
	s, ctx := open(t), context.Background()
	sp := NewSpool(filepath.Join(t.TempDir(), "events.spool"))
	if n, err := sp.Drain(ctx, s); n != 0 || err != nil {
		t.Fatalf("empty %d %v", n, err)
	}
	sp.Write([]wire.EventDraft{draft("hook:1", "turn.ended", "X-1"), draft("hook:1", "turn.ended", "X-1")})
	f, _ := os.OpenFile(sp.path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("not json\n")
	f.Close()
	sp.Write([]wire.EventDraft{draft("hook:2", "turn.ended", "X-1")})
	n, err := sp.Drain(ctx, s)
	if n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := os.Stat(sp.path + ".draining"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the spool stays")
	}
}

type home struct {
	base string
	self bool
}

func (h *home) HomeEndpoint() (string, string, bool) { return h.base, "tok", h.self }

func (h *home) Info() (string, string) { return "g1", "mba" }

func (h *home) Self() fleet.GroupMember { return fleet.GroupMember{} }

// flaky fails the first n requests.
type flaky struct {
	mu   sync.Mutex
	n    int
	next http.RoundTripper
	got  []string
}

func (f *flaky) Do(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r.Header.Get("Authorization"))
	if f.n > 0 {
		f.n--
		return nil, errors.New("down")
	}
	return f.next.RoundTrip(r)
}

func serve(t *testing.T, s *Store) *httptest.Server {
	mux := http.NewServeMux()
	for _, r := range NewRoutes(s, nil).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestOutboxSendsOnceAfterAFailure(t *testing.T) {
	ctx := context.Background()
	homeStore, member := open(t), open(t)
	srv := serve(t, homeStore)
	client := &flaky{n: 1, next: http.DefaultTransport}
	h := &home{base: srv.URL}
	o := NewOutbox(member, h, client, nil)
	at := draft("hook:1", "turn.ended", "X-1")
	member.Append(ctx, []wire.EventDraft{at, draft("hook:2", "wait.started", "X-1")})
	if p, _ := member.Pending(ctx); p != 2 {
		t.Fatalf("pending %d", p)
	}
	if _, err := o.Flush(ctx); err == nil {
		t.Fatal("no error when the home is down")
	}
	if n, err := o.Flush(ctx); n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := o.Flush(ctx); n != 0 {
		t.Fatalf("again %d", n)
	}
	// A second send of the same rows is a no-op on the home.
	o.send(ctx, srv.URL+"/v1/events", "tok", wire.EventAppend{Events: []wire.EventDraft{at}})
	page, _ := homeStore.Tail(ctx, 0, 0)
	if ids(page) != "hook:1 hook:2" || !page.Events[0].At.Equal(t0) {
		t.Fatalf("%+v", page)
	}
	if client.got[0] != "Bearer tok" {
		t.Fatalf("%v", client.got)
	}
	// The home itself does not queue.
	h.self = true
	homeStore.Usage().QueueWhen(o.Member)
	member.Append(ctx, []wire.EventDraft{draft("hook:3", "turn.ended", "X-1")})
	if p, _ := member.Pending(ctx); p != 0 {
		t.Fatalf("home pending %d", p)
	}
}

func TestRoutes(t *testing.T) {
	s := open(t)
	srv := serve(t, s)
	post := func(path, body string) (int, string) {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	d, _ := json.Marshal(wire.EventAppend{Events: []wire.EventDraft{draft("app:1", "item.viewed", "x-2")}})
	if code, body := post("/v1/events", string(d)); code != 200 || !strings.Contains(body, `"accepted":1`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := post("/v1/events", `{"events":[{"id":"bad"}]}`); code != 400 {
		t.Fatalf("bad draft %d", code)
	}
	if code, _ := post("/v1/events", `{"events":[],"x":1}`); code != 400 {
		t.Fatalf("unknown field %d", code)
	}
	if code, body := post("/v1/events/links", `{"links":[{"item":"X-2","parent":"X-1"}]}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	resp, _ := http.Get(srv.URL + "/v1/items/X-1/events?tree=1&kinds=item.*")
	var page wire.EventPage
	json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if ids(page) != "app:1" || page.Events[0].ParentItem != "X-1" {
		t.Fatalf("%+v", page)
	}
	resp, _ = http.Get(srv.URL + "/v1/events/rows?kinds=nothing.*")
	page = wire.EventPage{}
	json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if len(page.Events) != 0 {
		t.Fatalf("rows kinds %+v", page)
	}
	if resp, _ := http.Get(srv.URL + "/v1/events/rows?limit=5000"); resp.StatusCode != 400 {
		t.Fatalf("limit %d", resp.StatusCode)
	}
}

func TestRowsFilterByProjectAndSince(t *testing.T) {
	s, ctx := open(t), context.Background()
	yesterday := t0.AddDate(0, 0, -1)
	row := func(id, project string, at time.Time) wire.EventDraft {
		d := draft("app:"+id, "item.shipped", "K-1")
		d.Project, d.At = project, at
		return d
	}
	s.Append(ctx, []wire.EventDraft{row("a", "CAR", yesterday), row("b", "CAR", t0), row("c", "sling", yesterday), row("d", "sling", t0)})
	srv := serve(t, s)
	get := func(query string) wire.EventPage {
		resp, err := http.Get(srv.URL + "/v1/events/rows?" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var p wire.EventPage
		json.NewDecoder(resp.Body).Decode(&p)
		return p
	}
	since := t0.UTC().Format(time.RFC3339)
	for query, want := range map[string]string{
		"":                                    "app:a app:b app:c app:d",
		"project=car":                         "app:a app:b",
		"project=SLING":                       "app:c app:d",
		"since=" + since:                      "app:b app:d",
		"project=CAR&since=" + since:          "app:b",
		"kinds=queue.*":                       "",
		"newest=1":                            "app:d app:c app:b app:a",
		"newest=1&limit=2&before=4":           "app:c app:b",
		"newest=1&project=sling&kinds=item.*": "app:d app:c",
	} {
		if got := ids(get(query)); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
}

func TestRowsBadSinceIs400(t *testing.T) {
	srv := serve(t, open(t))
	for _, since := range []string{"yesterday", "2026-10-30", "2026-10-30 09:00:00"} {
		resp, err := http.Get(srv.URL + "/v1/events/rows?" + url.Values{"since": {since}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("since %q: %d", since, resp.StatusCode)
		}
	}
}

func TestTakeHomeCopiesTheRows(t *testing.T) {
	ctx := context.Background()
	old, next := open(t), open(t)
	var drafts []wire.EventDraft
	for i := range 1500 {
		drafts = append(drafts, draft("hook:"+strings.Repeat("x", 1)+string(rune('a'+i%26))+time.Duration(i).String(), "turn.ended", "X-1"))
	}
	old.Append(ctx, drafts)
	srv := serve(t, old)
	next.Usage().QueueWhen(func() bool { return true })
	next.Append(ctx, []wire.EventDraft{drafts[0]})
	n, offline, err := NewRoutes(next, nil).TakeHome(ctx, srv.URL, "")
	if err != nil || offline || n != 1499 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	if p, _ := next.Pending(ctx); p != 1 {
		t.Fatalf("the copy went to the outbox: %d", p)
	}
	srv.Close()
	if _, offline, err := NewRoutes(next, nil).TakeHome(ctx, srv.URL, ""); !offline || err != nil {
		t.Fatalf("%v %v", offline, err)
	}
}

func TestResolver(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-374", Parent: "OVERSIRE-371"}})
	r := NewResolver(s, func(run string) string {
		if run == "r1" {
			return "oversire-374"
		}
		return ""
	})
	for h, want := range map[Hint]string{
		{SessionKey: "work:OVERSIRE-374"}:                            "OVERSIRE-374",
		{SessionKey: "plan:oversire-12"}:                             "OVERSIRE-12",
		{SessionKey: "runbook:r1.build.0"}:                           "OVERSIRE-374",
		{Path: "/Users/x/ws/.wt/oversire-377/cli"}:                   "OVERSIRE-377",
		{Branch: "oversire-381"}:                                     "OVERSIRE-381",
		{Branch: "fritz/towertail-2-fix"}:                            "TOWERTAIL-2",
		{Message: "Fix the build\n\nItem: OVERSIRE-380\n"}:           "OVERSIRE-380",
		{Branch: "main", Path: "/Users/x/repo"}:                      "",
		{SessionKey: "runbook:zz.build.0", Path: "/a/.wt/sling-3/x"}: "SLING-3",
	} {
		if got := r.Item(h); got != want {
			t.Errorf("%+v: %q, want %q", h, got, want)
		}
	}
	var item, parent string
	r.Fill(ctx, &item, &parent, Hint{SessionKey: "work:OVERSIRE-374"})
	if item != "OVERSIRE-374" || parent != "OVERSIRE-371" {
		t.Fatalf("%s %s", item, parent)
	}
}

func TestAppendAfterABadDraft(t *testing.T) {
	s, ctx := open(t), context.Background()
	if _, err := s.Append(ctx, []wire.EventDraft{{ID: "bad"}}); err == nil {
		t.Fatal("a bad draft passed")
	}
	done := make(chan []wire.Event, 1)
	go func() {
		rows, _ := s.Append(ctx, []wire.EventDraft{draft("hook:ok", "turn.ended", "OVERSIRE-1")})
		done <- rows
	}()
	select {
	case rows := <-done:
		if len(rows) != 1 {
			t.Fatalf("rows: %+v", rows)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Append blocks after an error")
	}
}

func TestQueryAllReadsKindsAcrossItems(t *testing.T) {
	s, ctx := open(t), context.Background()
	rows := []wire.EventDraft{draft("git:1", "git.merge", "APP-1"), draft("git:2", "git.commit", "APP-1"), draft("git:3", "git.merge", "APP-2"),
		draft("git:4", "git.merge", "")}
	if _, err := s.Append(ctx, rows); err != nil {
		t.Fatal(err)
	}
	page, err := s.QueryAll(ctx, wire.EventQuery{Kinds: []string{"git.merge"}, Limit: 1})
	if err != nil || ids(page) != "git:1" || !page.More {
		t.Fatalf("%v %+v", err, page)
	}
	page, err = s.QueryAll(ctx, wire.EventQuery{Kinds: []string{"git.merge"}, After: page.Next})
	if err != nil || ids(page) != "git:3" || page.More {
		t.Fatalf("%v %+v", err, page)
	}
}

func TestBetweenReadsKindsInThePeriod(t *testing.T) {
	s, ctx := open(t), context.Background()
	at := func(d wire.EventDraft, h int) wire.EventDraft { d.At = t0.Add(time.Duration(h) * time.Hour); return d }
	rows := []wire.EventDraft{
		at(draft("hook:late", "turn.ended", "APP-1"), 3),
		at(draft("hook:before", "turn.ended", "APP-1"), -1),
		at(draft("hook:early", "turn.ended", ""), 1),
		at(draft("hook:until", "turn.ended", "APP-1"), 5),
		at(draft("hook:other", "turn.started", "APP-1"), 2),
		at(draft("hook:since", "turn.ended", "APP-2"), 0),
	}
	if _, err := s.Append(ctx, rows); err != nil {
		t.Fatal(err)
	}
	got, err := s.Between(ctx, []string{"turn.ended"}, t0, t0.Add(5*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range got {
		names = append(names, e.ID)
	}
	if strings.Join(names, ",") != "hook:since,hook:early,hook:late" {
		t.Fatalf("rows %v", names)
	}
	if got, err := s.Between(ctx, []string{"turn.ended"}, t0, t0.Add(5*time.Hour), 2); err != nil || len(got) != 2 || got[1].ID != "hook:early" {
		t.Fatalf("limit: %+v %v", got, err)
	}
	if _, err := s.Between(ctx, nil, t0, t0.Add(time.Hour), 10); err == nil {
		t.Fatal("empty kinds must fail")
	}
}

// A stop between the two files leaves the old parent in telemetry.db. The next call repairs it.
func TestSetLinksRepairsTelemetry(t *testing.T) {
	s, ctx := open(t), context.Background()
	usage := urow("claude:u1", t0)
	usage.Item = "X-2"
	span := srow("claude:s1", 0, time.Minute)
	span.Item = "X-2"
	s.Usage().AppendUsage(ctx, []wire.TokenUsage{usage})
	s.Usage().AppendSpans(ctx, []wire.AgentSpan{span})
	if _, _, err := s.Log().SetLinks(ctx, []event.Link{{Item: "X-2", Parent: "X-1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetLinks(ctx, []wire.ItemLink{{Item: "X-2", Parent: "X-1"}}); err != nil {
		t.Fatal(err)
	}
	u, _ := s.Usage().UsageTail(ctx, 0, 0)
	sp, _ := s.Usage().SpansTail(ctx, 0, 0)
	if len(u.Rows) != 1 || len(sp.Rows) != 1 || u.Rows[0].ParentItem != "X-1" || sp.Rows[0].ParentItem != "X-1" {
		t.Fatalf("%+v %+v", u.Rows, sp.Rows)
	}
}

const (
	reqTrace = "11111111111111111111111111111111" // the trace of each request of serveAs
	rowTrace = "abcdef22222222222222222222222222"
)

// traces gives "id=trace/cause" of each row.
func traces(t *testing.T, s *Store) string {
	t.Helper()
	page, err := s.Tail(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range page.Events {
		out = append(out, e.ID+"="+e.Trace+"/"+e.Cause)
	}
	return strings.Join(out, " ")
}

func TestCopiedRowsKeepTheirTrace(t *testing.T) {
	ctx := context.Background()
	member, main, next := open(t), open(t), open(t)
	own := draft("hook:own", "turn.ended", "X-1")
	own.Trace, own.Cause = rowTrace, "hook:before"
	srv := serveAs(t, main, daemonCaller)
	o := NewOutbox(member, &home{base: srv.URL}, nil, nil)
	member.Append(ctx, []wire.EventDraft{own, draft("hook:bare", "turn.ended", "X-1")})
	if _, err := o.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	want := "hook:own=" + rowTrace + "/hook:before hook:bare=/"
	if got := traces(t, main); got != want {
		t.Fatalf("home: %s", got)
	}
	if _, _, err := NewRoutes(next, nil).TakeHome(obs.WithTrace(ctx, reqTrace), srv.URL, ""); err != nil {
		t.Fatal(err)
	}
	if got := traces(t, next); got != want {
		t.Fatalf("moved home: %s", got)
	}
	// A caller that is not a daemon gives its trace to a row with none.
	o = NewOutbox(member, &home{base: serveAs(t, next, server.Caller{Kind: string(wire.DeviceCLI)}).URL}, nil, nil)
	member.Append(ctx, []wire.EventDraft{draft("app:x", "item.viewed", "X-1")})
	if _, err := o.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if got := traces(t, next); got != want+" app:x="+reqTrace+"/" {
		t.Fatalf("cli: %s", got)
	}
}

// oldHome refuses the fields that a daemon before trace and cause does not know.
type oldHome struct{ refused int }

func (h *oldHome) Do(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(body, []byte(`"trace"`)) || bytes.Contains(body, []byte(`"cause"`)) {
		h.refused++
		return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`unknown field "trace"`))}, nil
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return http.DefaultTransport.RoundTrip(r)
}

func TestOutboxDropsTheTraceForAnOldHome(t *testing.T) {
	ctx := context.Background()
	member, main := open(t), open(t)
	client := &oldHome{}
	o := NewOutbox(member, &home{base: serve(t, main).URL}, client, nil)
	for _, id := range []string{"hook:1", "hook:2"} {
		d := draft(id, "turn.ended", "X-1")
		d.Trace, d.Cause = rowTrace, "hook:0"
		member.Append(ctx, []wire.EventDraft{d})
		if n, err := o.Flush(ctx); n != 1 || err != nil {
			t.Fatalf("%s: %d %v", id, n, err)
		}
	}
	if p, _ := member.Pending(ctx); p != 0 || client.refused != 1 {
		t.Fatalf("pending %d, refused %d", p, client.refused)
	}
	if got := traces(t, main); got != "hook:1=/ hook:2=/" {
		t.Fatalf("%s", got)
	}
}

func TestRowsFilterByTrace(t *testing.T) {
	s, ctx := open(t), context.Background()
	traced := draft("app:a", "item.viewed", "X-1")
	traced.Trace = rowTrace
	s.Append(ctx, []wire.EventDraft{traced, draft("app:b", "item.viewed", "X-1")})
	srv := serve(t, s)
	for query, want := range map[string]string{
		"trace=abcdef":                   "200 app:a",
		"trace=" + rowTrace + "&limit=1": "200 app:a",
		"trace=abcde9":                   "200 ",
		"trace=abc":                      "400 ",
		"trace=":                         "400 ",
		"trace=abcdef&newest=1":          "400 ",
		"trace=abcdef&kinds=item.*":      "400 ",
	} {
		resp, err := http.Get(srv.URL + "/v1/events/rows?" + query)
		if err != nil {
			t.Fatal(err)
		}
		var p wire.EventPage
		json.NewDecoder(resp.Body).Decode(&p)
		resp.Body.Close()
		if got := fmt.Sprintf("%d %s", resp.StatusCode, ids(p)); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
}
