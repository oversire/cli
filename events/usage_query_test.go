package events

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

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
	if _, err := s.AppendUsage(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

func usageOf(t *testing.T, s *Store, q wire.UsageQuery) wire.TokenUsagePage {
	t.Helper()
	p, err := s.Usage(context.Background(), q, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func groupTotals(p wire.TokenUsagePage, dim string) map[string]int64 {
	m := map[string]int64{}
	for _, g := range p.Groups {
		m[g.Key[dim]] = g.Tokens.Total()
	}
	return m
}

func TestUsageQueryTotalOnly(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 10, 5, nil), qrow("b", t0, 1, 2, nil))
	p := usageOf(t, s, wire.UsageQuery{})
	if len(p.Groups) != 0 || p.Total.Tokens.Total() != 18 || p.Total.Messages != 2 {
		t.Fatalf("%+v", p)
	}
}

func TestUsageQueryByPhase(t *testing.T) {
	s := open(t)
	phase := func(ph wire.UsagePhase) func(*wire.TokenUsage) { return func(r *wire.TokenUsage) { r.Phase = ph } }
	seed(t, s, qrow("a", t0, 10, 0, phase(wire.UsagePlan)), qrow("b", t0, 100, 0, phase(wire.UsageWork)),
		qrow("c", t0, 50, 0, phase(wire.UsageReview)), qrow("d", t0, 5, 0, phase(wire.UsageWork)))
	p := usageOf(t, s, wire.UsageQuery{By: []string{"phase"}})
	if len(p.Groups) != 3 || p.Groups[0].Key["phase"] != "work" || p.Groups[0].Tokens.Input != 105 || p.Groups[0].Messages != 2 ||
		p.Groups[1].Key["phase"] != "review" || p.Groups[2].Key["phase"] != "plan" {
		t.Fatalf("%+v", p.Groups)
	}
	if len(p.Groups[0].Models) != 1 || p.Groups[0].Models[0] != "claude-sonnet-5-5" {
		t.Fatalf("%+v", p.Groups[0])
	}
}

func TestUsageQueryTwoDims(t *testing.T) {
	s := open(t)
	f := func(item string, ph wire.UsagePhase) func(*wire.TokenUsage) {
		return func(r *wire.TokenUsage) { r.Item, r.Phase = item, ph }
	}
	seed(t, s, qrow("a", t0, 1, 0, f("OVERSIRE-1", wire.UsagePlan)), qrow("b", t0, 2, 0, f("OVERSIRE-1", wire.UsageWork)),
		qrow("c", t0, 3, 0, f("OVERSIRE-2", wire.UsageWork)))
	p := usageOf(t, s, wire.UsageQuery{By: []string{"item", "phase"}})
	if len(p.Groups) != 3 || p.Groups[0].Key["item"] != "OVERSIRE-2" || p.Groups[0].Key["phase"] != "work" {
		t.Fatalf("%+v", p.Groups)
	}
}

func TestUsageQueryRefuses(t *testing.T) {
	s := open(t)
	now := t0.Add(time.Hour)
	for _, v := range []string{"by=agent,item,phase", "by=cost", "by=item,item", "since=yesterday-ish", "until=x", "tz=Mars/Base", "tree=1",
		"limit=0", "limit=1001", "limit=x", "scope=both", "day=2026-13-01", "tree=2&item=OVERSIRE-1"} {
		vals, _ := url.ParseQuery(v)
		q, err := ParseUsageQuery(vals, now, time.UTC)
		if err == nil {
			_, err = s.Usage(context.Background(), q, nil, nil)
		}
		if !errors.Is(err, ErrBadUsageQuery) {
			t.Errorf("%s: %v", v, err)
		}
	}
}

func TestUsageQueryDayInZone(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", time.Date(2026, 12, 13, 23, 30, 0, 0, time.UTC), 1, 0, nil), qrow("b", time.Date(2026, 12, 14, 0, 30, 0, 0, time.UTC), 2, 0, nil))
	days := func(tz string) map[string]int64 {
		return groupTotals(usageOf(t, s, wire.UsageQuery{By: []string{"day"}, TZ: tz}), "day")
	}
	if g := days("Europe/Berlin"); len(g) != 1 || g["2026-12-14"] != 3 {
		t.Fatalf("berlin %v", g)
	}
	if g := days("UTC"); len(g) != 2 || g["2026-12-13"] != 1 || g["2026-12-14"] != 2 {
		t.Fatalf("utc %v", g)
	}
	if g := days("Asia/Kolkata"); len(g) != 1 || g["2026-12-14"] != 3 {
		t.Fatalf("kolkata %v", g)
	}
	p := usageOf(t, s, wire.UsageQuery{By: []string{"day"}, TZ: "UTC"})
	if p.Groups[0].Key["day"] != "2026-12-13" {
		t.Fatalf("day order %+v", p.Groups)
	}
	one := usageOf(t, s, wire.UsageQuery{Day: "2026-12-13", TZ: "UTC"})
	if one.Total.Tokens.Total() != 1 {
		t.Fatalf("day filter %+v", one.Total)
	}
}

func TestUsageQueryEpic(t *testing.T) {
	s, ctx := open(t), context.Background()
	item := func(k string) func(*wire.TokenUsage) { return func(r *wire.TokenUsage) { r.Item = k } }
	add := draft("plane:a", "epic.item_added", "OVERSIRE-21")
	add.ParentItem = "OVERSIRE-20"
	add2 := draft("plane:b", "epic.item_added", "OVERSIRE-23")
	add2.ParentItem = "OVERSIRE-20"
	rem := draft("plane:c", "epic.item_removed", "OVERSIRE-23")
	rem.ParentItem = "OVERSIRE-20"
	rem.At = t0.Add(time.Minute)
	if _, err := s.Append(ctx, []wire.EventDraft{add, add2, rem}); err != nil {
		t.Fatal(err)
	}
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-22", Parent: "OVERSIRE-20"}})
	seed(t, s, qrow("a", t0, 1, 0, item("OVERSIRE-20")), qrow("b", t0, 2, 0, item("OVERSIRE-21")), qrow("c", t0, 4, 0, item("OVERSIRE-22")),
		qrow("d", t0, 8, 0, item("OVERSIRE-23")), qrow("e", t0, 16, 0, item("OVERSIRE-99")), qrow("f", t0, 32, 0, nil))
	p := usageOf(t, s, wire.UsageQuery{Epic: "OVERSIRE-20", By: []string{"item"}})
	g := groupTotals(p, "item")
	if len(g) != 3 || g["OVERSIRE-20"] != 1 || g["OVERSIRE-21"] != 2 || g["OVERSIRE-22"] != 4 {
		t.Fatalf("%v", g)
	}
	p = usageOf(t, s, wire.UsageQuery{By: []string{"epic"}})
	g = groupTotals(p, "epic")
	if g["OVERSIRE-20"] != 7 || g[""] != 8+16+32 {
		t.Fatalf("%v", g)
	}
}

func TestUsageQueryItemTree(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-2", Parent: "OVERSIRE-1"}})
	item := func(k string) func(*wire.TokenUsage) { return func(r *wire.TokenUsage) { r.Item = k } }
	seed(t, s, qrow("a", t0, 1, 0, item("OVERSIRE-1")), qrow("b", t0, 2, 0, item("OVERSIRE-2")), qrow("c", t0, 4, 0, item("OVERSIRE-3")))
	if p := usageOf(t, s, wire.UsageQuery{Item: "OVERSIRE-1"}); p.Total.Tokens.Total() != 1 {
		t.Fatalf("%+v", p.Total)
	}
	if p := usageOf(t, s, wire.UsageQuery{Item: "OVERSIRE-1", Tree: true}); p.Total.Tokens.Total() != 3 {
		t.Fatalf("%+v", p.Total)
	}
}

type fakeLinks map[string]string

func (f fakeLinks) Defined(o string) (string, bool) { d, ok := f[o]; return d, ok }

func TestUsageQueryAccount(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 1, 0, func(r *wire.TokenUsage) { r.Account, r.ObservedAccount = "claude:btd", "claude-x" }),
		qrow("b", t0, 2, 0, func(r *wire.TokenUsage) { r.ObservedAccount = "claude-y" }), qrow("c", t0, 4, 0, nil),
		qrow("d", t0, 8, 0, func(r *wire.TokenUsage) { r.ObservedAccount = "claude-z" }))
	p, err := s.Usage(context.Background(), wire.UsageQuery{By: []string{"account"}}, fakeLinks{"claude-z": "claude:linked"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := groupTotals(p, "account")
	if len(g) != 4 || g["claude:btd"] != 1 || g["claude-y"] != 2 || g["unknown"] != 4 || g["claude:linked"] != 8 {
		t.Fatalf("%v", g)
	}
	p, _ = s.Usage(context.Background(), wire.UsageQuery{Account: "unknown"}, nil, nil)
	if p.Total.Tokens.Total() != 4 {
		t.Fatalf("%+v", p.Total)
	}
	p, _ = s.Usage(context.Background(), wire.UsageQuery{Account: "claude:linked"}, fakeLinks{"claude-z": "claude:linked"}, nil)
	if p.Total.Tokens.Total() != 8 {
		t.Fatalf("%+v", p.Total)
	}
}

func TestUsageQueryNoAgentFilter(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 1, 0, nil), qrow("b", t0, 2, 0, func(r *wire.TokenUsage) { r.Agent = "claude-max" }))
	if p := usageOf(t, s, wire.UsageQuery{Agent: "-"}); p.Total.Tokens.Total() != 1 {
		t.Fatalf("%+v", p.Total)
	}
	if p := usageOf(t, s, wire.UsageQuery{Agent: "claude-max", By: []string{"agent"}}); p.Total.Tokens.Total() != 2 || p.Groups[0].Key["agent"] != "claude-max" {
		t.Fatalf("%+v", p)
	}
}

