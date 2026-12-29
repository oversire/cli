package prices

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/usage"
)

// fakeUsage holds cells of all accounts. It counts the reads.
type fakeUsage struct {
	cells []usage.UsageCell
	reads int
}

// ReadHours gives each cell as the rows of the store: a Mac login cell is a row of its harness with no account.
func (f *fakeUsage) ReadHours(context.Context, string, ...time.Time) (usage.UsageHours, error) {
	f.reads++
	var out usage.UsageHours
	for _, c := range f.cells {
		h := usage.UsageHour{Account: c.Account, Model: c.Model, Item: c.Item, At: c.Hour, Tokens: c.Tokens}
		if harness, ok := agent.LoginHarness(c.Account); ok {
			h.Account, h.Harness = "", harness
		}
		out = append(out, h)
	}
	return out, nil
}

func cell(account, model, item, at string, z *time.Location, t usage.TokenCounts) usage.UsageCell {
	return usage.UsageCell{Group: -1, Account: account, Model: model, Item: item, Hour: day(at, z).UTC(), Tokens: t}
}

func newEngine(t *testing.T, u ItemUsage, now string, cards []usage.RateCard, pricing ...usage.AccountPricing) *Engine {
	t.Helper()
	z := berlin(t)
	e, err := NewEngine(cards, pricing, u, nil, z, day(now, z))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func out(n int64) usage.TokenCounts { return usage.TokenCounts{Output: n} }

// board is the example of the board: $200 a month, renews on the 3rd, 330.5M output tokens of opus in the period.
func board(z *time.Location) *fakeUsage {
	return &fakeUsage{cells: []usage.UsageCell{
		cell("claude:personal", "claude-opus-5-5", "OVERSIRE-859", "2026-12-10 10:00", z, out(329_500)),
		cell("claude:personal", "claude-opus-5-5", "OVERSIRE-860", "2026-12-11 10:00", z, out(330_170_500)),
	}}
}

func TestSubscriptionSpreadFactor(t *testing.T) {
	z := berlin(t)
	e := newEngine(t, board(z), "2026-12-14 12:00", nil, sub(3))
	f, weighed, list, since, until, err := e.Factor(context.Background(), "claude:personal", day("2026-12-14 12:00", z))
	if err != nil {
		t.Fatal(err)
	}
	near(t, "factor", f, 0.0302572, 1e-7)
	near(t, "weighed", weighed, 6610, 1e-6)
	near(t, "list", list, 6610, 1e-6)
	if !since.Equal(day("2026-12-03 00:00", z)) || !until.Equal(day("2027-01-03 00:00", z)) {
		t.Errorf("period %s to %s", since, until)
	}
	item := cell("claude:personal", "claude-opus-5-5", "", "2026-12-10 10:00", z, out(329_500))
	item.Group = 0
	total, groups, err := e.Cost(context.Background(), []usage.UsageCell{item}, 1)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "item usd", groups[0].USD, 0.199395, 1e-6)
	near(t, "item list", groups[0].ListUSD, 6.59, 1e-9)
	if !groups[0].Provisional || !total.Provisional {
		t.Error("the cost must be provisional")
	}
	all, _, _ := e.Cost(context.Background(), board(z).cells, 0)
	if all.USD != 200 {
		t.Errorf("the period total = %v, want 200", all.USD)
	}
}

