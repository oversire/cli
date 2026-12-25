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

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func urow(id string, at time.Time) wire.TokenUsage {
	return wire.TokenUsage{ID: id, At: at, Machine: "mbp", Harness: "claude", Model: "claude-opus-5-5", Session: "s1",
		Phase: wire.UsageWork, Tokens: wire.TokenCounts{Input: 10, Output: 5, CacheRead: 100, CacheWrite5m: 7, CacheWrite1h: 3, Reasoning: 2}}
}

// serveAs serves the routes with a fixed caller.
func serveAs(t *testing.T, s *Store, c server.Caller) *httptest.Server {
	mux := http.NewServeMux()
	for _, r := range NewRoutes(s, nil, nil).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mux.ServeHTTP(w, req.WithContext(server.WithCaller(obs.WithTrace(req.Context(), reqTrace), c)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

var daemonCaller = server.Caller{DeviceID: "d1", Kind: string(wire.DeviceDaemon), Machine: "mba"}

func TestAppendUsageDropsRepeat(t *testing.T) {
	s, ctx := open(t), context.Background()
	rows, err := s.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0), urow("claude:m1", t0)})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	rows, err = s.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0)})
	if err != nil || len(rows) != 0 {
		t.Fatalf("a repeat is new: %+v %v", rows, err)
	}
	page, _ := s.UsageTail(ctx, 0, 0)
	if len(page.Rows) != 1 || page.Rows[0].Tokens != urow("", t0).Tokens || page.More {
		t.Fatalf("%+v", page)
	}
}

func TestAppendUsageQueuesOnMember(t *testing.T) {
	s, ctx := open(t), context.Background()
	queue := true
	s.QueueWhen(func() bool { return queue })
	s.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0)})
	if n, _ := s.PendingUsage(ctx); n != 1 {
		t.Fatalf("pending %d", n)
	}
	queue = false
	s.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m2", t0)})
	if n, _ := s.PendingUsage(ctx); n != 1 {
		t.Fatalf("pending %d", n)
	}
}

func TestUsageSumRuntime(t *testing.T) {
	s, ctx := open(t), context.Background()
	a, b, c := urow("claude:m1", t0), urow("claude:m2", t0), urow("claude:m3", t0)
	a.Runtime, b.Runtime = "orca", "oversire"
	if _, err := s.AppendUsage(ctx, []wire.TokenUsage{a, b, c}); err != nil {
		t.Fatal(err)
	}
	sum, n, err := s.UsageSum(ctx, UsageSumFilter{Session: "s1", Runtime: "orca"})
	if err != nil || n != 1 || sum != a.Tokens {
		t.Fatalf("orca: %+v %d %v", sum, n, err)
	}
	if _, n, err = s.UsageSum(ctx, UsageSumFilter{Session: "s1", Subagent: "*", Runtime: "oversire"}); err != nil || n != 1 {
		t.Fatalf("oversire: %d %v", n, err)
	}
	if _, n, err = s.UsageSum(ctx, UsageSumFilter{Session: "s1"}); err != nil || n != 3 {
		t.Fatalf("all: %d %v", n, err)
	}
}

func TestAppendUsageFillsParentAndProject(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	r := urow("claude:m1", t0)
	r.Item = "oversire-859"
	rows, err := s.AppendUsage(ctx, []wire.TokenUsage{r})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	if g := rows[0]; g.Item != "OVERSIRE-859" || g.ParentItem != "OVERSIRE-844" || g.Project != "oversire" {
		t.Fatalf("%+v", g)
	}
	page, _ := s.UsageTail(context.Background(), 0, 0)
	if g := page.Rows[0]; g.Item != "OVERSIRE-859" || g.ParentItem != "OVERSIRE-844" || g.Project != "oversire" {
		t.Fatalf("stored %+v", g)
	}
	// A row with no item keeps its repo and an empty project.
	o := urow("claude:m2", t0)
	o.Repo = "cli"
	rows, _ = s.AppendUsage(ctx, []wire.TokenUsage{o})
	if rows[0].Project != "" || rows[0].Repo != "cli" {
		t.Fatalf("%+v", rows[0])
	}
}