func TestUsageQuerySession(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 1, 0, nil), qrow("b", t0, 2, 0, func(r *wire.TokenUsage) {
		r.Subagent, r.SubagentType, r.SubagentTask, r.Phase = "ag1", "Explore", "find it", wire.UsageOther
	}))
	p := usageOf(t, s, wire.UsageQuery{By: []string{"session"}})
	if len(p.Groups) != 2 {
		t.Fatalf("%+v", p.Groups)
	}
	g := p.Groups[0]
	if g.Key["session"] != "s1" || g.Key["subagent"] != "ag1" || g.SubagentType != "Explore" || g.SubagentTask != "find it" || g.Phase != wire.UsageOther {
		t.Fatalf("%+v", g)
	}
	if m := p.Groups[1]; m.Key["subagent"] != "" || m.Phase != wire.UsageWork {
		t.Fatalf("%+v", m)
	}
}

func TestUsageQueryScope(t *testing.T) {
	s := open(t)
	sub := func(id string) func(*wire.TokenUsage) { return func(r *wire.TokenUsage) { r.Subagent = id } }
	seed(t, s, qrow("a", t0, 1, 0, nil), qrow("b", t0, 2, 0, sub("a1")), qrow("c", t0, 4, 0, sub("a2")), qrow("d", t0, 8, 0, sub("a2")))
	p := usageOf(t, s, wire.UsageQuery{By: []string{"scope"}})
	if len(p.Groups) != 2 {
		t.Fatalf("%+v", p.Groups)
	}
	if g := p.Groups[0]; g.Key["scope"] != "subagent" || g.Tokens.Input != 14 || g.Agents != 2 {
		t.Fatalf("%+v", g)
	}
	if g := p.Groups[1]; g.Key["scope"] != "main" || g.Tokens.Input != 1 || g.Agents != 1 {
		t.Fatalf("%+v", g)
	}
	if p := usageOf(t, s, wire.UsageQuery{Scope: "main"}); p.Total.Tokens.Input != 1 {
		t.Fatalf("%+v", p.Total)
	}
}

