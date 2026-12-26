package events

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func urow(id string, at time.Time) wire.TokenUsage {
	return wire.TokenUsage{ID: id, At: at, Machine: "mbp", Harness: "claude", Model: "claude-opus-5-5", Session: "s1",
		Phase: wire.UsageWork, Tokens: wire.TokenCounts{Input: 10, Output: 5, CacheRead: 100, CacheWrite5m: 7, CacheWrite1h: 3, Reasoning: 2}}
}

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

// serveAs serves the event routes and the usage routes with a fixed caller.
func serveAs(t *testing.T, s *Store, c server.Caller) *httptest.Server {
	mux := http.NewServeMux()
	rowRoutes := webserver.NewUsageRoutes(s.Usage(), nil, nil, "mbp", "fritz")
	for _, r := range append(NewRoutes(s, nil).Routes(), rowRoutes.Routes(webserver.NewRowForward(&home{self: true}, http.DefaultClient))...) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mux.ServeHTTP(w, req.WithContext(server.WithCaller(obs.WithTrace(req.Context(), reqTrace), c)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

var daemonCaller = server.Caller{DeviceID: "d1", Kind: string(wire.DeviceDaemon), Machine: "mba"}

func TestOutboxFlushSendsUsage(t *testing.T) {
	ctx := context.Background()
	homeStore, member := open(t), open(t)
	srv := serveAs(t, homeStore, daemonCaller)
	o := NewOutbox(member, &home{base: srv.URL}, nil, nil)
	member.Append(ctx, []wire.EventDraft{draft("hook:1", "turn.ended", "X-1")})
	var rows []wire.TokenUsage
	for i := range 3 {
		rows = append(rows, urow(fmt.Sprintf("claude:m%d", i), t0.Add(time.Duration(i)*time.Second)))
	}
	member.Usage().AppendUsage(ctx, rows)
	n, err := o.Flush(ctx)
	if n != 4 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if p, _ := member.Usage().PendingUsage(ctx); p != 0 {
		t.Fatalf("pending %d", p)
	}
	page, _ := homeStore.Usage().UsageTail(ctx, 0, 0)
	if len(page.Rows) != 3 || page.Rows[0].ID != "claude:m0" || page.Rows[2].ID != "claude:m2" {
		t.Fatalf("%+v", page)
	}
	if ev, _ := homeStore.Tail(ctx, 0, 0); len(ev.Events) != 1 {
		t.Fatalf("events %+v", ev)
	}
	if n, _ := homeStore.Usage().PendingUsage(ctx); n != 0 {
		t.Fatalf("home outbox %d", n)
	}
}

func TestOutboxUsageKeepsRowsOnError(t *testing.T) {
	ctx := context.Background()
	homeStore, member := open(t), open(t)
	good := serveAs(t, homeStore, daemonCaller)
	fail := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, good.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	h := &home{base: srv.URL}
	o := NewOutbox(member, h, nil, nil)
	member.Usage().AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0), urow("claude:m2", t0)})
	if _, err := o.Flush(ctx); err == nil {
		t.Fatal("no error on a 500")
	}
	if n, _ := member.Usage().PendingUsage(ctx); n != 2 {
		t.Fatalf("pending %d", n)
	}
	h.base, fail = good.URL, false
	if n, err := o.Flush(ctx); n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := member.Usage().PendingUsage(ctx); n != 0 {
		t.Fatalf("pending %d", n)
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
	member.Usage().AppendSpans(ctx, []wire.AgentSpan{srow("claude:t1", 0, time.Second), srow("claude:t2", time.Second, 2*time.Second)})
	member.Usage().AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0)})
	member.Append(ctx, []wire.EventDraft{draft("hook:1", "turn.ended", "X-1")})
	n, err := o.Flush(ctx)
	if n != 4 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if strings.Join(order, " ") != "/v1/events /v1/usage/rows /v1/spans/rows" {
		t.Fatalf("order %v", order)
	}
	if p, _ := member.Usage().PendingSpans(ctx); p != 0 {
		t.Fatalf("pending %d", p)
	}
	page, _ := homeStore.Usage().SpansTail(ctx, 0, 0)
	if spanIDs(page.Rows) != "claude:t1,claude:t2" {
		t.Fatalf("%+v", page)
	}
	if n, _ := homeStore.Usage().PendingSpans(ctx); n != 0 {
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
	member.Usage().AppendSpans(ctx, []wire.AgentSpan{srow("claude:t1", 0, time.Second), srow("claude:t2", 0, time.Second)})
	if _, err := o.Flush(ctx); err == nil {
		t.Fatal("no error on a 500")
	}
	if n, _ := member.Usage().PendingSpans(ctx); n != 2 {
		t.Fatalf("pending %d", n)
	}
	h.base = good.URL
	if n, err := o.Flush(ctx); n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := member.Usage().PendingSpans(ctx); n != 0 {
		t.Fatalf("pending %d", n)
	}
	// On home the flush clears the outbox.
	member.Usage().AppendSpans(ctx, []wire.AgentSpan{srow("claude:t3", 0, time.Second)})
	h.self = true
	if _, err := o.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := member.Usage().PendingSpans(ctx); n != 0 {
		t.Fatalf("home kept %d", n)
	}
}

