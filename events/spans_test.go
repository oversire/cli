package events

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func srow(id string, from, to time.Duration) wire.AgentSpan {
	return wire.AgentSpan{ID: id, Start: t0.Add(from), End: t0.Add(to), Machine: "mbp", Harness: "claude", Session: "s1",
		Kind: wire.SpanMachine, Sub: "test", Name: "go test", Source: wire.SpanTranscript, Turn: 2, Item: "OVERSIRE-859"}
}

func spanIDs(spans []wire.AgentSpan) string {
	ids := make([]string, len(spans))
	for i, s := range spans {
		ids[i] = s.ID
	}
	return strings.Join(ids, ",")
}

func TestAppendSpansDropsARepeat(t *testing.T) {
	s, ctx := open(t), context.Background()
	r := srow("claude:t1", 0, time.Second)
	r.Approx, r.Parent, r.Tie, r.OutputTokens = true, "claude:p", wire.TieTask, 12
	rows, err := s.AppendSpans(ctx, []wire.AgentSpan{r, r})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows, err = s.AppendSpans(ctx, []wire.AgentSpan{r}); err != nil || len(rows) != 0 {
		t.Fatalf("a repeat is new: %+v %v", rows, err)
	}
	page, _ := s.SpansTail(ctx, 0, 0)
	r.Project = "oversire"
	if len(page.Rows) != 1 || page.Rows[0] != r || page.More || page.Next != 1 {
		t.Fatalf("%+v", page)
	}
	if h, _ := s.SpansHead(ctx); h != 1 {
		t.Fatalf("head %d", h)
	}
}

func TestAppendSpansQueuesOnAMember(t *testing.T) {
	s, ctx := open(t), context.Background()
	queue := true
	s.QueueWhen(func() bool { return queue })
	var got []wire.AgentSpan
	s.SubscribeSpans(func(rows []wire.AgentSpan) { got = append(got, rows...) })
	s.AppendSpans(ctx, []wire.AgentSpan{srow("claude:t1", 0, time.Second), srow("claude:t2", 0, time.Second)})
	if n, _ := s.PendingSpans(ctx); n != 2 {
		t.Fatalf("pending %d", n)
	}
	queue = false
	s.AppendSpans(ctx, []wire.AgentSpan{srow("claude:t3", 0, time.Second)})
	if n, _ := s.PendingSpans(ctx); n != 2 {
		t.Fatalf("home queued a row: %d", n)
	}
	if len(got) != 3 {
		t.Fatalf("published %d", len(got))
	}
}

