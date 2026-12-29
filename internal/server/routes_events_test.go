//nolint:errcheck // a test ignores a failed write; it sees what arrives
package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
)

// openEvents gives the events of a daemon at rowT0.
func openEvents(t *testing.T) *usage.Events {
	t.Helper()
	return usagetest.Open(t, func() time.Time { return rowT0.Add(time.Hour) })
}

func hookDraft(id, kind, item string) event.Draft {
	return event.Draft{ID: id, At: rowT0, Kind: kind, Item: item, ActorType: event.ActorAgent, Actor: "claude/opus-5-5",
		Via: "hook", Summary: kind + " " + item, Payload: json.RawMessage(`{"turn":1}`)}
}

func pageIDs(p event.EventPage) string {
	var out []string
	for _, e := range p.Events {
		out = append(out, e.ID)
	}
	return strings.Join(out, " ")
}

func serveEvents(t *testing.T, s *usage.Events) *httptest.Server {
	mux := http.NewServeMux()
	for _, r := range server.NewEventRoutes(s, nil).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// serveEventsAs serves the event routes and the usage routes with a fixed caller.
func serveEventsAs(t *testing.T, s *usage.Events, c server.Caller) *httptest.Server {
	mux := usageMux(rowRoutes(s.Usage()), fakeHome{self: true})
	for _, r := range server.NewEventRoutes(s, nil).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mux.ServeHTTP(w, req.WithContext(server.WithCaller(obs.WithTrace(req.Context(), reqTrace), c)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const (
	reqTrace = "11111111111111111111111111111111" // the trace of each request of serveEventsAs
	rowTrace = "abcdef22222222222222222222222222"
)

// rowTraces gives "id=trace/cause" of each row.
func rowTraces(t *testing.T, s *usage.Events) string {
	t.Helper()
	page, err := s.Log().Records(context.Background(), event.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range page.Events {
		out = append(out, e.ID+"="+e.Trace+"/"+e.Cause)
	}
	return strings.Join(out, " ")
}

func TestRoutes(t *testing.T) {
	s := openEvents(t)
	srv := serveEvents(t, s)
	post := func(path, body string) (int, string) {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	d, _ := json.Marshal(event.EventAppend{Events: []event.Draft{hookDraft("app:1", "item.viewed", "x-2")}})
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
	var page event.EventPage
	json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if pageIDs(page) != "app:1" || page.Events[0].ParentItem != "X-1" {
		t.Fatalf("%+v", page)
	}
	added := hookDraft("plane:add:x3", "epic.item_added", "X-3")
	added.ParentItem = "EPIC-AB12"
	d, _ = json.Marshal(event.EventAppend{Events: []event.Draft{added, hookDraft("app:3", "item.viewed", "X-3")}})
	if code, body := post("/v1/events", string(d)); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	resp, _ = http.Get(srv.URL + "/v1/items/EPIC-AB12/events?tree=1&kinds=item.*")
	page = event.EventPage{}
	json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if pageIDs(page) != "app:3" {
		t.Fatalf("epic tree %s", pageIDs(page))
	}
	resp, _ = http.Get(srv.URL + "/v1/events/rows?kinds=nothing.*")
	page = event.EventPage{}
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
	s, ctx := openEvents(t), context.Background()
	yesterday := rowT0.AddDate(0, 0, -1)
	row := func(id, project string, at time.Time) event.Draft {
		d := hookDraft("app:"+id, "item.shipped", "K-1")
		d.Project, d.At = project, at
		return d
	}
	s.Append(ctx, []event.Draft{row("a", "CAR", yesterday), row("b", "CAR", rowT0), row("c", "sling", yesterday), row("d", "sling", rowT0)})
	srv := serveEvents(t, s)
	get := func(query string) event.EventPage {
		resp, err := http.Get(srv.URL + "/v1/events/rows?" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var p event.EventPage
		json.NewDecoder(resp.Body).Decode(&p)
		return p
	}
	since := rowT0.UTC().Format(time.RFC3339)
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
		if got := pageIDs(get(query)); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
}

func TestRowsBadSinceIs400(t *testing.T) {
	srv := serveEvents(t, openEvents(t))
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
	old, next := openEvents(t), openEvents(t)
	var drafts []event.Draft
	for i := range 1500 {
		drafts = append(drafts, hookDraft("hook:"+strings.Repeat("x", 1)+string(rune('a'+i%26))+time.Duration(i).String(), "turn.ended", "X-1"))
	}
	old.Append(ctx, drafts)
	srv := serveEvents(t, old)
	next.Usage().QueueWhen(func() bool { return true })
	next.Append(ctx, []event.Draft{drafts[0]})
	n, offline, err := server.NewEventRoutes(next, nil).TakeHome(ctx, srv.URL, "")
	if err != nil || offline || n != 1499 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	if p, _ := next.Log().UplinkPending(ctx); p != 1 {
		t.Fatalf("the copy went to the outbox: %d", p)
	}
	srv.Close()
	if _, offline, err := server.NewEventRoutes(next, nil).TakeHome(ctx, srv.URL, ""); !offline || err != nil {
		t.Fatalf("%v %v", offline, err)
	}
}

func TestCopiedRowsKeepTheirTrace(t *testing.T) {
	ctx := context.Background()
	member, main, next := openEvents(t), openEvents(t), openEvents(t)
	own := hookDraft("hook:own", "turn.ended", "X-1")
	own.Trace, own.Cause = rowTrace, "hook:before"
	srv := serveEventsAs(t, main, daemonCaller)
	o := server.NewEventOutbox(member, &fakeHome{base: srv.URL, token: "tok"}, nil, nil)
	member.Append(ctx, []event.Draft{own, hookDraft("hook:bare", "turn.ended", "X-1")})
	if _, err := o.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	want := "hook:own=" + rowTrace + "/hook:before hook:bare=/"
	if got := rowTraces(t, main); got != want {
		t.Fatalf("home: %s", got)
	}
	if _, _, err := server.NewEventRoutes(next, nil).TakeHome(obs.WithTrace(ctx, reqTrace), srv.URL, ""); err != nil {
		t.Fatal(err)
	}
	if got := rowTraces(t, next); got != want {
		t.Fatalf("moved home: %s", got)
	}
	// A caller that is not a daemon gives its trace to a row with none.
	o = server.NewEventOutbox(member, &fakeHome{base: serveEventsAs(t, next, server.Caller{Kind: string(fleet.DeviceCLI)}).URL, token: "tok"}, nil, nil)
	member.Append(ctx, []event.Draft{hookDraft("app:x", "item.viewed", "X-1")})
	if _, err := o.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rowTraces(t, next); got != want+" app:x="+reqTrace+"/" {
		t.Fatalf("cli: %s", got)
	}
}

func TestRowsFilterByTrace(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	traced := hookDraft("app:a", "item.viewed", "X-1")
	traced.Trace = rowTrace
	s.Append(ctx, []event.Draft{traced, hookDraft("app:b", "item.viewed", "X-1")})
	srv := serveEvents(t, s)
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
		var p event.EventPage
		json.NewDecoder(resp.Body).Decode(&p)
		resp.Body.Close()
		if got := fmt.Sprintf("%d %s", resp.StatusCode, pageIDs(p)); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
}

func TestTakeHomeCopiesUsage(t *testing.T) {
	ctx := context.Background()
	old, next := openEvents(t), openEvents(t)
	var rows []usage.TokenUsage
	for i := range 1200 {
		rows = append(rows, urow(fmt.Sprintf("claude:m%d", i), rowT0.Add(time.Duration(i)*time.Second)))
	}
	old.Usage().AppendUsage(ctx, rows)
	srv := serveEventsAs(t, old, daemonCaller)
	next.Usage().QueueWhen(func() bool { return true })
	n, offline, err := server.NewEventRoutes(next, nil).TakeHome(ctx, srv.URL, "")
	if err != nil || offline || n != 1200 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	page, _ := next.Usage().UsageTail(ctx, 0, event.MaxLimit)
	if len(page.Rows) != 1000 || !page.More {
		t.Fatalf("%d %v", len(page.Rows), page.More)
	}
	if p, _ := next.Usage().PendingUsage(ctx); p != 0 {
		t.Fatalf("the copy went to the outbox: %d", p)
	}
	if n, _, _ := next.Usage().UsageSum(ctx, usage.UsageSumFilter{Session: "s1"}); n.Input != 12000 {
		t.Fatalf("%+v", n)
	}
}

func TestTakeHomeUsageOldHomeHasNoRoute(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	n, offline, err := server.NewEventRoutes(openEvents(t), nil).TakeHome(context.Background(), srv.URL, "")
	if n != 0 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
	}
}

func TestTakeHomeCopiesSpans(t *testing.T) {
	ctx := context.Background()
	old, next := openEvents(t), openEvents(t)
	var rows []usage.AgentSpan
	for i := range 1200 {
		rows = append(rows, srow(fmt.Sprintf("claude:t%d", i), time.Duration(i)*time.Second, time.Duration(i+1)*time.Second))
	}
	for i := 0; i < len(rows); i += usage.MaxSpanAppend {
		if _, err := old.Usage().AppendSpans(ctx, rows[i:min(i+usage.MaxSpanAppend, len(rows))]); err != nil {
			t.Fatal(err)
		}
	}
	srv := serveEventsAs(t, old, daemonCaller)
	next.Usage().QueueWhen(func() bool { return true })
	n, offline, err := server.NewEventRoutes(next, nil).TakeHome(ctx, srv.URL, "")
	if err != nil || offline || n != 1200 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	got, _, _, _ := next.Usage().Spans(ctx, usage.SpanFilter{Session: "s1"})
	if len(got) != 1200 {
		t.Fatalf("%d", len(got))
	}
	if p, _ := next.Usage().PendingSpans(ctx); p != 0 {
		t.Fatalf("the copy went to the outbox: %d", p)
	}
}

func TestTakeHomeSpansOldHomeHasNoRoute(t *testing.T) {
	ctx := context.Background()
	old := openEvents(t)
	old.Usage().AppendUsage(ctx, []usage.TokenUsage{urow("claude:m1", rowT0)})
	inner := serveEventsAs(t, old, daemonCaller)
	// An old home that has the usage rows and no span route.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/spans/") {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, inner.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	n, offline, err := server.NewEventRoutes(openEvents(t), nil).TakeHome(ctx, srv.URL, "")
	if n != 1 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	none := httptest.NewServer(http.NotFoundHandler())
	defer none.Close()
	if n, offline, err := server.NewEventRoutes(openEvents(t), nil).TakeHome(ctx, none.URL, ""); n != 0 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
	}
}

func TestTakeHomeRetiesAfterTheCopy(t *testing.T) {
	ctx := context.Background()
	old, next := openEvents(t), openEvents(t)
	sp := srow("claude:t1", 0, time.Minute)
	sp.Item = ""
	old.Usage().AppendSpans(ctx, []usage.AgentSpan{sp})
	old.Append(ctx, []event.Draft{{ID: "t:1", At: rowT0.Add(time.Minute), Kind: "comment.created", Item: "OVERSIRE-900",
		ActorType: event.ActorAgent, Actor: "claude s1", Via: "cli", Summary: "comment"}})
	srv := serveEventsAs(t, old, daemonCaller)
	if _, _, err := server.NewEventRoutes(next, nil).TakeHome(ctx, srv.URL, ""); err != nil {
		t.Fatal(err)
	}
	got, _, _, _ := next.Usage().Spans(ctx, usage.SpanFilter{Session: "s1"})
	if len(got) != 1 || got[0].Item != "OVERSIRE-900" || got[0].Tie != usage.TieAction {
		t.Fatalf("%+v", got)
	}
}