func TestSubscriptionNotProvisionalAfterEnd(t *testing.T) {
	z := berlin(t)
	e := newEngine(t, board(z), "2027-01-04 09:00", nil, sub(3))
	c := cell("claude:personal", "claude-opus-5-5", "", "2026-12-10 10:00", z, out(329_500))
	total, _, err := e.Cost(context.Background(), []usage.UsageCell{c}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total.Provisional {
		t.Error("the period has ended")
	}
}

func TestSubscriptionTwoPeriods(t *testing.T) {
	z := berlin(t)
	u := &fakeUsage{cells: []usage.UsageCell{
		cell("claude:personal", "claude-opus-5-5", "", "2026-11-20 10:00", z, out(1_000_000)),
		cell("claude:personal", "claude-opus-5-5", "", "2026-12-10 10:00", z, out(2_000_000)),
	}}
	e := newEngine(t, u, "2026-12-14 12:00", nil, sub(3))
	a := u.cells[0]
	a.Group = 0
	b := u.cells[1]
	b.Group = 1
	_, g, err := e.Cost(context.Background(), []usage.UsageCell{a, b}, 2)
	if err != nil {
		t.Fatal(err)
	}
	// Each period holds one cell, so each part costs the whole fee.
	near(t, "november", g[0].USD, 200, 1e-6)
	near(t, "december", g[1].USD, 200, 1e-6)
	near(t, "november list", g[0].ListUSD, 20, 1e-6)
	near(t, "december list", g[1].ListUSD, 40, 1e-6)
	if g[0].Provisional || !g[1].Provisional {
		t.Errorf("provisional: %v %v", g[0].Provisional, g[1].Provisional)
	}
}

func TestSubscriptionFactorUsesAllRowsOfPeriod(t *testing.T) {
	z := berlin(t)
	e := newEngine(t, board(z), "2026-12-14 12:00", nil, sub(3))
	only := cell("claude:personal", "claude-opus-5-5", "", "2026-12-10 10:00", z, out(329_500))
	total, _, _ := e.Cost(context.Background(), []usage.UsageCell{only}, 0)
	near(t, "usd", total.USD, 0.199395, 1e-6)
}

func TestSubscriptionKindWeights(t *testing.T) {
	z := berlin(t)
	fee := 20.0
	m := int64(1_000_000)
	c := cell("codex:personal", "gpt-5.5", "", "2026-12-10 10:00", z, usage.TokenCounts{Input: m, Output: m, CacheRead: 10 * m})
	e := newEngine(t, &fakeUsage{cells: []usage.UsageCell{c}}, "2026-12-14 12:00", nil,
		usage.AccountPricing{Account: "codex:personal", Kind: usage.PricingSubscription, Fee: &fee})
	f, weighed, _, _, _, _ := e.Factor(context.Background(), "codex:personal", day("2026-12-14 12:00", z))
	near(t, "weighed", weighed, 14, 1e-9)
	near(t, "factor", f, 20.0/14, 1e-9)
	total, _, _ := e.Cost(context.Background(), []usage.UsageCell{c}, 0)
	near(t, "usd", total.USD, 20, 1e-6)
	if total.ListUSD != 0 || total.UnpricedTokens != 0 || !slices.Equal(total.UnpricedModels, []string{"gpt-5.5"}) {
		t.Errorf("%+v", total)
	}
}

func TestSubscriptionMixedModels(t *testing.T) {
	z := berlin(t)
	fee := 20.0
	u := &fakeUsage{cells: []usage.UsageCell{
		cell("codex:personal", "claude-opus-5-5", "", "2026-12-10 10:00", z, out(300_000)),                 // $6
		cell("codex:personal", "gpt-5.5", "", "2026-12-10 10:00", z, usage.TokenCounts{Output: 1_400_000}), // 7M units, $14
	}}
	e := newEngine(t, u, "2026-12-14 12:00", nil, usage.AccountPricing{Account: "codex:personal", Kind: usage.PricingSubscription, Fee: &fee})
	f, _, _, _, _, _ := e.Factor(context.Background(), "codex:personal", day("2026-12-14 12:00", z))
	near(t, "factor", f, 1, 1e-9)
	total, _, _ := e.Cost(context.Background(), u.cells[:1], 0)
	near(t, "opus part", total.USD, 6, 1e-6)
}

func TestSubscriptionEmptyPeriod(t *testing.T) {
	z := berlin(t)
	e := newEngine(t, &fakeUsage{}, "2026-12-14 12:00", nil, sub(3))
	f, w, _, _, _, err := e.Factor(context.Background(), "claude:personal", day("2026-12-14 12:00", z))
	if err != nil || f != 0 || w != 0 {
		t.Errorf("%v %v %v", f, w, err)
	}
}

func zaiCard(t *testing.T) usage.RateCard {
	t.Helper()
	d := 10.0
	return usage.RateCard{ID: "zai", Name: "Z.ai", DiscountPct: &d, Rows: []usage.RateRow{
		{Model: "glm-5.3", ValidFrom: "2026-11-01", Input: 100, Output: 100, CacheRead: 100}}}
}

func TestCardDiscounts(t *testing.T) {
	z := berlin(t)
	acct := 20.0
	e := newEngine(t, nil, "2026-12-14 12:00", []usage.RateCard{zaiCard(t)},
		usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard, Card: "zai", DiscountPct: &acct})
	c := cell("claude:zai", "glm-5.3", "", "2026-12-10 10:00", z, usage.TokenCounts{Input: 1_000_000})
	total, _, err := e.Cost(context.Background(), []usage.UsageCell{c}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total.USD != 72 || total.ListUSD != 100 || total.Provisional {
		t.Errorf("%+v", total)
	}
}

func TestCardNoRowUnpriced(t *testing.T) {
	z := berlin(t)
	e := newEngine(t, nil, "2026-12-14 12:00", []usage.RateCard{zaiCard(t)}, usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard, Card: "zai"})
	c := cell("claude:zai", "mystery", "", "2026-12-10 10:00", z, usage.TokenCounts{Input: 700, Output: 300})
	total, _, _ := e.Cost(context.Background(), []usage.UsageCell{c}, 0)
	if total.USD != 0 || total.UnpricedTokens != 1000 || !slices.Equal(total.UnpricedModels, []string{"mystery"}) {
		t.Errorf("%+v", total)
	}
}