func TestNormalizeUsageRefuses(t *testing.T) {
	bad := map[string]func(*wire.TokenUsage){
		"id":       func(r *wire.TokenUsage) { r.ID = "nocolon" },
		"harness":  func(r *wire.TokenUsage) { r.Harness = "" },
		"negative": func(r *wire.TokenUsage) { r.Tokens.CacheRead = -1 },
		"no at":    func(r *wire.TokenUsage) { r.At = time.Time{} },
	}
	for name, f := range bad {
		r := urow("claude:m1", t0)
		f(&r)
		if _, err := NormalizeUsage(r); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	r := urow("claude:m1", t0)
	r.Phase, r.SubagentTask = "", strings.Repeat("é", 300)
	g, err := NormalizeUsage(r)
	if err != nil || g.Phase != wire.UsageOther || len([]rune(g.SubagentTask)) != 200 {
		t.Fatalf("%+v %v", g, err)
	}
}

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
	member.AppendUsage(ctx, rows)
	n, err := o.Flush(ctx)
	if n != 4 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if p, _ := member.PendingUsage(ctx); p != 0 {
		t.Fatalf("pending %d", p)
	}
	page, _ := homeStore.UsageTail(ctx, 0, 0)
	if len(page.Rows) != 3 || page.Rows[0].ID != "claude:m0" || page.Rows[2].ID != "claude:m2" {
		t.Fatalf("%+v", page)
	}
	if ev, _ := homeStore.Tail(ctx, 0, 0); len(ev.Events) != 1 {
		t.Fatalf("events %+v", ev)
	}
	if n, _ := homeStore.PendingUsage(ctx); n != 0 {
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
	member.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0), urow("claude:m2", t0)})
	if _, err := o.Flush(ctx); err == nil {
		t.Fatal("no error on a 500")
	}
	if n, _ := member.PendingUsage(ctx); n != 2 {
		t.Fatalf("pending %d", n)
	}
	h.base, fail = good.URL, false
	if n, err := o.Flush(ctx); n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := member.PendingUsage(ctx); n != 0 {
		t.Fatalf("pending %d", n)
	}
}

func TestUsageRowsRouteRefusesApp(t *testing.T) {
	body, _ := json.Marshal(wire.TokenUsageAppend{Rows: []wire.TokenUsage{urow("claude:m1", t0)}})
	for name, c := range map[string]server.Caller{
		"loopback": {Loopback: true},
		"app":      {DeviceID: "a1", Kind: string(wire.DeviceApp)},
		"none":     {},
	} {
		srv := serveAs(t, open(t), c)
		resp, err := http.Post(srv.URL+"/v1/usage/rows", "application/json", strings.NewReader(string(body)))
		if err != nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %v %v", name, resp, err)
		}
	}
	s := open(t)
	srv := serveAs(t, s, daemonCaller)
	resp, err := http.Post(srv.URL+"/v1/usage/rows", "application/json", strings.NewReader(string(body)))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("daemon: %v %v", resp, err)
	}
	var res wire.TokenUsageAppendResult
	json.NewDecoder(resp.Body).Decode(&res)
	if res.Accepted != 1 || res.Head != 1 {
		t.Fatalf("%+v", res)
	}
	if resp, _ := http.Post(srv.URL+"/v1/usage/rows", "application/json", strings.NewReader(`{"rows":[{"id":"bad"}]}`)); resp.StatusCode != 400 {
		t.Fatalf("bad row %d", resp.StatusCode)
	}
	over := wire.TokenUsageAppend{Rows: make([]wire.TokenUsage, wire.MaxUsageAppend+1)}
	b, _ := json.Marshal(over)
	if resp, _ := http.Post(srv.URL+"/v1/usage/rows", "application/json", strings.NewReader(string(b))); resp.StatusCode != 413 {
		t.Fatalf("too many %d", resp.StatusCode)
	}
}

func TestTakeHomeCopiesUsage(t *testing.T) {
	ctx := context.Background()
	old, next := open(t), open(t)
	var rows []wire.TokenUsage
	for i := range 1200 {
		rows = append(rows, urow(fmt.Sprintf("claude:m%d", i), t0.Add(time.Duration(i)*time.Second)))
	}
	old.AppendUsage(ctx, rows)
	srv := serveAs(t, old, daemonCaller)
	next.QueueWhen(func() bool { return true })
	n, offline, err := NewRoutes(next, nil, nil).TakeHome(ctx, srv.URL, "")
	if err != nil || offline || n != 1200 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	page, _ := next.UsageTail(ctx, 0, MaxLimit)
	if len(page.Rows) != 1000 || !page.More {
		t.Fatalf("%d %v", len(page.Rows), page.More)
	}
	if p, _ := next.PendingUsage(ctx); p != 0 {
		t.Fatalf("the copy went to the outbox: %d", p)
	}
	if n, _, _ := next.UsageSum(ctx, UsageSumFilter{Session: "s1"}); n.Input != 12000 {
		t.Fatalf("%+v", n)
	}
}

