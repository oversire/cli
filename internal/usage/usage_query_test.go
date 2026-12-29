package usage

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"testing"
	"time"
)

// qrow makes a usage row with the tokens in and out.
func qrow(id string, at time.Time, in, out int64, f func(*TokenUsage)) TokenUsage {
	r := TokenUsage{ID: "claude:" + id, At: at, Machine: "mbp", Harness: "claude", Model: "claude-sonnet-5-5", Session: "s1",
		Phase: UsageWork, Tokens: TokenCounts{Input: in, Output: out}}
	if f != nil {
		f(&r)
	}
	return r
}

func seed(t *testing.T, s *Store, rows ...TokenUsage) {
	t.Helper()
	if _, err := s.AppendUsage(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

func usageOf(t *testing.T, s *Store, q UsageQuery) TokenUsagePage {
	t.Helper()
	p, err := s.Usage(context.Background(), q, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func groupTotals(p TokenUsagePage, dim string) map[string]int64 {
	m := map[string]int64{}
	for _, g := range p.Groups {
		m[g.Key[dim]] = g.Tokens.Total()
	}
	return m
}

func TestUsageQueryTotalOnly(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", storeT0, 10, 5, nil), qrow("b", storeT0, 1, 2, nil))
	p := usageOf(t, s, UsageQuery{})
	if len(p.Groups) != 0 || p.Total.Tokens.Total() != 18 || p.Total.Messages != 2 {
		t.Fatalf("%+v", p)
	}
}

func TestUsageQueryByPhase(t *testing.T) {
	s := open(t)
	phase := func(ph UsagePhase) func(*TokenUsage) { return func(r *TokenUsage) { r.Phase = ph } }
	seed(t, s, qrow("a", storeT0, 10, 0, phase(UsagePlan)), qrow("b", storeT0, 100, 0, phase(UsageWork)),
		qrow("c", storeT0, 50, 0, phase(UsageReview)), qrow("d", storeT0, 5, 0, phase(UsageWork)))
	p := usageOf(t, s, UsageQuery{By: []string{"phase"}})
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
	f := func(item string, ph UsagePhase) func(*TokenUsage) {
		return func(r *TokenUsage) { r.Item, r.Phase = item, ph }
	}
	seed(t, s, qrow("a", storeT0, 1, 0, f("OVERSIRE-1", UsagePlan)), qrow("b", storeT0, 2, 0, f("OVERSIRE-1", UsageWork)),
		qrow("c", storeT0, 3, 0, f("OVERSIRE-2", UsageWork)))
	p := usageOf(t, s, UsageQuery{By: []string{"item", "phase"}})
	if len(p.Groups) != 3 || p.Groups[0].Key["item"] != "OVERSIRE-2" || p.Groups[0].Key["phase"] != "work" {
		t.Fatalf("%+v", p.Groups)
	}
}

func TestUsageQueryRefuses(t *testing.T) {
	s := open(t)
	now := storeT0.Add(time.Hour)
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
		return groupTotals(usageOf(t, s, UsageQuery{By: []string{"day"}, TZ: tz}), "day")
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
	p := usageOf(t, s, UsageQuery{By: []string{"day"}, TZ: "UTC"})
	if p.Groups[0].Key["day"] != "2026-12-13" {
		t.Fatalf("day order %+v", p.Groups)
	}
	one := usageOf(t, s, UsageQuery{Day: "2026-12-13", TZ: "UTC"})
	if one.Total.Tokens.Total() != 1 {
		t.Fatalf("day filter %+v", one.Total)
	}
}

func TestUsageQueryEpic(t *testing.T) {
	s := open(t)
	item := func(k string) func(*TokenUsage) { return func(r *TokenUsage) { r.Item = k } }
	add := draft("plane:a", "epic.item_added", "OVERSIRE-21")
	add.ParentItem = "OVERSIRE-20"
	add2 := draft("plane:b", "epic.item_added", "OVERSIRE-23")
	add2.ParentItem = "OVERSIRE-20"
	rem := draft("plane:c", "epic.item_removed", "OVERSIRE-23")
	rem.ParentItem = "OVERSIRE-20"
	rem.At = storeT0.Add(time.Minute)
	appendRows(t, s, add, add2, rem)
	setLink(t, s, "OVERSIRE-22", "OVERSIRE-20")
	setLink(t, s, "OVERSIRE-31", "OVERSIRE-21") // a sub-item of an item of the epic
	setLink(t, s, "OVERSIRE-32", "OVERSIRE-31")
	seed(t, s, qrow("a", storeT0, 1, 0, item("OVERSIRE-20")), qrow("b", storeT0, 2, 0, item("OVERSIRE-21")), qrow("c", storeT0, 4, 0, item("OVERSIRE-22")),
		qrow("d", storeT0, 8, 0, item("OVERSIRE-23")), qrow("e", storeT0, 16, 0, item("OVERSIRE-99")), qrow("f", storeT0, 32, 0, nil),
		qrow("g", storeT0, 64, 0, func(r *TokenUsage) { r.ParentItem = "OVERSIRE-20" }), // only the parent names the epic
		qrow("h", storeT0, 128, 0, item("OVERSIRE-31")), qrow("i", storeT0, 256, 0, item("OVERSIRE-32")),
		qrow("j", storeT0, 512, 0, func(r *TokenUsage) { r.Item, r.ParentItem = "OVERSIRE-33", "OVERSIRE-21" })) // a link that is only in the row
	p := usageOf(t, s, UsageQuery{Epic: "OVERSIRE-20", By: []string{"item"}})
	g := groupTotals(p, "item")
	if len(g) != 7 || g["OVERSIRE-20"] != 1 || g["OVERSIRE-21"] != 2 || g["OVERSIRE-22"] != 4 || g[""] != 64 ||
		g["OVERSIRE-31"] != 128 || g["OVERSIRE-32"] != 256 || g["OVERSIRE-33"] != 512 {
		t.Fatalf("%v", g)
	}
	// An item of an epic holds its own sub-items.
	p = usageOf(t, s, UsageQuery{Epic: "OVERSIRE-21", By: []string{"item"}})
	if g = groupTotals(p, "item"); len(g) != 4 || g["OVERSIRE-21"] != 2 || g["OVERSIRE-32"] != 256 {
		t.Fatalf("%v", g)
	}
	p = usageOf(t, s, UsageQuery{By: []string{"epic"}})
	g = groupTotals(p, "epic")
	if g["OVERSIRE-20"] != 7+64+128+256+512 || g[""] != 8+16+32 {
		t.Fatalf("%v", g)
	}
}

func TestUsageQueryItemTree(t *testing.T) {
	s := open(t)
	setLink(t, s, "OVERSIRE-2", "OVERSIRE-1")
	item := func(k string) func(*TokenUsage) { return func(r *TokenUsage) { r.Item = k } }
	seed(t, s, qrow("a", storeT0, 1, 0, item("OVERSIRE-1")), qrow("b", storeT0, 2, 0, item("OVERSIRE-2")), qrow("c", storeT0, 4, 0, item("OVERSIRE-3")))
	if p := usageOf(t, s, UsageQuery{Item: "OVERSIRE-1"}); p.Total.Tokens.Total() != 1 {
		t.Fatalf("%+v", p.Total)
	}
	if p := usageOf(t, s, UsageQuery{Item: "OVERSIRE-1", Tree: true}); p.Total.Tokens.Total() != 3 {
		t.Fatalf("%+v", p.Total)
	}
}

type fakeLinks map[string]string

func (f fakeLinks) Defined(o string) (string, bool) { d, ok := f[o]; return d, ok }

func TestUsageQueryAccount(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", storeT0, 1, 0, func(r *TokenUsage) { r.Account, r.ObservedAccount = "claude:btd", "claude-x" }),
		qrow("b", storeT0, 2, 0, func(r *TokenUsage) { r.ObservedAccount = "claude-y" }), qrow("c", storeT0, 4, 0, nil),
		qrow("d", storeT0, 8, 0, func(r *TokenUsage) { r.ObservedAccount = "claude-z" }))
	p, err := s.Usage(context.Background(), UsageQuery{By: []string{"account"}}, fakeLinks{"claude-z": "claude:linked"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := groupTotals(p, "account")
	if len(g) != 4 || g["claude:btd"] != 1 || g["claude-y"] != 2 || g["unknown"] != 4 || g["claude:linked"] != 8 {
		t.Fatalf("%v", g)
	}
	p, _ = s.Usage(context.Background(), UsageQuery{Account: "unknown"}, nil, nil)
	if p.Total.Tokens.Total() != 4 {
		t.Fatalf("%+v", p.Total)
	}
	p, _ = s.Usage(context.Background(), UsageQuery{Account: "claude:linked"}, fakeLinks{"claude-z": "claude:linked"}, nil)
	if p.Total.Tokens.Total() != 8 {
		t.Fatalf("%+v", p.Total)
	}
}

func TestUsageQueryNoAgentFilter(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", storeT0, 1, 0, nil), qrow("b", storeT0, 2, 0, func(r *TokenUsage) { r.Agent = "claude-max" }))
	if p := usageOf(t, s, UsageQuery{Agent: "-"}); p.Total.Tokens.Total() != 1 {
		t.Fatalf("%+v", p.Total)
	}
	if p := usageOf(t, s, UsageQuery{Agent: "claude-max", By: []string{"agent"}}); p.Total.Tokens.Total() != 2 || p.Groups[0].Key["agent"] != "claude-max" {
		t.Fatalf("%+v", p)
	}
}

func TestUsageQuerySession(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", storeT0, 1, 0, nil), qrow("b", storeT0, 2, 0, func(r *TokenUsage) {
		r.Subagent, r.SubagentType, r.SubagentTask, r.Phase = "ag1", "Explore", "find it", UsageOther
	}))
	p := usageOf(t, s, UsageQuery{By: []string{"session"}})
	if len(p.Groups) != 2 {
		t.Fatalf("%+v", p.Groups)
	}
	g := p.Groups[0]
	if g.Key["session"] != "s1" || g.Key["subagent"] != "ag1" || g.SubagentType != "Explore" || g.SubagentTask != "find it" || g.Phase != UsageOther {
		t.Fatalf("%+v", g)
	}
	if m := p.Groups[1]; m.Key["subagent"] != "" || m.Phase != UsageWork {
		t.Fatalf("%+v", m)
	}
}

func TestUsageQueryScope(t *testing.T) {
	s := open(t)
	sub := func(id string) func(*TokenUsage) { return func(r *TokenUsage) { r.Subagent = id } }
	seed(t, s, qrow("a", storeT0, 1, 0, nil), qrow("b", storeT0, 2, 0, sub("a1")), qrow("c", storeT0, 4, 0, sub("a2")), qrow("d", storeT0, 8, 0, sub("a2")))
	p := usageOf(t, s, UsageQuery{By: []string{"scope"}})
	if len(p.Groups) != 2 {
		t.Fatalf("%+v", p.Groups)
	}
	if g := p.Groups[0]; g.Key["scope"] != "subagent" || g.Tokens.Input != 14 || g.Agents != 2 {
		t.Fatalf("%+v", g)
	}
	if g := p.Groups[1]; g.Key["scope"] != "main" || g.Tokens.Input != 1 || g.Agents != 1 {
		t.Fatalf("%+v", g)
	}
	if p := usageOf(t, s, UsageQuery{Scope: "main"}); p.Total.Tokens.Input != 1 {
		t.Fatalf("%+v", p.Total)
	}
}

func TestUsageQueryNoProject(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", storeT0, 1, 0, func(r *TokenUsage) { r.Repo = "/x/y" }), qrow("b", storeT0, 2, 0, func(r *TokenUsage) { r.Item = "OVERSIRE-1" }))
	p := usageOf(t, s, UsageQuery{By: []string{"project"}})
	g := groupTotals(p, "project")
	if len(g) != 2 || g[""] != 1 || g["oversire"] != 2 {
		t.Fatalf("%v", g)
	}
	if p := usageOf(t, s, UsageQuery{Project: "-"}); p.Total.Tokens.Total() != 1 {
		t.Fatalf("%+v", p.Total)
	}
}

func TestUsageQueryLimitAndWindow(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", storeT0, 1, 0, func(r *TokenUsage) { r.Model = "m1" }), qrow("b", storeT0, 2, 0, func(r *TokenUsage) { r.Model = "m2" }),
		qrow("c", storeT0.AddDate(0, 0, -40), 4, 0, nil))
	p := usageOf(t, s, UsageQuery{By: []string{"model"}, Limit: 1})
	if len(p.Groups) != 1 || !p.More || p.Total.Tokens.Total() != 7 {
		t.Fatalf("%+v", p)
	}
	q, err := ParseUsageQuery(url.Values{"since": {"2026-10-30"}, "until": {"2026-10-30"}, "tz": {"UTC"}}, storeT0.Add(time.Hour), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if p := usageOf(t, s, q); p.Total.Tokens.Total() != 3 || !p.Until.Equal(time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", p)
	}
	q, _ = ParseUsageQuery(url.Values{}, storeT0.Add(time.Hour), time.UTC)
	if p := usageOf(t, s, q); p.Total.Tokens.Total() != 3 {
		t.Fatalf("default window %+v", p.Total)
	}
}

type fakeCoster struct {
	calls  int
	cells  []UsageCell
	groups int
}

func (f *fakeCoster) Cost(_ context.Context, cells []UsageCell, groups int) (UsageCost, []UsageCost, error) {
	f.calls++
	f.cells, f.groups = cells, groups
	by := make([]UsageCost, groups)
	for i := range by {
		by[i].USD = float64(i + 1)
	}
	return UsageCost{USD: 100}, by, nil
}

func (f *fakeCoster) ListCost(context.Context, []UsageCell, int) (UsageCost, []UsageCost, error) {
	f.calls++
	return UsageCost{USD: 9}, nil, nil
}

func TestUsageWithCost(t *testing.T) {
	s := open(t)
	acct := func(a, observed, model string) func(*TokenUsage) {
		return func(r *TokenUsage) { r.Account, r.ObservedAccount, r.Model = a, observed, model }
	}
	h2 := storeT0.Add(2 * time.Hour)
	seed(t, s,
		qrow("a", storeT0, 10, 0, func(r *TokenUsage) { acct("claude:btd", "", "claude-opus-5-5")(r); r.Item = "OVERSIRE-1" }),
		qrow("b", storeT0.Add(time.Minute), 5, 0, func(r *TokenUsage) {
			acct("claude:btd", "", "claude-opus-5-5")(r)
			r.Item = "OVERSIRE-1"
			r.Session = "s2"
		}),
		qrow("c", storeT0, 1, 0, func(r *TokenUsage) { acct("", "claude-z", "claude-sonnet-5-5")(r); r.Item = "OVERSIRE-1" }),
		qrow("d", h2, 7, 0, func(r *TokenUsage) { acct("", "", "claude-sonnet-5-5")(r); r.Item = "OVERSIRE-2" }))
	c := &fakeCoster{}
	q := UsageQuery{By: []string{"item"}, Cost: true}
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
	got := map[key]TokenCounts{}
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
	// List takes the list price. The kept answer of Cost does not answer it.
	listQ := q
	listQ.List = true
	if p, err = s.Usage(context.Background(), listQ, fakeLinks{}, &fakeCoster{}); err != nil || p.Total.Cost.USD != 9 {
		t.Fatalf("list: %v %+v", err, p.Total.Cost)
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
	// Each cell of a subagent goes to its group, with each order of two dimensions.
	seed(t, s, qrow("e", storeT0, 3, 0, func(r *TokenUsage) { r.Item, r.Subagent = "OVERSIRE-2", "a1" }))
	for _, by := range [][]string{{"item", "session"}, {"session", "item"}, {"item", "subagent"}, {"subagent", "item"}} {
		c := &fakeCoster{}
		p, err := s.Usage(context.Background(), UsageQuery{By: by, Cost: true}, nil, c)
		if err != nil {
			t.Fatal(err)
		}
		sums := make([]int64, len(p.Groups))
		for _, cell := range c.cells {
			if cell.Group < 0 {
				t.Fatalf("%v: a cell with no group: %+v", by, cell)
			}
			sums[cell.Group] += cell.Tokens.Total()
		}
		for i, g := range p.Groups {
			if sums[i] != g.Tokens.Total() {
				t.Errorf("%v: group %v has cells of %d tokens, want %d", by, g.Key, sums[i], g.Tokens.Total())
			}
		}
	}
	// With q.Cost false, or with no coster, the answer has no cost.
	for name, run := range map[string]func() (TokenUsagePage, error){
		"off": func() (TokenUsagePage, error) {
			return s.Usage(context.Background(), UsageQuery{By: []string{"item"}}, nil, c)
		},
		"nil coster": func() (TokenUsagePage, error) { return s.Usage(context.Background(), q, nil, nil) },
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
		qrow("a", storeT0, 1, 0, func(r *TokenUsage) { r.Account = "claude:personal" }),
		qrow("b", storeT0, 2, 0, func(r *TokenUsage) { r.ObservedAccount = "claude-x"; r.Item = "OVERSIRE-1" }),
		qrow("c", storeT0, 4, 0, func(r *TokenUsage) { r.ObservedAccount = "claude-y" }),
		qrow("d", storeT0, 8, 0, func(r *TokenUsage) { r.Account = "claude:btd"; r.ObservedAccount = "claude-x" }),
		qrow("e", storeT0.Add(48*time.Hour), 16, 0, func(r *TokenUsage) { r.Account = "claude:personal" }))
	links := fakeLinks{"claude-x": "claude:personal"}
	from, to := storeT0.Add(-time.Hour), storeT0.Add(24*time.Hour)
	hours, err := s.ReadHours(context.Background(), "claude:personal", from, storeT0.Add(time.Millisecond), storeT0.Add(72*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cells := hours.Cells("claude:personal", links, from, to, false)
	if len(cells) != 1 || cells[0].Tokens.Input != 3 || cells[0].Account != "claude:personal" || cells[0].Item != "" {
		t.Fatalf("cells = %+v", cells)
	}
	if items := hours.Cells("claude:personal", links, from, to, true); len(items) != 2 {
		t.Errorf("items = %+v", items)
	}
	// A bound in a bucket cuts at the millisecond.
	before := hours.Cells("claude:personal", links, from, storeT0.Add(time.Millisecond), false)
	after := hours.Cells("claude:personal", links, storeT0.Add(time.Millisecond), storeT0.Add(72*time.Hour), false)
	if len(before) != 1 || before[0].Tokens.Input != 3 || len(after) != 1 || after[0].Tokens.Input != 16 {
		t.Errorf("before = %+v, after = %+v", before, after)
	}
}

func TestAccountHoursOfTheLogin(t *testing.T) {
	s := open(t)
	seed(t, s,
		qrow("a", storeT0, 1, 0, func(r *TokenUsage) { r.Account = "claude:personal" }),
		qrow("b", storeT0, 2, 0, func(r *TokenUsage) { r.ObservedAccount = "claude-x" }),
		qrow("c", storeT0, 4, 0, func(r *TokenUsage) { r.ObservedAccount = "claude-y"; r.Item = "OVERSIRE-1" }),
		qrow("d", storeT0, 8, 0, nil),
		qrow("e", storeT0, 16, 0, func(r *TokenUsage) { r.Harness = "codex"; r.Model = "gpt-5.5-codex" }))
	links := fakeLinks{"claude-x": "claude:personal"}
	from, to := storeT0.Add(-time.Hour), storeT0.Add(time.Hour)
	read := func(account string) UsageHours {
		hours, err := s.ReadHours(context.Background(), account, from, to)
		if err != nil {
			t.Fatal(err)
		}
		return hours
	}
	cells := read("claude:login").Cells("claude:login", links, from, to, true)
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
	if cx := read("codex:login").Cells("codex:login", links, from, to, false); len(cx) != 1 || cx[0].Tokens.Input != 16 {
		t.Errorf("codex = %+v", cx)
	}
	hours := read("")
	if hs := hours.LoginHarnesses(links, from, to); !slices.Equal(hs, []string{"claude", "codex"}) {
		t.Errorf("harnesses = %v", hs)
	}
	if hs := hours.LoginHarnesses(links, to, to.Add(time.Hour)); len(hs) != 0 {
		t.Errorf("no usage: %v", hs)
	}
}

func TestUsageCostParam(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for v, want := range map[string][2]bool{"": {}, "0": {}, "1": {true}, "true": {true}, "list": {true, true}} {
		q, err := ParseUsageQuery(url.Values{"cost": {v}}, now, time.UTC)
		if err != nil || q.Cost != want[0] || q.List != want[1] {
			t.Errorf("cost=%q: %v %v %v", v, q.Cost, q.List, err)
		}
	}
	if _, err := ParseUsageQuery(url.Values{"cost": {"yes"}}, now, time.UTC); !errors.Is(err, ErrBadUsageQuery) {
		t.Errorf("cost=yes: %v", err)
	}
}