func TestNotPricedKinds(t *testing.T) {
	z := berlin(t)
	e := newEngine(t, nil, "2026-12-14 12:00", nil, usage.AccountPricing{Account: "claude:btd", Kind: usage.PricingNone})
	var cells []usage.UsageCell
	for _, a := range []string{"claude:btd", "claude:nopricing", "claude-x", "unknown", ""} {
		cells = append(cells, cell(a, "claude-opus-5-5", "", "2026-12-10 10:00", z, usage.TokenCounts{Input: 10}))
	}
	total, _, _ := e.Cost(context.Background(), cells, 0)
	if total.USD != 0 || total.UnpricedTokens != 50 || len(total.UnpricedModels) != 0 {
		t.Errorf("%+v", total)
	}
}

func TestCostGroupsAndLimit(t *testing.T) {
	z := berlin(t)
	e := newEngine(t, nil, "2026-12-14 12:00", []usage.RateCard{zaiCard(t)}, usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard, Card: "zai"})
	a := cell("claude:zai", "glm-5.3", "", "2026-12-10 10:00", z, usage.TokenCounts{Input: 1_000_000})
	b := a
	b.Group = 1
	c := a // not in a group: total only
	total, g, _ := e.Cost(context.Background(), []usage.UsageCell{withGroup(a, 0), b, c}, 3)
	if total.USD != 270 || g[0].USD != 90 || g[1].USD != 90 || g[2].USD != 0 {
		t.Errorf("%+v %+v", total, g)
	}
}

func withGroup(c usage.UsageCell, g int) usage.UsageCell { c.Group = g; return c }

