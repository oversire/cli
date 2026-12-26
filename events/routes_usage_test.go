package events

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// qrow makes a usage row with the tokens in and out.
func qrow(id string, at time.Time, in, out int64, f func(*wire.TokenUsage)) wire.TokenUsage {
	r := wire.TokenUsage{ID: "claude:" + id, At: at, Machine: "mbp", Harness: "claude", Model: "claude-sonnet-5-5", Session: "s1",
		Phase: wire.UsageWork, Tokens: wire.TokenCounts{Input: in, Output: out}}
	if f != nil {
		f(&r)
	}
	return r
}

func seed(t *testing.T, s *Store, rows ...wire.TokenUsage) {
	t.Helper()
	if _, err := s.Usage().AppendUsage(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

func addSpans(t *testing.T, s *Store, rows ...wire.AgentSpan) {
	t.Helper()
	if _, err := s.Usage().AppendSpans(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

// tspan is a span of the lane (session, subagent) of the main test item.
func tspan(id string, kind wire.SpanKind, from, to time.Duration, session, subagent, item string) wire.AgentSpan {
	return wire.AgentSpan{ID: id, Start: t0.Add(from), End: t0.Add(to), Machine: "mini", Harness: "claude", Session: session,
		Subagent: subagent, Kind: kind, Source: wire.SpanTranscript, Item: item, Phase: wire.UsageWork}
}

// untiedSpan is a span of session s1 with no item.
func untiedSpan(id string, from, to time.Duration) wire.AgentSpan {
	r := srow(id, from, to)
	r.Item = ""
	return r
}

// openTicking is open with a clock that moves 1 ms on each read, so that each tie row has its own id.
func openTicking(t *testing.T) *Store {
	t.Helper()
	var mu sync.Mutex
	now := t0.Add(time.Hour)
	return openClock(t, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Millisecond)
		return now
	})
}

type fakeHome struct {
	base, token string
	self        bool
}

func (f fakeHome) HomeEndpoint() (string, string, bool) { return f.base, f.token, f.self }

func (f fakeHome) Info() (string, string) { return "g1", "mba" }

func usageServer(t *testing.T, s *Store, h UsageHome, header string) *httptest.Server {
	mux := http.NewServeMux()
	for _, r := range NewRoutes(s, nil).WithHome(h).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if header != "" {
			req.Header.Set(usageForwardedHeader, header)
		}
		mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func getUsage(t *testing.T, base, query string) (int, wire.TokenUsagePage) {
	t.Helper()
	resp, err := http.Get(base + "/v1/usage?" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var p wire.TokenUsagePage
	_ = json.NewDecoder(resp.Body).Decode(&p)
	return resp.StatusCode, p
}

type fakeCoster struct {
	calls  int
	cells  []usage.UsageCell
	groups int
}

func (f *fakeCoster) Cost(_ context.Context, cells []usage.UsageCell, groups int) (wire.UsageCost, []wire.UsageCost, error) {
	f.calls++
	f.cells, f.groups = cells, groups
	by := make([]wire.UsageCost, groups)
	for i := range by {
		by[i].USD = float64(i + 1)
	}
	return wire.UsageCost{USD: 100}, by, nil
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

func TestUsageRouteForwardsToHome(t *testing.T) {
	homeStore, member := open(t), open(t)
	seed(t, homeStore, qrow("h", t0, 7, 0, nil))
	seed(t, member, qrow("m", t0, 1, 0, nil))
	var gotAuth, gotFwd, gotQuery string
	homeMux := http.NewServeMux()
	for _, r := range NewRoutes(homeStore, nil).WithHome(fakeHome{self: true}).Routes() {
		homeMux.HandleFunc(r.Pattern, r.Handle)
	}
	homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotAuth, gotFwd, gotQuery = req.Header.Get("Authorization"), req.Header.Get(usageForwardedHeader), req.URL.RawQuery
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
	s := open(t)
	seed(t, s, qrow("a", t0, 7, 0, nil))
	mux := http.NewServeMux()
	fc := &fakeCoster{}
	for _, r := range NewRoutes(s, nil).WithHome(fakeHome{self: true}).WithCoster(fc).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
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
	homeStore, member := openTicking(t), open(t)
	addSpans(t, homeStore, untiedSpan("claude:a", 0, time.Minute))
	var gotBody, gotAgent, gotVia, gotType string
	homeMux := http.NewServeMux()
	for _, r := range NewRoutes(homeStore, nil).WithHome(fakeHome{self: true}).WithMachine("mba", "fritz").Routes() {
		homeMux.HandleFunc(r.Pattern, r.Handle)
	}
	homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			b, _ := io.ReadAll(req.Body)
			gotBody, gotAgent, gotVia, gotType = string(b), req.Header.Get(server.AgentHeader), req.Header.Get(server.ViaHeader),
				req.Header.Get("Content-Type")
			req.Body = io.NopCloser(bytes.NewReader(b))
		}
		caller := server.Caller{DeviceID: "d1", Kind: string(wire.DeviceDaemon), Machine: "mini"}
		homeMux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), caller)))
	}))
	defer homeSrv.Close()
	memberServer := func(h UsageHome, fwd string) *httptest.Server {
		mux := http.NewServeMux()
		for _, r := range NewRoutes(member, nil).WithHome(h).WithMachine("mini", "fritz").Routes() {
			mux.HandleFunc(r.Pattern, r.Handle)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if fwd != "" {
				req.Header.Set(usageForwardedHeader, fwd)
			}
			mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	srv := memberServer(fakeHome{base: homeSrv.URL, token: "tok"}, "")
	body := `{"item":"OVERSIRE-900","session":"s1"}`
	post := func(base string) (int, wire.AgentSpanTieResult) {
		req, _ := http.NewRequest(http.MethodPost, base+"/v1/spans/ties", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(server.AgentHeader, "claude/s2")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var res wire.AgentSpanTieResult
		json.NewDecoder(resp.Body).Decode(&res)
		return resp.StatusCode, res
	}
	code, res := post(srv.URL)
	if code != 200 || res.Spans != 1 || gotBody != body || gotAgent != "claude/s2" || gotVia != "cli@mini" || gotType != "application/json" {
		t.Fatalf("%d %+v %q %q %q %q", code, res, gotBody, gotAgent, gotVia, gotType)
	}
	page, _ := homeStore.QueryAll(context.Background(), wire.EventQuery{Kinds: []string{"item.time_tied"}})
	if len(page.Events) != 1 || page.Events[0].Actor != "claude/s2" || page.Events[0].Via != "cli@mini" || page.Events[0].Machine != "mini" {
		t.Fatalf("%+v", page.Events)
	}
	var untied wire.AgentUntiedPage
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