func TestTakeHomeUsageOldHomeHasNoRoute(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	n, offline, err := NewRoutes(open(t), nil, nil).TakeHome(context.Background(), srv.URL, "")
	if n != 0 || offline || err != nil {
		t.Fatalf("%d %v %v", n, offline, err)
	}
}

func TestPruneClearsSubagentTask(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := t0.Add(100 * 24 * time.Hour)
	old, fresh := urow("claude:old", now.Add(-91*24*time.Hour)), urow("claude:new", now.Add(-time.Hour))
	old.SubagentTask, fresh.SubagentTask = "find the bug", "find the bug"
	s.AppendUsage(ctx, []wire.TokenUsage{old, fresh})
	if _, err := s.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	page, _ := s.UsageTail(ctx, 0, 0)
	if g := page.Rows[0]; g.SubagentTask != "" || g.Tokens != old.Tokens {
		t.Fatalf("%+v", g)
	}
	if g := page.Rows[1]; g.SubagentTask != "find the bug" {
		t.Fatalf("%+v", g)
	}
}

func TestSetLinksMovesUsageParent(t *testing.T) {
	s, ctx := open(t), context.Background()
	r := urow("claude:m1", t0)
	r.Item = "OVERSIRE-859"
	s.AppendUsage(ctx, []wire.TokenUsage{r})
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	page, _ := s.UsageTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "OVERSIRE-844" {
		t.Fatalf("%+v", page.Rows[0])
	}
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-859"}})
	page, _ = s.UsageTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "" {
		t.Fatalf("%+v", page.Rows[0])
	}
}

func TestUsageSumWindow(t *testing.T) {
	s, ctx := open(t), context.Background()
	sub := urow("claude:s1", t0.Add(time.Minute))
	sub.Subagent = "agent-1"
	other := urow("claude:o1", t0.Add(time.Minute))
	other.Session = "s2"
	s.AppendUsage(ctx, []wire.TokenUsage{urow("claude:a", t0), urow("claude:b", t0.Add(time.Minute)), urow("claude:c", t0.Add(time.Hour)), sub, other})
	f := UsageSumFilter{Session: "s1", Since: t0.Add(time.Second), Until: t0.Add(time.Hour)}
	got, n, err := s.UsageSum(ctx, f)
	if err != nil || n != 1 || got.Input != 10 || got.CacheRead != 100 {
		t.Fatalf("main %+v %d %v", got, n, err)
	}
	f.Subagent = "*"
	if got, n, _ = s.UsageSum(ctx, f); n != 2 || got.Output != 10 {
		t.Fatalf("all %+v %d", got, n)
	}
	f.Subagent = "agent-1"
	if _, n, _ = s.UsageSum(ctx, f); n != 1 {
		t.Fatalf("one subagent %d", n)
	}
	if _, n, _ = s.UsageSum(ctx, UsageSumFilter{Session: "s1"}); n != 3 {
		t.Fatalf("no window %d", n)
	}
	if _, _, err = s.UsageSum(ctx, UsageSumFilter{}); err == nil {
		t.Fatal("no session")
	}
}

func TestUsageModel(t *testing.T) {
	s, ctx := open(t), context.Background()
	a, b := urow("claude:m1", t0), urow("claude:m2", t0.Add(time.Second))
	b.Model, b.Subagent = "claude-haiku-5", "a1"
	if _, err := s.AppendUsage(ctx, []wire.TokenUsage{a, b}); err != nil {
		t.Fatal(err)
	}
	if m, err := s.UsageModel(ctx, UsageSumFilter{Session: "s1", Subagent: "a1"}); err != nil || m != "claude-haiku-5" {
		t.Fatalf("subagent model %q, %v", m, err)
	}
	if m, _ := s.UsageModel(ctx, UsageSumFilter{Session: "s1"}); m != "claude-opus-5-5" {
		t.Fatalf("main model %q", m)
	}
	if m, _ := s.UsageModel(ctx, UsageSumFilter{Session: "none", Subagent: "*"}); m != "" {
		t.Fatalf("no row gives %q", m)
	}
}

func TestAppendUsageKeepsTheTie(t *testing.T) {
	s, ctx := open(t), context.Background()
	u := urow("claude:m1", t0)
	u.Item, u.Tie = "OVERSIRE-859", wire.TieTask
	if _, err := s.AppendUsage(ctx, []wire.TokenUsage{u}); err != nil {
		t.Fatal(err)
	}
	page, err := s.UsageTail(ctx, 0, 0)
	if err != nil || len(page.Rows) != 1 || page.Rows[0].Tie != wire.TieTask {
		t.Fatalf("%+v %v", page, err)
	}
}