func TestUsageQueryNoProject(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 1, 0, func(r *wire.TokenUsage) { r.Repo = "/x/y" }), qrow("b", t0, 2, 0, func(r *wire.TokenUsage) { r.Item = "OVERSIRE-1" }))
	p := usageOf(t, s, wire.UsageQuery{By: []string{"project"}})
	g := groupTotals(p, "project")
	if len(g) != 2 || g[""] != 1 || g["oversire"] != 2 {
		t.Fatalf("%v", g)
	}
	if p := usageOf(t, s, wire.UsageQuery{Project: "-"}); p.Total.Tokens.Total() != 1 {
		t.Fatalf("%+v", p.Total)
	}
}

func TestUsageQueryLimitAndWindow(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 1, 0, func(r *wire.TokenUsage) { r.Model = "m1" }), qrow("b", t0, 2, 0, func(r *wire.TokenUsage) { r.Model = "m2" }),
		qrow("c", t0.AddDate(0, 0, -40), 4, 0, nil))
	p := usageOf(t, s, wire.UsageQuery{By: []string{"model"}, Limit: 1})
	if len(p.Groups) != 1 || !p.More || p.Total.Tokens.Total() != 7 {
		t.Fatalf("%+v", p)
	}
	q, err := ParseUsageQuery(url.Values{"since": {"2026-10-30"}, "until": {"2026-10-30"}, "tz": {"UTC"}}, t0.Add(time.Hour), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if p := usageOf(t, s, q); p.Total.Tokens.Total() != 3 || !p.Until.Equal(time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", p)
	}
	q, _ = ParseUsageQuery(url.Values{}, t0.Add(time.Hour), time.UTC)
	if p := usageOf(t, s, q); p.Total.Tokens.Total() != 3 {
		t.Fatalf("default window %+v", p.Total)
	}
}