func TestAppendSpansFillsTheParent(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	r := srow("claude:t1", 0, time.Second)
	r.Item = "oversire-859"
	rows, err := s.AppendSpans(ctx, []wire.AgentSpan{r})
	if err != nil || len(rows) != 1 || rows[0].Item != "OVERSIRE-859" || rows[0].ParentItem != "OVERSIRE-844" || rows[0].Project != "oversire" {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestNormalizeSpanRefusesAnEndBeforeTheStart(t *testing.T) {
	bad := map[string]func(*wire.AgentSpan){
		"end":     func(r *wire.AgentSpan) { r.End = r.Start.Add(-time.Millisecond) },
		"id":      func(r *wire.AgentSpan) { r.ID = "Claude:x" },
		"space":   func(r *wire.AgentSpan) { r.ID = "claude:a b" },
		"machine": func(r *wire.AgentSpan) { r.Machine = "" },
		"harness": func(r *wire.AgentSpan) { r.Harness = "" },
		"session": func(r *wire.AgentSpan) { r.Session = "" },
		"kind":    func(r *wire.AgentSpan) { r.Kind = "" },
		"source":  func(r *wire.AgentSpan) { r.Source = "" },
		"start":   func(r *wire.AgentSpan) { r.Start = time.Time{} },
	}
	for name, f := range bad {
		r := srow("claude:t1", 0, time.Second)
		f(&r)
		if _, err := NormalizeSpan(r); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	s := open(t)
	if _, err := s.AppendSpans(context.Background(), []wire.AgentSpan{srow("claude:ok", 0, 0), srow("bad", 0, 0)}); err == nil {
		t.Fatal("a bad row in the batch")
	}
	if p, _ := s.SpansTail(context.Background(), 0, 0); len(p.Rows) != 0 {
		t.Fatalf("a bad batch wrote %d rows", len(p.Rows))
	}
}

func TestNormalizeSpanClipsTheName(t *testing.T) {
	r := srow("claude:t1", 0, time.Second)
	r.Name = "git\n  push " + strings.Repeat("é", 100)
	r.Start, r.End = r.Start.Add(1500*time.Microsecond), r.End.Add(1500*time.Microsecond)
	g, err := NormalizeSpan(r)
	if err != nil {
		t.Fatal(err)
	}
	if n := []rune(g.Name); len(n) != 80 || !strings.HasPrefix(g.Name, "git push é") || !strings.HasSuffix(g.Name, "…") {
		t.Fatalf("%q", g.Name)
	}
	if g.Start.Nanosecond()%int(time.Millisecond) != 0 || g.Start.Location() != time.UTC {
		t.Fatalf("%v", g.Start)
	}
}

func TestSpansOverlapTheWindow(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.AppendSpans(ctx, []wire.AgentSpan{
		srow("claude:across", 0, 10*time.Second),
		srow("claude:before", 0, 5*time.Second),
		srow("claude:inside", 6*time.Second, 7*time.Second),
		srow("claude:after", 20*time.Second, 21*time.Second),
	})
	got, next, more, err := s.Spans(ctx, SpanFilter{Session: "s1", Since: t0.Add(5 * time.Second), Until: t0.Add(20 * time.Second)})
	if err != nil || spanIDs(got) != "claude:across,claude:inside" || next != 3 || more {
		t.Fatalf("%s %d %v %v", spanIDs(got), next, more, err)
	}
	if _, _, _, err := s.Spans(ctx, SpanFilter{}); err == nil {
		t.Fatal("no session and no item")
	}
	got, _, _, _ = s.Spans(ctx, SpanFilter{Items: []string{"oversire-859"}})
	if len(got) != 4 {
		t.Fatalf("by item: %s", spanIDs(got))
	}
}

func TestSpansPagesInStartOrder(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.AppendSpans(ctx, []wire.AgentSpan{srow("claude:c", 3*time.Second, 4*time.Second), srow("claude:a", 0, time.Second),
		srow("claude:b", time.Second, 2*time.Second)})
	got, next, more, _ := s.Spans(ctx, SpanFilter{Session: "s1", Limit: 2})
	if spanIDs(got) != "claude:a,claude:c" || next != 2 || !more {
		t.Fatalf("%s %d %v", spanIDs(got), next, more)
	}
	got, next, more, _ = s.Spans(ctx, SpanFilter{Session: "s1", Limit: 2, After: next})
	if spanIDs(got) != "claude:b" || next != 3 || more {
		t.Fatalf("%s %d %v", spanIDs(got), next, more)
	}
}

func TestSpansAgentFilter(t *testing.T) {
	s, ctx := open(t), context.Background()
	main, a1, a2 := srow("claude:main", 0, time.Second), srow("claude:a1", time.Second, 2*time.Second), srow("claude:a2", 2*time.Second, 3*time.Second)
	a1.Subagent, a2.Subagent = "a1", "a2"
	other := srow("claude:other", 0, time.Second)
	other.Session = "s2"
	s.AppendSpans(ctx, []wire.AgentSpan{main, a1, a2, other})
	for agent, want := range map[string]string{"": "claude:main,claude:a1,claude:a2", wire.AgentMain: "claude:main", "a1": "claude:a1"} {
		got, _, _, err := s.Spans(ctx, SpanFilter{Session: "s1", Agent: agent})
		if err != nil || spanIDs(got) != want {
			t.Errorf("agent %q: %s %v", agent, spanIDs(got), err)
		}
	}
}

func TestSpansTree(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	child, epic, other := srow("claude:child", 0, time.Second), srow("claude:epic", time.Second, 2*time.Second), srow("claude:other", 0, time.Second)
	epic.Item, other.Item = "OVERSIRE-844", "OVERSIRE-1"
	s.AppendSpans(ctx, []wire.AgentSpan{child, epic, other})
	if got, _, _, _ := s.Spans(ctx, SpanFilter{Items: []string{"OVERSIRE-844"}, Tree: true}); spanIDs(got) != "claude:child,claude:epic" {
		t.Fatalf("tree %s", spanIDs(got))
	}
	if got, _, _, _ := s.Spans(ctx, SpanFilter{Items: []string{"OVERSIRE-844"}}); spanIDs(got) != "claude:epic" {
		t.Fatalf("no tree %s", spanIDs(got))
	}
}

func TestOutboxFlushSendsSpans(t *testing.T) {
	ctx := context.Background()
	homeStore, member := open(t), open(t)
	var order []string
	inner := serveAs(t, homeStore, daemonCaller)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		order = append(order, r.URL.Path)
		http.Redirect(w, r, inner.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	o := NewOutbox(member, &home{base: srv.URL}, nil, nil)
	member.AppendSpans(ctx, []wire.AgentSpan{srow("claude:t1", 0, time.Second), srow("claude:t2", time.Second, 2*time.Second)})
	member.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0)})
	member.Append(ctx, []wire.EventDraft{draft("hook:1", "turn.ended", "X-1")})
	n, err := o.Flush(ctx)
	if n != 4 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if strings.Join(order, " ") != "/v1/events /v1/usage/rows /v1/spans/rows" {
		t.Fatalf("order %v", order)
	}
	if p, _ := member.PendingSpans(ctx); p != 0 {
		t.Fatalf("pending %d", p)
	}
	page, _ := homeStore.SpansTail(ctx, 0, 0)
	if spanIDs(page.Rows) != "claude:t1,claude:t2" {
		t.Fatalf("%+v", page)
	}
	if n, _ := homeStore.PendingSpans(ctx); n != 0 {
		t.Fatalf("home outbox %d", n)
	}
}

func TestOutboxSpansKeepRowsOnError(t *testing.T) {
	ctx := context.Background()
	homeStore, member := open(t), open(t)
	good := serveAs(t, homeStore, daemonCaller)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	h := &home{base: srv.URL}
	o := NewOutbox(member, h, nil, nil)
	member.AppendSpans(ctx, []wire.AgentSpan{srow("claude:t1", 0, time.Second), srow("claude:t2", 0, time.Second)})
	if _, err := o.Flush(ctx); err == nil {
		t.Fatal("no error on a 500")
	}
	if n, _ := member.PendingSpans(ctx); n != 2 {
		t.Fatalf("pending %d", n)
	}
	h.base = good.URL
	if n, err := o.Flush(ctx); n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := member.PendingSpans(ctx); n != 0 {
		t.Fatalf("pending %d", n)
	}
	// On home the flush clears the outbox.
	member.AppendSpans(ctx, []wire.AgentSpan{srow("claude:t3", 0, time.Second)})
	h.self = true
	if _, err := o.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := member.PendingSpans(ctx); n != 0 {
		t.Fatalf("home kept %d", n)
	}
}

func TestSpanRowsRouteRefusesApp(t *testing.T) {
	body, _ := json.Marshal(wire.AgentSpanAppend{Rows: []wire.AgentSpan{srow("claude:t1", 0, time.Second)}})
	for name, c := range map[string]server.Caller{
		"loopback": {Loopback: true},
		"app":      {DeviceID: "a1", Kind: string(wire.DeviceApp)},
		"none":     {},
	} {
		srv := serveAs(t, open(t), c)
		resp, err := http.Post(srv.URL+"/v1/spans/rows", "application/json", strings.NewReader(string(body)))
		if err != nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %v %v", name, resp, err)
		}
	}
	srv := serveAs(t, open(t), daemonCaller)
	resp, err := http.Post(srv.URL+"/v1/spans/rows", "application/json", strings.NewReader(string(body)))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("daemon: %v %v", resp, err)
	}
	var res wire.AgentSpanAppendResult
	json.NewDecoder(resp.Body).Decode(&res)
	if res.Accepted != 1 || res.Head != 1 {
		t.Fatalf("%+v", res)
	}
	if resp, _ := http.Post(srv.URL+"/v1/spans/rows", "application/json", strings.NewReader(`{"rows":[{"id":"bad"}]}`)); resp.StatusCode != 400 {
		t.Fatalf("bad row %d", resp.StatusCode)
	}
	over := wire.AgentSpanAppend{Rows: make([]wire.AgentSpan, wire.MaxSpanAppend+1)}
	b, _ := json.Marshal(over)
	if resp, _ := http.Post(srv.URL+"/v1/spans/rows", "application/json", strings.NewReader(string(b))); resp.StatusCode != 413 {
		t.Fatalf("too many %d", resp.StatusCode)
	}
	resp, err = http.Get(srv.URL + "/v1/spans/rows?after=0")
	var page wire.AgentSpanRowsPage
	if err != nil || json.NewDecoder(resp.Body).Decode(&page) != nil || spanIDs(page.Rows) != "claude:t1" {
		t.Fatalf("rows %+v %v", page, err)
	}
}

