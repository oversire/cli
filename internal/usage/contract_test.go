package usage_test

import (
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/usage"
)

func TestEventFixtures(t *testing.T) {
	contracttest.RoundTrip[usage.ItemLinks](t, "item-links")
}

func TestPricesFixtures(t *testing.T) {
	contracttest.RoundTrip[usage.RateCard](t, "rate-card")
	contracttest.RoundTrip[usage.AccountPricing](t, "account-pricing")
	contracttest.RoundTrip[usage.UsageCost](t, "usage-cost")
	contracttest.RoundTrip[usage.RateCardView](t, "rate-card-view")
	contracttest.RoundTrip[usage.AccountPriceView](t, "account-price-view")
	contracttest.RoundTrip[usage.AgentPriceView](t, "agent-price-view")
	contracttest.RoundTrip[usage.PricesPage](t, "prices-page")
}

func TestFixturesPassTheirChecks(t *testing.T) {
	for name, data := range contracttest.Fixtures(t, "rate-card") {
		var c usage.RateCard
		if err := app.Decode(data, &c); err != nil {
			t.Fatal(name, err)
		}
		if err := c.Check(); err != nil {
			t.Errorf("rate-card/%s: %v", name, err)
		}
	}
	for name, data := range contracttest.Fixtures(t, "account-pricing") {
		var p usage.AccountPricing
		if err := app.Decode(data, &p); err != nil {
			t.Fatal(name, err)
		}
		if err := p.Check(); err != nil {
			t.Errorf("account-pricing/%s: %v", name, err)
		}
	}
}

func rateRow(model, day string, input float64) usage.RateRow {
	return usage.RateRow{Model: model, ValidFrom: day, Input: input, Output: 10, Write5m: 2.5, Write1h: 4, CacheRead: 0.1}
}

func TestRateCardCheck(t *testing.T) {
	card := func(edit func(*usage.RateCard)) usage.RateCard {
		c := usage.RateCard{ID: "zai", Name: "Z.ai", BaseModel: "glm-5.3", Rows: []usage.RateRow{rateRow("glm-5.3", "2026-11-01", 2)}}
		edit(&c)
		return c
	}
	pct := func(v float64) *float64 { return &v }
	if p := card(func(*usage.RateCard) {}).Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	for name, edit := range map[string]func(*usage.RateCard){
		"bad id":         func(c *usage.RateCard) { c.ID = "Z ai" },
		"empty name":     func(c *usage.RateCard) { c.Name = "" },
		"negative price": func(c *usage.RateCard) { c.Rows = []usage.RateRow{rateRow("glm-5.3", "2026-11-01", -1)} },
		"7 decimals":     func(c *usage.RateCard) { c.Rows = []usage.RateRow{rateRow("glm-5.3", "2026-11-01", 0.1234567)} },
		"base no row":    func(c *usage.RateCard) { c.BaseModel = "glm-9" },
		"discount":       func(c *usage.RateCard) { c.DiscountPct = pct(101) },
		"bad day":        func(c *usage.RateCard) { c.Rows = []usage.RateRow{rateRow("glm-5.3", "2026-13-01", 2)} },
	} {
		if p := card(edit).Problems(); len(p) != 1 {
			t.Errorf("%s: %v", name, p)
		}
	}
	if p := card(func(c *usage.RateCard) { c.Rows = []usage.RateRow{rateRow("glm-5.3", "2026-11-01", 0.125)} }).Problems(); len(p) != 0 {
		t.Errorf("0.125: %v", p)
	}
	dup := card(func(c *usage.RateCard) {
		c.BaseModel = ""
		c.Rows = []usage.RateRow{rateRow("claude-opus-5-5", "2026-11-01", 4), rateRow("claude-opus-5-5-20261101", "2026-11-01", 4)}
	})
	err := dup.Check()
	if err == nil || !strings.Contains(err.Error(), "claude-opus-5-5 and claude-opus-5-5-20261101") {
		t.Fatalf("dup: %v", err)
	}
	dup.Rows[1].ValidFrom = "2026-12-01"
	if err := dup.Check(); err != nil {
		t.Fatalf("two days: %v", err)
	}
}