type fakeHome struct {
	base, token string
	self        bool
}

func (f fakeHome) HomeEndpoint() (string, string, bool) { return f.base, f.token, f.self }
func (f fakeHome) Info() (string, string)               { return "g1", "mba" }

func usageServer(t *testing.T, s *Store, h UsageHome, header string) *httptest.Server {
	mux := http.NewServeMux()
	for _, r := range NewRoutes(s, nil, nil).WithHome(h).Routes() {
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

func TestUsageRouteForwardsToHome(t *testing.T) {
	homeStore, member := open(t), open(t)
	seed(t, homeStore, qrow("h", t0, 7, 0, nil))
	seed(t, member, qrow("m", t0, 1, 0, nil))
	var gotAuth, gotFwd, gotQuery string
	homeMux := http.NewServeMux()
	for _, r := range NewRoutes(homeStore, nil, nil).WithHome(fakeHome{self: true}).Routes() {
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

type fakeCoster struct {
	calls  int
	cells  []UsageCell
	groups int
}

func (f *fakeCoster) Cost(_ context.Context, cells []UsageCell, groups int) (wire.UsageCost, []wire.UsageCost, error) {
	f.calls++
	f.cells, f.groups = cells, groups
	by := make([]wire.UsageCost, groups)
	for i := range by {
		by[i].USD = float64(i + 1)
	}
	return wire.UsageCost{USD: 100}, by, nil
}

func TestUsageWithCost(t *testing.T) {
	s := open(t)
	acct := func(a, observed, model string) func(*wire.TokenUsage) {
		return func(r *wire.TokenUsage) { r.Account, r.ObservedAccount, r.Model = a, observed, model }
	}
	h2 := t0.Add(2 * time.Hour)
	seed(t, s,
		qrow("a", t0, 10, 0, func(r *wire.TokenUsage) { acct("claude:btd", "", "claude-opus-5-5")(r); r.Item = "OVERSIRE-1" }),
		qrow("b", t0.Add(time.Minute), 5, 0, func(r *wire.TokenUsage) {
			acct("claude:btd", "", "claude-opus-5-5")(r)
			r.Item = "OVERSIRE-1"
			r.Session = "s2"
		}),
		qrow("c", t0, 1, 0, func(r *wire.TokenUsage) { acct("", "claude-z", "claude-sonnet-5-5")(r); r.Item = "OVERSIRE-1" }),
		qrow("d", h2, 7, 0, func(r *wire.TokenUsage) { acct("", "", "claude-sonnet-5-5")(r); r.Item = "OVERSIRE-2" }))
	c := &fakeCoster{}
	q := wire.UsageQuery{By: []string{"item"}, Cost: true}
	p, err := s.Usage(context.Background(), q, fakeLinks{"claude-z": "claude:linked"}, c)
	if err != nil {
		t.Fatal(err)
	}
	if c.calls != 1 || c.groups != 2 || p.Total.Cost == nil || p.Total.Cost.USD != 100 || len(p.Groups) != 2 {
		t.Fatalf("calls %d groups %d page %+v", c.calls, c.groups, p)
	}
	for i, g := range p.Groups {
		if g.Cost == nil || g.Cost.USD != float64(i+1) {
			t.Errorf("group %d cost = %+v", i, g.Cost)
		}
	}
	type key struct {
		group          int
		account, model string
	}
	got := map[key]wire.TokenCounts{}
	for _, cell := range c.cells {
		got[key{cell.Group, cell.Account, cell.Model}] = cell.Tokens
	}
	// OVERSIRE-1 has 16 tokens, so it is group 0. The two sessions of btd fold into one cell.
	want := map[key]int64{{0, "claude:btd", "claude-opus-5-5"}: 15, {0, "claude:linked", "claude-sonnet-5-5"}: 1, {1, "claude:login", "claude-sonnet-5-5"}: 7}
	if len(got) != len(want) {
		t.Fatalf("cells = %+v", c.cells)
	}
	for k, n := range want {
		if got[k].Input != n {
			t.Errorf("cell %+v = %+v, want %d", k, got[k], n)
		}
	}
	for _, cell := range c.cells {
		if cell.Hour.IsZero() || cell.Hour.After(h2) {
			t.Errorf("hour = %v", cell.Hour)
		}
	}
	// A limit cuts a group: its cells go to the total only.
	q.Limit = 1
	c2 := &fakeCoster{}
	if p, err = s.Usage(context.Background(), q, nil, c2); err != nil || len(p.Groups) != 1 || c2.groups != 1 {
		t.Fatalf("%v %+v", err, p)
	}
	cut := 0
	for _, cell := range c2.cells {
		if cell.Group == -1 {
			cut++
		}
	}
	if cut != 1 || len(c2.cells) != 3 {
		t.Errorf("cells = %+v", c2.cells)
	}
	// With q.Cost false, or with no coster, the answer has no cost.
	for name, run := range map[string]func() (wire.TokenUsagePage, error){
		"off": func() (wire.TokenUsagePage, error) {
			return s.Usage(context.Background(), wire.UsageQuery{By: []string{"item"}}, nil, c)
		},
		"nil coster": func() (wire.TokenUsagePage, error) { return s.Usage(context.Background(), q, nil, nil) },
	} {
		calls := c.calls
		p, err := run()
		if err != nil || p.Total.Cost != nil || c.calls != calls {
			t.Errorf("%s: %v %+v", name, err, p.Total)
		}
	}
}

func TestAccountHoursFollowsLinks(t *testing.T) {
	s := open(t)
	seed(t, s,
		qrow("a", t0, 1, 0, func(r *wire.TokenUsage) { r.Account = "claude:personal" }),
		qrow("b", t0, 2, 0, func(r *wire.TokenUsage) { r.ObservedAccount = "claude-x"; r.Item = "OVERSIRE-1" }),
		qrow("c", t0, 4, 0, func(r *wire.TokenUsage) { r.ObservedAccount = "claude-y" }),
		qrow("d", t0, 8, 0, func(r *wire.TokenUsage) { r.Account = "claude:btd"; r.ObservedAccount = "claude-x" }),
		qrow("e", t0.Add(48*time.Hour), 16, 0, func(r *wire.TokenUsage) { r.Account = "claude:personal" }))
	links := fakeLinks{"claude-x": "claude:personal"}
	cells, err := s.AccountHours(context.Background(), "claude:personal", links, t0.Add(-time.Hour), t0.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(cells) != 1 || cells[0].Tokens.Input != 3 || cells[0].Account != "claude:personal" || cells[0].Item != "" {
		t.Fatalf("cells = %+v", cells)
	}
	items, _ := s.AccountItemHours(context.Background(), "claude:personal", links, t0.Add(-time.Hour), t0.Add(24*time.Hour))
	if len(items) != 2 {
		t.Errorf("items = %+v", items)
	}
}

func TestAccountHoursOfTheLogin(t *testing.T) {
	s := open(t)
	seed(t, s,
		qrow("a", t0, 1, 0, func(r *wire.TokenUsage) { r.Account = "claude:personal" }),
		qrow("b", t0, 2, 0, func(r *wire.TokenUsage) { r.ObservedAccount = "claude-x" }),
		qrow("c", t0, 4, 0, func(r *wire.TokenUsage) { r.ObservedAccount = "claude-y"; r.Item = "OVERSIRE-1" }),
		qrow("d", t0, 8, 0, nil),
		qrow("e", t0, 16, 0, func(r *wire.TokenUsage) { r.Harness = "codex"; r.Model = "gpt-5.5-codex" }))
	links := fakeLinks{"claude-x": "claude:personal"}
	ctx := context.Background()
	cells, err := s.AccountItemHours(ctx, "claude:login", links, t0.Add(-time.Hour), t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, c := range cells {
		if c.Account != "claude:login" {
			t.Errorf("cell account = %s", c.Account)
		}
		sum += c.Tokens.Input
	}
	if len(cells) != 2 || sum != 12 {
		t.Fatalf("cells = %+v", cells)
	}
	if cx, _ := s.AccountHours(ctx, "codex:login", links, t0.Add(-time.Hour), t0.Add(time.Hour)); len(cx) != 1 || cx[0].Tokens.Input != 16 {
		t.Errorf("codex = %+v", cx)
	}
	hs, err := s.LoginHarnesses(ctx, links, t0.Add(-time.Hour), t0.Add(time.Hour))
	if err != nil || !slices.Equal(hs, []string{"claude", "codex"}) {
		t.Errorf("harnesses = %v %v", hs, err)
	}
	if hs, _ := s.LoginHarnesses(ctx, links, t0.Add(time.Hour), t0.Add(2*time.Hour)); len(hs) != 0 {
		t.Errorf("no usage: %v", hs)
	}
}

func TestUsageCostParam(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for v, want := range map[string]bool{"": false, "0": false, "1": true, "true": true} {
		q, err := ParseUsageQuery(url.Values{"cost": {v}}, now, time.UTC)
		if err != nil || q.Cost != want {
			t.Errorf("cost=%q: %v %v", v, q.Cost, err)
		}
	}
	if _, err := ParseUsageQuery(url.Values{"cost": {"yes"}}, now, time.UTC); !errors.Is(err, ErrBadUsageQuery) {
		t.Errorf("cost=yes: %v", err)
	}
}

func TestUsageRouteCost(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 7, 0, nil))
	mux := http.NewServeMux()
	fc := &fakeCoster{}
	for _, r := range NewRoutes(s, nil, nil).WithHome(fakeHome{self: true}).WithCoster(fc).Routes() {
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