func TestListCost(t *testing.T) {
	z := berlin(t)
	fee := 200.0
	m := int64(1_000_000)
	all := usage.TokenCounts{Input: m, Output: m, CacheRead: m, CacheWrite5m: m, CacheWrite1h: m}
	e := newEngine(t, nil, "2026-12-14 12:00", []usage.RateCard{zaiCard(t)},
		usage.AccountPricing{Account: "claude:personal", Kind: usage.PricingSubscription, Fee: &fee},
		usage.AccountPricing{Account: "claude:free", Kind: usage.PricingNone})
	cells := func(account, model string) []usage.UsageCell {
		c := cell(account, model, "", "2026-12-10 10:00", z, all)
		c.Group = 0
		return []usage.UsageCell{c}
	}
	for _, tt := range []struct {
		account, model string
		usd            float64
		unpriced       []string
	}{
		{"claude:free", "claude-opus-5-6", 37.2, nil},
		{"claude:personal", "claude-opus-5-6", 37.2, nil},
		{"claude:free", "glm-5.3", 300, nil}, // only the second card has it, with no discount
		{"claude:free", "no-such-model", 0, []string{"no-such-model"}},
	} {
		total, groups, err := e.ListCost(context.Background(), cells(tt.account, tt.model), 1)
		if err != nil {
			t.Fatal(err)
		}
		if total.USD != tt.usd || total.ListUSD != tt.usd || total.Provisional || !slices.Equal(total.UnpricedModels, tt.unpriced) ||
			total.ByKind == nil || groups[0].USD != tt.usd {
			t.Errorf("%s %s: %+v", tt.account, tt.model, total)
		}
	}
}

func TestAgentPrice(t *testing.T) {
	z := berlin(t)
	fee := 200.0
	acct := 20.0
	e := newEngine(t, nil, "2026-12-14 12:00", []usage.RateCard{zaiCard(t)},
		usage.AccountPricing{Account: "claude:personal", Kind: usage.PricingSubscription, Fee: &fee},
		usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard, Card: "zai", DiscountPct: &acct})
	now := day("2026-12-14 12:00", z)
	v := e.AgentPrice(agent.AgentDef{Name: "claude-max", Model: "opus", Account: "claude:personal"}, nil, now)
	if v.Kind != usage.PricingSubscription || v.Model != "claude-opus-5-6" || v.Row == nil || v.Row.Input != 4 || *v.Fee != 200 || v.Period != usage.PeriodMonthly {
		t.Errorf("%+v", v)
	}
	v = e.AgentPrice(agent.AgentDef{Name: "glm", Model: "glm-5.3", Account: "claude:zai"}, nil, now)
	if v.Kind != usage.PricingCard || v.Card != "zai" || v.Row == nil || v.Row.Input != 100 || *v.DiscountPct != 20 {
		t.Errorf("%+v", v)
	}
	def := agent.AgentAccountDef{ID: "claude:zai", Models: map[string]string{"sonnet": "glm-5.3"}}
	if v = e.AgentPrice(agent.AgentDef{Name: "glm", Model: "sonnet", Account: "claude:zai"}, &def, now); v.Model != "glm-5.3" || v.Row == nil {
		t.Errorf("alias through the model map: %+v", v)
	}
	if v = e.AgentPrice(agent.AgentDef{Name: "plain", Account: "claude:personal"}, nil, now); v.Row != nil || v.Model != "" || v.Kind != usage.PricingSubscription {
		t.Errorf("no model: %+v", v)
	}
	if v = e.AgentPrice(agent.AgentDef{Name: "intake"}, nil, now); v.Kind != usage.PricingNone || v.Account != "" {
		t.Errorf("no account: %+v", v)
	}
}

func TestEngineSkipsBadCard(t *testing.T) {
	bad := usage.RateCard{ID: "BAD CARD", Name: "x"}
	e := newEngine(t, nil, "2026-12-14 12:00", []usage.RateCard{bad})
	if len(e.cards) != 1 || e.cards[usage.BuiltInCard] == nil {
		t.Errorf("cards = %v", e.cards)
	}
}

func TestRound6(t *testing.T) {
	for in, want := range map[float64]float64{0.1234565: 0.123457, 0.0000004: 0, 72.00000000000001: 72, -0.0000001: 0} {
		if got := round6(in); got != want {
			t.Errorf("round6(%v) = %v, want %v", in, got, want)
		}
	}
}
