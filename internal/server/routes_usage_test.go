package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage"
)

var rowT0 = time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)

// qrow makes a usage row with the tokens in and out.
func qrow(id string, at time.Time, in, out int64, f func(*usage.TokenUsage)) usage.TokenUsage {
	r := usage.TokenUsage{ID: "claude:" + id, At: at, Machine: "mbp", Harness: "claude", Model: "claude-sonnet-5-5", Session: "s1",
		Phase: usage.UsageWork, Tokens: usage.TokenCounts{Input: in, Output: out}}
	if f != nil {
		f(&r)
	}
	return r
}

func seed(t *testing.T, s *usage.Store, rows ...usage.TokenUsage) {
	t.Helper()
	if _, err := s.AppendUsage(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

func addSpans(t *testing.T, s *usage.Store, rows ...usage.AgentSpan) {
	t.Helper()
	if _, err := s.AppendSpans(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

// tspan is a span of the lane (session, subagent) of the main test item.
func tspan(id string, kind usage.SpanKind, from, to time.Duration, session, subagent, item string) usage.AgentSpan {
	return usage.AgentSpan{ID: id, Start: rowT0.Add(from), End: rowT0.Add(to), Machine: "mini", Harness: "claude", Session: session,
		Subagent: subagent, Kind: kind, Source: usage.SpanTranscript, Item: item, Phase: usage.UsageWork}
}

// untiedSpan is a span of session s1 with no item.
func untiedSpan(id string, from, to time.Duration) usage.AgentSpan {
	r := srow(id, from, to)
	r.Item = ""
	return r
}

// openRows makes a usage store on new files.
func openRows(t *testing.T) *usage.Store {
	t.Helper()
	s, _ := openLog(t, func() time.Time { return rowT0.Add(time.Hour) })
	return s
}

// openTicking is openRows with a clock that moves 1 ms on each read, so that each tie row has its own id.
func openTicking(t *testing.T) (*usage.Store, *event.Log) {
	t.Helper()
	var mu sync.Mutex
	now := rowT0.Add(time.Hour)
	return openLog(t, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Millisecond)
		return now
	})
}

func openLog(t *testing.T, clock func() time.Time) (*usage.Store, *event.Log) {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	file := func(name string) *store.DB {
		db, err := store.Open(ctx, filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	core := file("core.db")
	log, err := event.New(ctx, core)
	if err != nil {
		t.Fatal(err)
	}
	s, err := usage.NewStore(ctx, core, file("telemetry.db"), log, clock)
	if err != nil {
		t.Fatal(err)
	}
	return s, log
}

func urow(id string, at time.Time) usage.TokenUsage {
	return usage.TokenUsage{ID: id, At: at, Machine: "mbp", Harness: "claude", Model: "claude-opus-5-5", Session: "s1",
		Phase: usage.UsageWork, Tokens: usage.TokenCounts{Input: 10, Output: 5}}
}

func srow(id string, from, to time.Duration) usage.AgentSpan {
	return usage.AgentSpan{ID: id, Start: rowT0.Add(from), End: rowT0.Add(to), Machine: "mbp", Harness: "claude", Session: "s1",
		Kind: usage.SpanMachine, Sub: "test", Name: "go test", Source: usage.SpanTranscript, Turn: 2, Item: "OVERSIRE-859"}
}

func spanIDs(spans []usage.AgentSpan) string {
	ids := make([]string, len(spans))
	for i, s := range spans {
		ids[i] = s.ID
	}
	return strings.Join(ids, ",")
}

// usageMux serves the usage routes of s for the group h.
func usageMux(rt *server.UsageRoutes, h server.RowHomes) *http.ServeMux {
	mux := http.NewServeMux()
	for _, r := range rt.Routes(server.NewRowForward(h, http.DefaultClient)) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	return mux
}

func rowRoutes(s *usage.Store) *server.UsageRoutes {
	return server.NewUsageRoutes(s, nil, nil, "mbp", "fritz")
}

// serveAs serves the routes on home with a fixed caller.
func serveAs(t *testing.T, s *usage.Store, c server.Caller) *httptest.Server {
	mux := usageMux(rowRoutes(s), fakeHome{self: true})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), c)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

var daemonCaller = server.Caller{DeviceID: "d1", Kind: string(fleet.DeviceDaemon), Machine: "mba"}

type fakeHome struct {
	base, token string
	self        bool
}

func (f fakeHome) HomeEndpoint() (string, string, bool) { return f.base, f.token, f.self }

func (f fakeHome) Info() (string, string) { return "g1", "mba" }

func (f fakeHome) Self() fleet.GroupMember { return fleet.GroupMember{Machine: "mini"} }

func usageServer(t *testing.T, s *usage.Store, h server.RowHomes, header string) *httptest.Server {
	mux := usageMux(rowRoutes(s), h)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if header != "" {
			req.Header.Set(server.ForwardedHeader, header)
		}
		mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func getUsage(t *testing.T, base, query string) (int, usage.TokenUsagePage) {
	t.Helper()
	resp, err := http.Get(base + "/v1/usage?" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var p usage.TokenUsagePage
	_ = json.NewDecoder(resp.Body).Decode(&p)
	return resp.StatusCode, p
}

type fakeCoster struct {
	calls  int
	cells  []usage.UsageCell
	groups int
}

func (f *fakeCoster) Cost(_ context.Context, cells []usage.UsageCell, groups int) (usage.UsageCost, []usage.UsageCost, error) {
	f.calls++
	f.cells, f.groups = cells, groups
	by := make([]usage.UsageCost, groups)
	for i := range by {
		by[i].USD = float64(i + 1)
	}
	return usage.UsageCost{USD: 100}, by, nil
}

func (f *fakeCoster) ListCost(ctx context.Context, cells []usage.UsageCell, groups int) (usage.UsageCost, []usage.UsageCost, error) {
	return f.Cost(ctx, cells, groups)
}

func TestUsageRowsRouteRefusesApp(t *testing.T) {
	body, _ := json.Marshal(usage.TokenUsageAppend{Rows: []usage.TokenUsage{urow("claude:m1", rowT0)}})
	for name, c := range map[string]server.Caller{
		"loopback": {Loopback: true},
		"app":      {DeviceID: "a1", Kind: string(fleet.DeviceApp)},
		"none":     {},
	} {
		srv := serveAs(t, openRows(t), c)
		resp, err := http.Post(srv.URL+"/v1/usage/rows", "application/json", strings.NewReader(string(body)))
		if err != nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %v %v", name, resp, err)
		}
	}
	s := openRows(t)
	srv := serveAs(t, s, daemonCaller)
	resp, err := http.Post(srv.URL+"/v1/usage/rows", "application/json", strings.NewReader(string(body)))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("daemon: %v %v", resp, err)
	}
	var res usage.TokenUsageAppendResult
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if res.Accepted != 1 || res.Head != 1 {
		t.Fatalf("%+v", res)
	}
	if resp, _ := http.Post(srv.URL+"/v1/usage/rows", "application/json", strings.NewReader(`{"rows":[{"id":"bad"}]}`)); resp.StatusCode != 400 {
		t.Fatalf("bad row %d", resp.StatusCode)
	}
	over := usage.TokenUsageAppend{Rows: make([]usage.TokenUsage, usage.MaxUsageAppend+1)}
	b, _ := json.Marshal(over)
	if resp, _ := http.Post(srv.URL+"/v1/usage/rows", "application/json", strings.NewReader(string(b))); resp.StatusCode != 413 {
		t.Fatalf("too many %d", resp.StatusCode)
	}
}

func TestSpanRowsRouteRefusesApp(t *testing.T) {
	body, _ := json.Marshal(usage.AgentSpanAppend{Rows: []usage.AgentSpan{srow("claude:t1", 0, time.Second)}})
	for name, c := range map[string]server.Caller{
		"loopback": {Loopback: true},
		"app":      {DeviceID: "a1", Kind: string(fleet.DeviceApp)},
		"none":     {},
	} {
		srv := serveAs(t, openRows(t), c)
		resp, err := http.Post(srv.URL+"/v1/spans/rows", "application/json", strings.NewReader(string(body)))
		if err != nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %v %v", name, resp, err)
		}
	}
	srv := serveAs(t, openRows(t), daemonCaller)
	resp, err := http.Post(srv.URL+"/v1/spans/rows", "application/json", strings.NewReader(string(body)))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("daemon: %v %v", resp, err)
	}
	var res usage.AgentSpanAppendResult
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if res.Accepted != 1 || res.Head != 1 {
		t.Fatalf("%+v", res)
	}
	if resp, _ := http.Post(srv.URL+"/v1/spans/rows", "application/json", strings.NewReader(`{"rows":[{"id":"bad"}]}`)); resp.StatusCode != 400 {
		t.Fatalf("bad row %d", resp.StatusCode)
	}
	over := usage.AgentSpanAppend{Rows: make([]usage.AgentSpan, usage.MaxSpanAppend+1)}
	b, _ := json.Marshal(over)
	if resp, _ := http.Post(srv.URL+"/v1/spans/rows", "application/json", strings.NewReader(string(b))); resp.StatusCode != 413 {
		t.Fatalf("too many %d", resp.StatusCode)
	}
	resp, err = http.Get(srv.URL + "/v1/spans/rows?after=0")
	var page usage.AgentSpanRowsPage
	if err != nil || json.NewDecoder(resp.Body).Decode(&page) != nil || spanIDs(page.Rows) != "claude:t1" {
		t.Fatalf("rows %+v %v", page, err)
	}
}

func TestUsageRouteForwardsToHome(t *testing.T) {
	homeStore, member := openRows(t), openRows(t)
	seed(t, homeStore, qrow("h", rowT0, 7, 0, nil))
	seed(t, member, qrow("m", rowT0, 1, 0, nil))
	var gotAuth, gotFwd, gotQuery string
	homeMux := usageMux(rowRoutes(homeStore), fakeHome{self: true})
	homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotAuth, gotFwd, gotQuery = req.Header.Get("Authorization"), req.Header.Get(server.ForwardedHeader), req.URL.RawQuery
		homeMux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
	}))
	defer homeSrv.Close()

	srv := usageServer(t, member, fakeHome{base: homeSrv.URL, token: "tok"}, "")
	code, p := getUsage(t, srv.URL, "by=phase&since=2026-01-01&until=2027-01-01")
	if code != 200 || p.Total.Tokens.Input != 7 || gotAuth != "Bearer tok" || gotFwd == "" || gotQuery != "by=phase&since=2026-01-01&until=2027-01-01" {
		t.Fatalf("%d %+v %q %q %q", code, p, gotAuth, gotFwd, gotQuery)
	}

	homeSrv.Close()
	if code, _ := getUsage(t, srv.URL, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("offline gave %d", code)
	}

	var refused map[string]string
	lost := usageServer(t, member, fakeHome{base: "http://home.invalid", token: "t"}, "")
	if code := getJSON(t, lost.URL+"/v1/usage", &refused); code != http.StatusBadGateway || refused["error"] != "This machine cannot reach mba (home)." {
		t.Fatalf("no route gave %d %v", code, refused)
	}

	// A forwarded request that reaches a member is a loop.
	if code, _ := getUsage(t, usageServer(t, member, fakeHome{base: "http://x", token: "t"}, "1").URL, ""); code != http.StatusConflict {
		t.Fatalf("loop gave %d", code)
	}

	// No group, or a cloud home: answer from the own rows.
	code, p = getUsage(t, usageServer(t, member, fakeHome{self: true}, "").URL, "since=2026-01-01&until=2027-01-01")
	if code != 200 || p.Total.Tokens.Input != 1 {
		t.Fatalf("local %d %+v", code, p)
	}
	if code, _ := getUsage(t, usageServer(t, member, fakeHome{self: true}, "").URL, "by=a,b,c"); code != http.StatusBadRequest {
		t.Fatalf("bad query gave %d", code)
	}
}

