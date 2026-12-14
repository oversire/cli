package wire

import (
	"strings"
	"testing"
)

func TestPricesFixtures(t *testing.T) {
	roundTrip[RateCard](t, "rate-card")
	roundTrip[AccountPricing](t, "account-pricing")
	roundTrip[UsageCost](t, "usage-cost")
	roundTrip[RateCardView](t, "rate-card-view")
	roundTrip[AccountPriceView](t, "account-price-view")
	roundTrip[AgentPriceView](t, "agent-price-view")
	roundTrip[PricesPage](t, "prices-page")
}

func TestFixturesPassTheirChecks(t *testing.T) {
	for name, data := range fixtures(t, "rate-card") {
		var c RateCard
		if err := Decode(data, &c); err != nil {
			t.Fatal(name, err)
		}
		if err := c.Check(); err != nil {
			t.Errorf("rate-card/%s: %v", name, err)
		}
	}
	for name, data := range fixtures(t, "account-pricing") {
		var p AccountPricing
		if err := Decode(data, &p); err != nil {
			t.Fatal(name, err)
		}
		if err := p.Check(); err != nil {
			t.Errorf("account-pricing/%s: %v", name, err)
		}
	}
}

func rateRow(model, day string, input float64) RateRow {
	return RateRow{Model: model, ValidFrom: day, Input: input, Output: 10, Write5m: 2.5, Write1h: 4, CacheRead: 0.1}
}

func TestRateCardCheck(t *testing.T) {
	card := func(edit func(*RateCard)) RateCard {
		c := RateCard{ID: "zai", Name: "Z.ai", BaseModel: "glm-5.3", Rows: []RateRow{rateRow("glm-5.3", "2026-11-01", 2)}}
		edit(&c)
		return c
	}
	pct := func(v float64) *float64 { return &v }
	if p := card(func(*RateCard) {}).Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	for name, edit := range map[string]func(*RateCard){
		"bad id":         func(c *RateCard) { c.ID = "Z ai" },
		"empty name":     func(c *RateCard) { c.Name = "" },
		"negative price": func(c *RateCard) { c.Rows = []RateRow{rateRow("glm-5.3", "2026-11-01", -1)} },
		"7 decimals":     func(c *RateCard) { c.Rows = []RateRow{rateRow("glm-5.3", "2026-11-01", 0.1234567)} },
		"base no row":    func(c *RateCard) { c.BaseModel = "glm-9" },
		"discount":       func(c *RateCard) { c.DiscountPct = pct(101) },
		"bad day":        func(c *RateCard) { c.Rows = []RateRow{rateRow("glm-5.3", "2026-13-01", 2)} },
	} {
		if p := card(edit).Problems(); len(p) != 1 {
			t.Errorf("%s: %v", name, p)
		}
	}
	if p := card(func(c *RateCard) { c.Rows = []RateRow{rateRow("glm-5.3", "2026-11-01", 0.125)} }).Problems(); len(p) != 0 {
		t.Errorf("0.125: %v", p)
	}
	dup := card(func(c *RateCard) {
		c.BaseModel = ""
		c.Rows = []RateRow{rateRow("claude-opus-5-5", "2026-11-01", 4), rateRow("claude-opus-5-5-20261101", "2026-11-01", 4)}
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
	sub := AccountPricing{Account: "claude:personal", Kind: PricingSubscription, Fee: f(200), RenewDay: i(3)}
	for name, c := range map[string]struct {
		p    AccountPricing
		want []string
	}{
		"subscription":     {sub, nil},
		"no fee":           {AccountPricing{Account: "claude:personal", Kind: PricingSubscription}, []string{"A subscription needs a fee."}},
		"zero fee":         {AccountPricing{Account: "claude:personal", Kind: PricingSubscription, Fee: f(0)}, []string{"The fee is a number above 0 and at most 100000, with at most 6 decimals."}},
		"discount on sub":  {withPricing(sub, func(p *AccountPricing) { p.DiscountPct = f(10) }), []string{"discountPct is only for the kind card."}},
		"month on monthly": {withPricing(sub, func(p *AccountPricing) { p.RenewMonth = i(3) }), []string{"renewMonth is only for the period yearly."}},
		"yearly":           {withPricing(sub, func(p *AccountPricing) { p.Period, p.RenewMonth = PeriodYearly, i(3) }), nil},
		"card no card":     {AccountPricing{Account: "claude:zai", Kind: PricingCard}, []string{"A rate card account needs a card."}},
		"card with fee":    {AccountPricing{Account: "claude:zai", Kind: PricingCard, Card: "zai", Fee: f(5)}, []string{"fee is only for the kind subscription."}},
		"card":             {AccountPricing{Account: "claude:zai", Kind: PricingCard, Card: "zai", DiscountPct: f(20)}, nil},
		"none":             {AccountPricing{Account: "claude:btd", Kind: PricingNone}, nil},
		"none with field":  {AccountPricing{Account: "claude:btd", Kind: PricingNone, DiscountPct: f(5)}, []string{"discountPct is not for the kind none."}},
		"bad account":      {AccountPricing{Account: "claude", Kind: PricingNone}, []string{"The account id is <harness>:<name>, for example claude:btd."}},
		"bad kind":         {AccountPricing{Account: "claude:btd", Kind: "free"}, []string{"The kind is subscription, card or none."}},
	} {
		got := c.p.Problems()
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func withPricing(p AccountPricing, edit func(*AccountPricing)) AccountPricing {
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
		if got := NormalModel(id); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
}