func TestAccountPricingCheck(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	i := func(v int) *int { return &v }
	sub := usage.AccountPricing{Account: "claude:personal", Kind: usage.PricingSubscription, Fee: f(200), RenewDay: i(3)}
	for name, c := range map[string]struct {
		p    usage.AccountPricing
		want []string
	}{
		"subscription":     {sub, nil},
		"no fee":           {usage.AccountPricing{Account: "claude:personal", Kind: usage.PricingSubscription}, []string{"A subscription needs a fee."}},
		"zero fee":         {usage.AccountPricing{Account: "claude:personal", Kind: usage.PricingSubscription, Fee: f(0)}, []string{"The fee is a number above 0 and at most 100000, with at most 6 decimals."}},
		"discount on sub":  {withPricing(sub, func(p *usage.AccountPricing) { p.DiscountPct = f(10) }), []string{"discountPct is only for the kind card."}},
		"month on monthly": {withPricing(sub, func(p *usage.AccountPricing) { p.RenewMonth = i(3) }), []string{"renewMonth is only for the period yearly."}},
		"yearly":           {withPricing(sub, func(p *usage.AccountPricing) { p.Period, p.RenewMonth = usage.PeriodYearly, i(3) }), nil},
		"card no card":     {usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard}, []string{"A rate card account needs a card."}},
		"card with fee":    {usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard, Card: "zai", Fee: f(5)}, []string{"fee is only for the kind subscription."}},
		"card":             {usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard, Card: "zai", DiscountPct: f(20)}, nil},
		"none":             {usage.AccountPricing{Account: "claude:btd", Kind: usage.PricingNone}, nil},
		"none with field":  {usage.AccountPricing{Account: "claude:btd", Kind: usage.PricingNone, DiscountPct: f(5)}, []string{"discountPct is not for the kind none."}},
		"bad account":      {usage.AccountPricing{Account: "claude", Kind: usage.PricingNone}, []string{"The account id is <harness>:<name>, for example claude:btd."}},
		"bad kind":         {usage.AccountPricing{Account: "claude:btd", Kind: "free"}, []string{"The kind is subscription, card or none."}},
	} {
		got := c.p.Problems()
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func withPricing(p usage.AccountPricing, edit func(*usage.AccountPricing)) usage.AccountPricing {
	edit(&p)
	return p
}

func TestNormalModel(t *testing.T) {
	for id, want := range map[string]string{
		"claude-opus-5-5-20261101":                   "claude-opus-5-5",
		"claude-opus-5-5[1m]":                        "claude-opus-5-5",
		"us.anthropic.claude-opus-5-5-20261101-v1:0": "claude-opus-5-5",
		"claude-opus-5-5@20261101":                   "claude-opus-5-5",
		"anthropic/claude-sonnet-5-5":                "claude-sonnet-5-5",
		"GLM-5.3":                                    "glm-5.3",
		"claude-opus-5":                              "claude-opus-5",
	} {
		if got := usage.NormalModel(id); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
}

func TestSpanFixtures(t *testing.T) {
	contracttest.RoundTrip[usage.AgentSpan](t, "agent-span")
	contracttest.RoundTrip[usage.AgentSpanAppend](t, "agent-span-append")
	contracttest.RoundTrip[usage.AgentSpanAppendResult](t, "agent-span-append-result")
	contracttest.RoundTrip[usage.AgentSpanRowsPage](t, "agent-span-rows-page")
	contracttest.RoundTrip[usage.AgentSpanReport](t, "agent-span-report")
	contracttest.RoundTrip[usage.AgentSpanPage](t, "agent-span-page")
	contracttest.RoundTrip[usage.AgentTimePage](t, "agent-time-page")
	contracttest.RoundTrip[usage.AgentSpanTieRequest](t, "agent-span-tie-request")
	contracttest.RoundTrip[usage.AgentSpanTieResult](t, "agent-span-tie-result")
	contracttest.RoundTrip[usage.AgentUntiedPage](t, "agent-untied-page")
}

func TestSpanTieGroups(t *testing.T) {
	for _, c := range []struct {
		tie             usage.SpanTie
		inferred, fixed bool
	}{
		{usage.TieTask, false, true}, {usage.TiePrompt, false, true}, {usage.TieLedger, false, true}, {usage.TieSession, false, true}, {usage.TieWorktree, false, true},
		{usage.TieParent, true, false}, {usage.TieEpic, true, false}, {usage.TieAction, true, false}, {usage.TieKeys, true, false},
		{usage.TieCreated, true, false}, {usage.TieOrchestrator, true, false}, {usage.TieCarry, true, false},
		{usage.TieManual, false, true}, {"xyz", false, true}, {"", false, false},
	} {
		if c.tie.Inferred() != c.inferred || c.tie.Fixed() != c.fixed {
			t.Errorf("%q: inferred %v fixed %v", c.tie, c.tie.Inferred(), c.tie.Fixed())
		}
	}
}

func TestAgentTimeSplitAdd(t *testing.T) {
	var s usage.AgentTimeSplit
	for _, k := range []usage.SpanKind{usage.SpanModel, usage.SpanMachine, usage.SpanRemote, usage.SpanYou, usage.SpanTool, usage.SpanSubagent, "nap"} {
		s.Add(k, 10)
	}
	if s != (usage.AgentTimeSplit{Model: 10, Machine: 10, Remote: 10, You: 10, Tool: 10}) || s.Active() != 50 || s.IsZero() || !(usage.AgentTimeSplit{}).IsZero() {
		t.Fatalf("%+v", s)
	}
}

func TestTokenUsageFixtures(t *testing.T) {
	contracttest.RoundTrip[usage.TokenUsage](t, "token-usage")
	contracttest.RoundTrip[usage.TokenUsageAppend](t, "token-usage-append")
	contracttest.RoundTrip[usage.TokenUsageAppendResult](t, "token-usage-append-result")
	contracttest.RoundTrip[usage.TokenUsageRowsPage](t, "token-usage-rows-page")
	contracttest.RoundTrip[usage.TokenUsagePage](t, "token-usage-page")
}

func TestTokenCountsTotal(t *testing.T) {
	c := usage.TokenCounts{Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 4, CacheWrite1h: 5, Reasoning: 6}
	if got := c.Total(); got != 15 {
		t.Fatalf("total %d, want 15", got)
	}
	var sum usage.TokenCounts
	sum.Add(c)
	sum.Add(c)
	if sum != (usage.TokenCounts{Input: 2, Output: 4, CacheRead: 6, CacheWrite5m: 8, CacheWrite1h: 10, Reasoning: 12}) {
		t.Fatalf("sum %+v", sum)
	}
	if c.IsZero() || !(usage.TokenCounts{}).IsZero() {
		t.Fatal("IsZero")
	}
}

func TestUsagePhaseKeepsAnUnknownValue(t *testing.T) {
	var u usage.TokenUsage
	data := []byte(`{"id":"claude:m","at":"2026-12-13T14:02:31Z","machine":"mini","harness":"claude","model":"m","session":"s","phase":"triage","tokens":{"input":0,"output":0,"cacheRead":0,"cacheWrite5m":0,"cacheWrite1h":0,"reasoning":0}}`)
	if err := app.Decode(data, &u); err != nil {
		t.Fatal(err)
	}
	if u.Phase != "triage" {
		t.Fatal(u.Phase)
	}
}