func TestUsageRouteCost(t *testing.T) {
	s := openRows(t)
	seed(t, s, qrow("a", rowT0, 7, 0, nil))
	fc := &fakeCoster{}
	mux := usageMux(server.NewUsageRoutes(s, nil, fc, "mbp", "fritz"), fakeHome{self: true})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	q := "since=2026-01-01&until=2027-01-01"
	if _, p := getUsage(t, srv.URL, q); p.Total.Cost != nil || fc.calls != 0 {
		t.Fatalf("no cost param: %+v %d", p.Total.Cost, fc.calls)
	}
	if _, p := getUsage(t, srv.URL, q+"&cost=1"); p.Total.Cost == nil || p.Total.Cost.USD != 100 || fc.calls != 1 {
		t.Fatalf("cost=1: %+v %d", p.Total.Cost, fc.calls)
	}
}

func TestTieRouteForwardsToHome(t *testing.T) {
	homeStore, homeLog := openTicking(t)
	member := openRows(t)
	addSpans(t, homeStore, untiedSpan("claude:a", 0, time.Minute))
	var gotBody, gotAgent, gotVia, gotType string
	homeMux := usageMux(server.NewUsageRoutes(homeStore, nil, nil, "mba", "fritz"), fakeHome{self: true})
	homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			b, _ := io.ReadAll(req.Body)
			gotBody, gotAgent, gotVia, gotType = string(b), req.Header.Get(app.AgentHeader), req.Header.Get(server.ViaHeader),
				req.Header.Get("Content-Type")
			req.Body = io.NopCloser(bytes.NewReader(b))
		}
		caller := server.Caller{DeviceID: "d1", Kind: string(fleet.DeviceDaemon), Machine: "mini"}
		homeMux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), caller)))
	}))
	defer homeSrv.Close()
	memberServer := func(h server.RowHomes, fwd string) *httptest.Server {
		mux := usageMux(server.NewUsageRoutes(member, nil, nil, "mini", "fritz"), h)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if fwd != "" {
				req.Header.Set(server.ForwardedHeader, fwd)
			}
			mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	srv := memberServer(fakeHome{base: homeSrv.URL, token: "tok"}, "")
	body := `{"item":"OVERSIRE-900","session":"s1"}`
	post := func(base string) (int, usage.AgentSpanTieResult) {
		req, _ := http.NewRequest(http.MethodPost, base+"/v1/spans/ties", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(app.AgentHeader, "claude/s2")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var res usage.AgentSpanTieResult
		_ = json.NewDecoder(resp.Body).Decode(&res)
		return resp.StatusCode, res
	}
	code, res := post(srv.URL)
	if code != 200 || res.Spans != 1 || gotBody != body || gotAgent != "claude/s2" || gotVia != "cli@mini" || gotType != "application/json" {
		t.Fatalf("%d %+v %q %q %q %q", code, res, gotBody, gotAgent, gotVia, gotType)
	}
	page, err := homeLog.Page(context.Background(), event.Query{WithItem: true, Kinds: []string{"item.time_tied"}})
	if err != nil || len(page.Rows) != 1 || page.Rows[0].Actor.Name != "claude/s2" || page.Rows[0].Actor.Via != "cli@mini" ||
		page.Rows[0].Machine != "mini" {
		t.Fatalf("%+v %v", page.Rows, err)
	}
	var untied usage.AgentUntiedPage
	if code := getJSON(t, srv.URL+"/v1/spans/untied", &untied); code != 200 || len(untied.Sessions) != 0 {
		t.Fatalf("untied %d %+v", code, untied)
	}

	loop := memberServer(fakeHome{base: "http://x", token: "t"}, "1")
	if code, _ := post(loop.URL); code != http.StatusConflict {
		t.Fatalf("loop gave %d", code)
	}

	local := memberServer(fakeHome{self: true}, "")
	if code, _ := post(local.URL); code != http.StatusNotFound {
		t.Fatalf("no session gave %d", code)
	}
	if code := getJSON(t, local.URL+"/v1/spans/untied?days=0", nil); code != http.StatusBadRequest {
		t.Fatalf("bad query gave %d", code)
	}
}