func TestTakeHomeCopiesSpans(t *testing.T) {
	ctx := context.Background()
	old, next := open(t), open(t)
	var rows []wire.AgentSpan
	for i := range 1200 {
		rows = append(rows, srow(fmt.Sprintf("claude:t%d", i), time.Duration(i)*time.Second, time.Duration(i+1)*time.Second))
	}
	for i := 0; i < len(rows); i += wire.MaxSpanAppend {
		if _, err := old.AppendSpans(ctx, rows[i:min(i+wire.MaxSpanAppend, len(rows))]); err != nil {
			t.Fatal(err)
		}
	}
	srv := serveAs(t, old, daemonCaller)
	next.QueueWhen(func() bool { return true })
	n, offline, err := NewRoutes(next, nil, nil).TakeHome(ctx, srv.URL, "")
	if err != nil || offline || n != 1200 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	got, _, _, _ := next.Spans(ctx, SpanFilter{Session: "s1"})
	if len(got) != 1200 {
		t.Fatalf("%d", len(got))
	}
	if p, _ := next.PendingSpans(ctx); p != 0 {
		t.Fatalf("the copy went to the outbox: %d", p)
	}
}

func TestTakeHomeSpansOldHomeHasNoRoute(t *testing.T) {
	ctx := context.Background()
	old := open(t)
	old.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0)})
	inner := serveAs(t, old, daemonCaller)
	// An old home that has the usage rows and no span route.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/spans/") {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, inner.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	n, offline, err := NewRoutes(open(t), nil, nil).TakeHome(ctx, srv.URL, "")
	if n != 1 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	none := httptest.NewServer(http.NotFoundHandler())
	defer none.Close()
	if n, offline, err := NewRoutes(open(t), nil, nil).TakeHome(ctx, none.URL, ""); n != 0 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
	}
}