func TestTakeHomeCopiesUsage(t *testing.T) {
	ctx := context.Background()
	old, next := open(t), open(t)
	var rows []wire.TokenUsage
	for i := range 1200 {
		rows = append(rows, urow(fmt.Sprintf("claude:m%d", i), t0.Add(time.Duration(i)*time.Second)))
	}
	old.Usage().AppendUsage(ctx, rows)
	srv := serveAs(t, old, daemonCaller)
	next.Usage().QueueWhen(func() bool { return true })
	n, offline, err := NewRoutes(next, nil).TakeHome(ctx, srv.URL, "")
	if err != nil || offline || n != 1200 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	page, _ := next.Usage().UsageTail(ctx, 0, MaxLimit)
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
	n, offline, err := NewRoutes(open(t), nil).TakeHome(context.Background(), srv.URL, "")
	if n != 0 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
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
		if _, err := old.Usage().AppendSpans(ctx, rows[i:min(i+wire.MaxSpanAppend, len(rows))]); err != nil {
			t.Fatal(err)
		}
	}
	srv := serveAs(t, old, daemonCaller)
	next.Usage().QueueWhen(func() bool { return true })
	n, offline, err := NewRoutes(next, nil).TakeHome(ctx, srv.URL, "")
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
	old := open(t)
	old.Usage().AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0)})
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
	n, offline, err := NewRoutes(open(t), nil).TakeHome(ctx, srv.URL, "")
	if n != 1 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	none := httptest.NewServer(http.NotFoundHandler())
	defer none.Close()
	if n, offline, err := NewRoutes(open(t), nil).TakeHome(ctx, none.URL, ""); n != 0 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
	}
}

func TestTakeHomeRetiesAfterTheCopy(t *testing.T) {
	ctx := context.Background()
	old, next := open(t), open(t)
	sp := srow("claude:t1", 0, time.Minute)
	sp.Item = ""
	old.Usage().AppendSpans(ctx, []wire.AgentSpan{sp})
	old.Append(ctx, []wire.EventDraft{{ID: "t:1", At: t0.Add(time.Minute), Kind: "comment.created", Item: "OVERSIRE-900",
		ActorType: wire.ActorAgent, Actor: "claude s1", Via: "cli", Summary: "comment"}})
	srv := serveAs(t, old, daemonCaller)
	if _, _, err := NewRoutes(next, nil).TakeHome(ctx, srv.URL, ""); err != nil {
		t.Fatal(err)
	}
	got, _, _, _ := next.Usage().Spans(ctx, usage.SpanFilter{Session: "s1"})
	if len(got) != 1 || got[0].Item != "OVERSIRE-900" || got[0].Tie != wire.TieAction {
		t.Fatalf("%+v", got)
	}
}

func TestSetLinksMovesUsageParent(t *testing.T) {
	s, ctx := open(t), context.Background()
	r := urow("claude:m1", t0)
	r.Item = "OVERSIRE-859"
	s.Usage().AppendUsage(ctx, []wire.TokenUsage{r})
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	page, _ := s.Usage().UsageTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "OVERSIRE-844" {
		t.Fatalf("%+v", page.Rows[0])
	}
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859"}})
	page, _ = s.Usage().UsageTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "" {
		t.Fatalf("%+v", page.Rows[0])
	}
}

func TestSetLinksMovesSpanParent(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.Usage().AppendSpans(ctx, []wire.AgentSpan{srow("claude:t1", 0, time.Second)})
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	page, _ := s.Usage().SpansTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "OVERSIRE-844" {
		t.Fatalf("%+v", page.Rows[0])
	}
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859"}})
	page, _ = s.Usage().SpansTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "" {
		t.Fatalf("%+v", page.Rows[0])
	}
}