func TestSetLinksMovesSpanParent(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.AppendSpans(ctx, []wire.AgentSpan{srow("claude:t1", 0, time.Second)})
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	page, _ := s.SpansTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "OVERSIRE-844" {
		t.Fatalf("%+v", page.Rows[0])
	}
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859"}})
	page, _ = s.SpansTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "" {
		t.Fatalf("%+v", page.Rows[0])
	}
}

func TestPruneClearsTheSpanName(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := t0.Add(100 * 24 * time.Hour)
	old := srow("claude:old", 9*24*time.Hour-time.Minute, 9*24*time.Hour-time.Second)
	fresh := srow("claude:new", 100*24*time.Hour-time.Hour, 100*24*time.Hour-time.Minute)
	s.AppendSpans(ctx, []wire.AgentSpan{old, fresh})
	if _, err := s.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	page, _ := s.SpansTail(ctx, 0, 0)
	if g := page.Rows[0]; g.Name != "" || !g.Start.Equal(old.Start) || !g.End.Equal(old.End) || g.Kind != old.Kind || g.Sub != old.Sub {
		t.Fatalf("%+v", g)
	}
	if g := page.Rows[1]; g.Name != "go test" {
		t.Fatalf("%+v", g)
	}
}

func TestTakeHomeRetiesAfterTheCopy(t *testing.T) {
	ctx := context.Background()
	old, next := open(t), open(t)
	sp := srow("claude:t1", 0, time.Minute)
	sp.Item = ""
	old.AppendSpans(ctx, []wire.AgentSpan{sp})
	old.Append(ctx, []wire.EventDraft{{ID: "t:1", At: t0.Add(time.Minute), Kind: "comment.created", Item: "OVERSIRE-900",
		ActorType: wire.ActorAgent, Actor: "claude s1", Via: "cli", Summary: "comment"}})
	srv := serveAs(t, old, daemonCaller)
	if _, _, err := NewRoutes(next, nil, nil).TakeHome(ctx, srv.URL, ""); err != nil {
		t.Fatal(err)
	}
	got, _, _, _ := next.Spans(ctx, SpanFilter{Session: "s1"})
	if len(got) != 1 || got[0].Item != "OVERSIRE-900" || got[0].Tie != wire.TieAction {
		t.Fatalf("%+v", got)
	}
}
