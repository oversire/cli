package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/prices", "agent prices ls")
	coverRoute("GET /v1/prices/cards/{card}", "agent prices show")
	coverRoute("PUT /v1/prices/cards/{card}", "agent prices set")
	coverRoute("DELETE /v1/prices/cards/{card}", "agent prices card rm")
	coverRoute("GET /v1/agent-accounts/{id}/price", "agent account price")
	coverRoute("PUT /v1/agent-accounts/{id}/price", "agent account price")
}

type priceCall struct {
	method, uri, agent string
	body               string
}

// pricesDaemon is a fake home with cards and the pricing of two accounts.
type pricesDaemon struct {
	mu       sync.Mutex
	calls    []priceCall
	cards    map[string]wire.RateCard
	pricing  map[string]wire.AccountPricing
	page     wire.PricesPage
	view     wire.AccountPriceView
	staleOne bool // the next PUT of a card answers 409
	usedBy   []string
}

func rrow(model, from string, in, out, w5, w1, cr float64) wire.RateRow {
	return wire.RateRow{Model: model, ValidFrom: from, Input: in, Output: out, Write5m: w5, Write1h: w1, CacheRead: cr}
}

func newPricesDaemon() *pricesDaemon {
	return &pricesDaemon{
		cards: map[string]wire.RateCard{"zai": {ID: "zai", Name: "Z.ai", Rows: []wire.RateRow{
			rrow("glm-5.3", "2026-11-01", 1, 3, 1, 1, 0.1), rrow("glm-5.3", "2026-12-10", 2, 4, 2, 2, 0.2), rrow("glm-air", "2026-11-01", 0.5, 1, 0.5, 0.5, 0.05)},
			UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}},
		pricing: map[string]wire.AccountPricing{},
	}
}

func (p *pricesDaemon) last() priceCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[len(p.calls)-1]
}

func (p *pricesDaemon) puts(path string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.calls {
		if c.method == "PUT" && strings.HasPrefix(c.uri, path) {
			n++
		}
	}
	return n
}

func (p *pricesDaemon) gets(path string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.calls {
		if c.method == "GET" && strings.HasPrefix(c.uri, path) {
			n++
		}
	}
	return n
}

func jsonReply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (p *pricesDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var body strings.Builder
	if r.Body != nil {
		var raw json.RawMessage
		if json.NewDecoder(r.Body).Decode(&raw) == nil {
			body.Write(raw)
		}
	}
	p.calls = append(p.calls, priceCall{r.Method, r.URL.RequestURI(), r.Header.Get(server.AgentHeader), body.String()})
	switch {
	case r.URL.Path == "/v1/agent-accounts":
		jsonReply(w, 200, wire.AgentAccountsPage{Defined: []wire.AgentAccountView{
			{Def: wire.AgentAccountDef{ID: "claude:personal"}}, {Def: wire.AgentAccountDef{ID: "claude:zai"}}}})
	case r.URL.Path == "/v1/prices":
		jsonReply(w, 200, p.page)
	case strings.HasPrefix(r.URL.Path, "/v1/prices/cards/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/prices/cards/")
		c, ok := p.cards[id]
		switch r.Method {
		case "GET":
			if !ok {
				jsonReply(w, 404, map[string]string{"error": "No card " + id + "."})
				return
			}
			jsonReply(w, 200, wire.RateCardView{Card: c, Dates: []string{"2026-11-01", "2026-12-10"}, UsedBy: p.usedBy})
		case "PUT":
			if p.staleOne {
				p.staleOne = false
				jsonReply(w, 409, map[string]string{"error": "The card changed after you read it. Read it again."})
				return
			}
			var in wire.RateCard
			json.Unmarshal([]byte(body.String()), &in)
			p.cards[id] = in
			jsonReply(w, 200, wire.RateCardView{Card: in})
		case "DELETE":
			if len(p.usedBy) > 0 {
				jsonReply(w, 409, map[string]string{"error": "The card " + id + " is used by the accounts " + strings.Join(p.usedBy, ", ") + ". Change them first."})
				return
			}
			w.WriteHeader(204)
		}
	case strings.HasSuffix(r.URL.Path, "/price"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/agent-accounts/"), "/price")
		switch r.Method {
		case "GET":
			v := p.view
			v.Account = id
			if pr, ok := p.pricing[id]; ok {
				v.Pricing = pr
			} else if v.Pricing.Kind == "" {
				v.Pricing = wire.AccountPricing{Account: id, Kind: wire.PricingNone}
			}
			jsonReply(w, 200, v)
		case "PUT":
			var in wire.AccountPricing
			json.Unmarshal([]byte(body.String()), &in)
			p.pricing[id] = in
			jsonReply(w, 200, wire.AccountPriceView{Account: id, Pricing: in})
		}
	default:
		http.NotFound(w, r)
	}
}

func newPricesCLI(t *testing.T) (*cli, *pricesDaemon, func(args ...string) (string, error)) {
	c, out, _ := testCLI(t, "")
	c.clock = func() time.Time { return usageNow }
	c.zone, _ = time.LoadLocation("Europe/Berlin")
	d := newPricesDaemon()
	fakeDaemon(t, c, d)
	return c, d, func(args ...string) (string, error) {
		out.Reset()
		err := c.dispatch(context.Background(), append([]string{"agent"}, args...))
		return out.String(), err
	}
}

func f64(v float64) *float64 { return &v }

func TestPricesLs(t *testing.T) {
	_, d, run := newPricesCLI(t)
	since, until := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC)
	d.page = wire.PricesPage{
		Accounts: []wire.AccountPriceView{
			{Account: "claude:personal", Pricing: wire.AccountPricing{Kind: wire.PricingSubscription, Fee: f64(200), RenewDay: func() *int { v := 3; return &v }()},
				Period: wire.AccountPeriod{Since: since, Until: until}, Tokens: 29_800_000_000, Cost: wire.UsageCost{USD: 200, ListUSD: 6610, Provisional: true}, Factor: f64(0.0303)},
			{Account: "claude:zai", Pricing: wire.AccountPricing{Kind: wire.PricingCard, Card: "zai", DiscountPct: f64(20)},
				Period: wire.AccountPeriod{Since: since, Until: until}, Tokens: 1_000_000, Cost: wire.UsageCost{USD: 4.5, ListUSD: 5.6}},
		},
		Cards:    []wire.RateCardView{{Card: d.cards["zai"], Dates: []string{"2026-11-01", "2026-12-10"}, UsedBy: []string{"claude:zai"}}},
		Unpriced: []wire.UnpricedModel{{Model: "gpt-5.5", Tokens: 400_000_000, Accounts: []string{"codex:personal"}}},
	}
	out, err := run("prices", "ls")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ACCOUNT", "PRICING", "EST. COST", "subscription $200/month, renews 3", "$6,610", "≈$200.00", "3.0%", "card zai -20%",
		"CARD", "USED BY", "claude:zai", "2026-12-10 (2 dates)", "⚠ gpt-5.5 has 400M tokens and no price on any card"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if out, err := run("prices", "ls", "--json"); err != nil || !strings.HasPrefix(out, "{") {
		t.Errorf("json: %q %v", out, err)
	}
}

func TestPricesLsLoginRow(t *testing.T) {
	_, d, run := newPricesCLI(t)
	since, until := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	d.page = wire.PricesPage{Accounts: []wire.AccountPriceView{
		{Account: "claude:login", Label: "Claude · login of the Macs", MacLogin: true, Pricing: wire.AccountPricing{Kind: wire.PricingNone},
			Period: wire.AccountPeriod{Since: since, Until: until}, Tokens: 2_400_000_000, Cost: wire.UsageCost{UnpricedTokens: 2_400_000_000},
			ReferenceUSD: f64(1843.2), ReferenceCard: wire.BuiltInCard},
	}}
	out, err := run("prices", "ls")
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Split(out, "\n")[1]
	for _, want := range []string{"claude:login", "not priced", "2.4B", "$1,843"} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %q", want, line)
		}
	}
}

func TestAccountPriceLogin(t *testing.T) {
	_, d, run := newPricesCLI(t)
	if _, err := run("account", "price", "claude:login", "--subscription", "200"); err != nil {
		t.Fatal(err)
	}
	if p := d.pricing["claude:login"]; p.Kind != wire.PricingSubscription || *p.Fee != 200 || d.last().uri != "/v1/agent-accounts/claude:login/price" {
		t.Fatalf("%+v %+v", p, d.last())
	}
	if _, err := run("account", "price", "login", "--none"); exitCode(err) != 2 || !strings.Contains(err.Error(), "claude:login") {
		t.Errorf("bare login: %v", err)
	}
	d.view = wire.AccountPriceView{Label: "Codex · login of the Macs", MacLogin: true, Tokens: 1000, ReferenceUSD: f64(0.5), ReferenceCard: "openai"}
	out, err := run("account", "price", "codex:login")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Account codex:login (Codex · login of the Macs)", "$0.50 (card openai)", "not priced"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

func TestPricesShowAt(t *testing.T) {
	_, d, run := newPricesCLI(t)
	out, err := run("prices", "show", "zai", "--at", "2026-12-09")
	if err != nil || d.last().uri != "/v1/prices/cards/zai?at=2026-12-09" {
		t.Fatalf("%v %s", err, d.last().uri)
	}
	if !strings.Contains(out, "Card zai (Z.ai)") {
		t.Errorf("%s", out)
	}
	out, err = run("prices", "show", "zai")
	if err != nil || d.last().uri != "/v1/prices/cards/zai" || !strings.Contains(out, "2026-12-10") || strings.Contains(out, "2026-11-01  1 ") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := run("prices", "show", "zai", "--at", "soon"); exitCode(err) != 2 {
		t.Errorf("bad date: %v", err)
	}
}

func sentCard(t *testing.T, d *pricesDaemon) wire.RateCard {
	t.Helper()
	var c wire.RateCard
	if err := json.Unmarshal([]byte(d.last().body), &c); err != nil || d.last().method != "PUT" {
		t.Fatalf("last call %+v %v", d.last(), err)
	}
	return c
}

func TestPricesSetEditsLatestRow(t *testing.T) {
	_, d, run := newPricesCLI(t)
	if _, err := run("prices", "set", "zai", "glm-5.3", "--output", "18"); err != nil {
		t.Fatal(err)
	}
	c := sentCard(t, d)
	if len(c.Rows) != 3 || c.Rows[1].Output != 18 || c.Rows[1].Input != 2 || c.Rows[0].Output != 3 || c.Rows[2].Output != 1 {
		t.Fatalf("%+v", c.Rows)
	}
	if !c.UpdatedAt.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("updatedAt = %v", c.UpdatedAt)
	}
	if _, err := run("prices", "set", "zai", "glm-5.3"); exitCode(err) != 2 {
		t.Errorf("no flag: %v", err)
	}
}

func TestPricesSetNewModelNeedsAll(t *testing.T) {
	_, d, run := newPricesCLI(t)
	_, err := run("prices", "set", "zai", "glm-6", "--input", "1")
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "--output, --write-5m, --write-1h, --cache-read") {
		t.Fatalf("%v", err)
	}
	if d.puts("/v1/prices/cards/zai") != 0 {
		t.Error("a PUT was sent")
	}
	if _, err := run("prices", "set", "zai", "glm-6", "--input", "1", "--output", "2", "--write-5m", "1", "--write-1h", "1", "--cache-read", "0.1"); err != nil {
		t.Fatal(err)
	}
	c := sentCard(t, d)
	if n := len(c.Rows); n != 4 || c.Rows[3].Model != "glm-6" || c.Rows[3].ValidFrom != "2026-12-10" {
		t.Fatalf("%+v", c.Rows)
	}
}

func TestPricesSetFromNewDate(t *testing.T) {
	_, d, run := newPricesCLI(t)
	if _, err := run("prices", "set", "zai", "glm-air", "--from", "2027-01-01", "--input", "1", "--output", "1", "--write-5m", "1", "--write-1h", "1", "--cache-read", "1", "--note", "new"); err != nil {
		t.Fatal(err)
	}
	c := sentCard(t, d)
	if len(c.Rows) != 4 || c.Rows[2].ValidFrom != "2026-11-01" || c.Rows[3].ValidFrom != "2027-01-01" || c.Rows[3].Note != "new" {
		t.Fatalf("%+v", c.Rows)
	}
}

func TestPricesSetRetryOnStale(t *testing.T) {
	_, d, run := newPricesCLI(t)
	d.staleOne = true
	if _, err := run("prices", "set", "zai", "glm-5.3", "--input", "9"); err != nil {
		t.Fatal(err)
	}
	if d.gets("/v1/prices/cards/zai") != 2 || d.puts("/v1/prices/cards/zai") != 2 {
		t.Fatalf("%+v", d.calls)
	}
}

func TestPricesSetUnknownCard(t *testing.T) {
	_, _, run := newPricesCLI(t)
	if _, err := run("prices", "set", "nope", "m", "--input", "1"); err == nil || !strings.Contains(err.Error(), "card add") || exitCode(err) != -1 {
		t.Fatalf("%v", err)
	}
}

func TestPricesRmFrom(t *testing.T) {
	_, d, run := newPricesCLI(t)
	if _, err := run("prices", "rm", "zai", "glm-5.3", "--from", "2026-12-10"); err != nil {
		t.Fatal(err)
	}
	if c := sentCard(t, d); len(c.Rows) != 2 || c.Rows[0].ValidFrom != "2026-11-01" {
		t.Fatalf("%+v", c.Rows)
	}
	puts := d.puts("/v1/prices/cards/zai")
	if _, err := run("prices", "rm", "zai", "glm-5.3", "--from", "2030-01-01"); err == nil || exitCode(err) != -1 || d.puts("/v1/prices/cards/zai") != puts {
		t.Fatalf("no row: %v", err)
	}
	if _, err := run("prices", "rm", "zai", "glm-5.3"); err != nil {
		t.Fatal(err)
	}
	if c := sentCard(t, d); len(c.Rows) != 1 || c.Rows[0].Model != "glm-air" {
		t.Fatalf("%+v", c.Rows)
	}
}

func TestPricesImportExportRoundTrip(t *testing.T) {
	c, d, run := newPricesCLI(t)
	out, err := run("prices", "export", "zai")
	if err != nil || !strings.Contains(out, "\n  \"id\": \"zai\"") || strings.Contains(out, "updatedBy") {
		t.Fatalf("%v\n%s", err, out)
	}
	c.in = strings.NewReader(out)
	if _, err := run("prices", "import", "zai", "-"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.last().uri, "via=import") {
		t.Errorf("uri %s", d.last().uri)
	}
	got, want := sentCard(t, d), d.cards["zai"]
	if len(got.Rows) != 3 || got.Rows[1] != want.Rows[1] {
		t.Fatalf("%+v", got.Rows)
	}
	c.in = strings.NewReader(`{"id":"other","name":"x","rows":[]}`)
	puts := d.puts("/v1/prices/cards/")
	if _, err := run("prices", "import", "zai", "-"); exitCode(err) != 2 || d.puts("/v1/prices/cards/") != puts {
		t.Fatalf("other id: %v", err)
	}
}

func TestPricesImportNewCard(t *testing.T) {
	c, d, run := newPricesCLI(t)
	c.in = strings.NewReader(`{"name":"Router","rows":[{"model":"m","validFrom":"2026-12-01","input":1,"output":1,"write5m":1,"write1h":1,"cacheRead":1}]}`)
	if _, err := run("prices", "import", "router", "-"); err != nil {
		t.Fatal(err)
	}
	if got := sentCard(t, d); got.ID != "router" || len(got.Rows) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestPricesImportChecksFirst(t *testing.T) {
	c, d, run := newPricesCLI(t)
	c.in = strings.NewReader(`{"name":"Z","rows":[
		{"model":"m","validFrom":"2026-12-01","input":1,"output":1,"write5m":1,"write1h":1,"cacheRead":1},
		{"model":"m","validFrom":"2026-12-01","input":2,"output":1,"write5m":1,"write1h":1,"cacheRead":1}]}`)
	if _, err := run("prices", "import", "zai", "-"); exitCode(err) != -1 || err == nil || len(d.calls) != 0 {
		t.Fatalf("%v %d calls", err, len(d.calls))
	}
}

func TestCardAddCopy(t *testing.T) {
	_, d, run := newPricesCLI(t)
	if _, err := run("prices", "card", "add", "zai2", "--name", "Z.ai 2", "--copy", "zai", "--discount", "15"); err != nil {
		t.Fatal(err)
	}
	c := sentCard(t, d)
	if c.ID != "zai2" || c.Name != "Z.ai 2" || len(c.Rows) != 3 || c.DiscountPct == nil || *c.DiscountPct != 15 {
		t.Fatalf("%+v", c)
	}
	if _, err := run("prices", "card", "add", "zai", "--name", "x"); err == nil || exitCode(err) != -1 {
		t.Errorf("existing: %v", err)
	}
	if _, err := run("prices", "card", "add", "fresh"); exitCode(err) != 2 {
		t.Errorf("no name: %v", err)
	}
	if _, err := run("prices", "card", "add", "fresh", "--name", "Fresh"); err != nil {
		t.Fatal(err)
	}
	if c := sentCard(t, d); len(c.Rows) != 0 || c.Rows == nil {
		t.Errorf("empty card: %+v", c)
	}
}

func TestCardSet(t *testing.T) {
	_, d, run := newPricesCLI(t)
	if _, err := run("prices", "card", "set", "zai", "--discount", "none", "--provider", "Zhipu"); err != nil {
		t.Fatal(err)
	}
	if c := sentCard(t, d); c.DiscountPct != nil || c.Provider != "Zhipu" {
		t.Fatalf("%+v", c)
	}
	if _, err := run("prices", "card", "set", "zai"); exitCode(err) != 2 {
		t.Errorf("no flag: %v", err)
	}
}

func TestCardRmInUse(t *testing.T) {
	_, d, run := newPricesCLI(t)
	d.usedBy = []string{"claude:zai"}
	_, err := run("prices", "card", "rm", "zai")
	if err == nil || exitCode(err) != -1 || !strings.Contains(err.Error(), "claude:zai") {
		t.Fatalf("%v", err)
	}
	d.usedBy = nil
	if out, err := run("prices", "card", "rm", "zai"); err != nil || !strings.Contains(out, "removed") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestCardRmHumanOnly(t *testing.T) {
	c, d, run := newPricesCLI(t)
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "s1"
		}
		return ""
	}
	if _, err := run("prices", "card", "rm", "zai"); err == nil || !strings.Contains(err.Error(), "An agent cannot run") || len(d.calls) != 0 {
		t.Fatalf("%v %d", err, len(d.calls))
	}
}

func TestAccountPriceSubscription(t *testing.T) {
	_, d, run := newPricesCLI(t)
	if _, err := run("account", "price", "personal", "--subscription", "200", "--renews", "3"); err != nil {
		t.Fatal(err)
	}
	p := d.pricing["claude:personal"]
	if p.Kind != wire.PricingSubscription || p.Fee == nil || *p.Fee != 200 || p.RenewDay == nil || *p.RenewDay != 3 || p.Period != "" || p.WeighCard != "" {
		t.Fatalf("%+v", p)
	}
	if _, err := run("account", "price", "claude:personal", "--subscription", "2000", "--period", "yearly", "--renews", "03-14", "--weigh", "zai"); err != nil {
		t.Fatal(err)
	}
	p = d.pricing["claude:personal"]
	if p.Period != wire.PeriodYearly || p.RenewMonth == nil || *p.RenewMonth != 3 || *p.RenewDay != 14 || p.WeighCard != "zai" {
		t.Fatalf("%+v", p)
	}
	if _, err := run("account", "price", "claude:personal", "--subscription", "100"); err != nil {
		t.Fatal(err)
	}
	if p = d.pricing["claude:personal"]; p.WeighCard != "zai" || p.Period != wire.PeriodYearly || *p.Fee != 100 {
		t.Fatalf("kept: %+v", p)
	}
	if _, err := run("account", "price", "claude:personal", "--subscription", "100", "--renews", "03-14", "--period", "monthly"); exitCode(err) != 2 {
		t.Errorf("monthly MM-DD: %v", err)
	}
}

func TestAccountPriceCardAndNone(t *testing.T) {
	_, d, run := newPricesCLI(t)
	if _, err := run("account", "price", "zai", "--card", "zai", "--discount", "20"); err != nil {
		t.Fatal(err)
	}
	if p := d.pricing["claude:zai"]; p.Kind != wire.PricingCard || p.Card != "zai" || p.DiscountPct == nil || *p.DiscountPct != 20 || p.Fee != nil {
		t.Fatalf("%+v", p)
	}
	if _, err := run("account", "price", "zai", "--none"); err != nil {
		t.Fatal(err)
	}
	if p := d.pricing["claude:zai"]; p.Kind != wire.PricingNone || p.Card != "" || p.DiscountPct != nil {
		t.Fatalf("%+v", p)
	}
	for _, args := range [][]string{
		{"account", "price", "zai", "--card", "zai", "--subscription", "5"}, {"account", "price", "zai", "--none", "--card", "zai"},
		{"account", "price", "zai", "--weigh", "zai"}, {"account", "price", "zai", "--card", "zai", "--period", "yearly"},
		{"account", "price", "zai", "--subscription", "5", "--discount", "5"}, {"account", "price", "zai", "--card", "zai", "--discount", "200"},
		{"account", "price"},
	} {
		if _, err := run(args...); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestAccountPriceShowMath(t *testing.T) {
	_, d, run := newPricesCLI(t)
	d.pricing["claude:personal"] = wire.AccountPricing{Account: "claude:personal", Kind: wire.PricingSubscription, Fee: f64(200), RenewDay: func() *int { v := 3; return &v }()}
	d.view = wire.AccountPriceView{Label: "Claude · Personal",
		Period: wire.AccountPeriod{Since: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), Until: time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC)}, Tokens: 29_800_000_000,
		Cost: wire.UsageCost{USD: 200, ListUSD: 6610, Provisional: true}, Factor: f64(0.0303), WeighedUSD: f64(6610),
		Example: &wire.CostExample{Item: "OVERSIRE-859", ListUSD: 6.59, USD: 0.2}}
	out, err := run("account", "price", "personal")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"subscription $200/month, renews 3, weighed with anthropic-api", "Dec 3 to Jan 3 (open)", "29.8B",
		"List value $6,610 · fee $200.00 · factor × 0.030 · OVERSIRE-859 $6.59 → ≈ $0.20"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if d.last().method != "GET" {
		t.Errorf("a no-flag call wrote")
	}
}

func TestAccountPriceAgentAllowed(t *testing.T) {
	c, d, run := newPricesCLI(t)
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "s1"
		}
		return ""
	}
	if _, err := run("account", "price", "claude:zai", "--none"); err != nil {
		t.Fatal(err)
	}
	if d.last().agent != "claude/s1" || d.last().method != "PUT" {
		t.Fatalf("%+v", d.last())
	}
	if _, err := run("prices", "set", "zai", "glm-5.3", "--input", "3"); err != nil || d.last().agent != "claude/s1" {
		t.Fatalf("%v %+v", err, d.last())
	}
}

func TestPricesOldHome(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, http.NotFoundHandler())
	for _, args := range [][]string{{"agent", "prices", "ls"}, {"agent", "prices", "show", "zai"}} {
		err := c.dispatch(context.Background(), args)
		if err == nil || !strings.Contains(err.Error(), "The home daemon does not keep prices. Update it: oversire update") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestUsageCostColumns(t *testing.T) {
	_, d, run := newUsageCLI(t, wire.TokenUsagePage{})
	d.page = usagePage()
	d.page.Total.Cost = &wire.UsageCost{USD: 6.59, ListUSD: 7000, Provisional: true}
	d.page.Groups[0].Cost = &wire.UsageCost{USD: 0.2, ListUSD: 6.59, Provisional: true}
	d.page.Groups[1].Cost = &wire.UsageCost{UnpricedTokens: 1_200_000}
	out, err := run("agent", "usage", "--cost")
	if err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "by=agent&cost=1&tz=Europe/Berlin")
	for _, want := range []string{"TOTAL  LIST", "EST. COST", "$6.59", "≈$0.20", "1.2M not priced", "$7,000"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	out, _ = run("agent", "usage")
	if strings.Contains(out, "LIST") || strings.Contains(out, "$") {
		t.Errorf("cost shows without --cost:\n%s", out)
	}
	if q := d.last(t); q.Has("cost") {
		t.Errorf("query has cost: %v", q)
	}
}

func TestUsageCostOldHome(t *testing.T) {
	c, d, run := newUsageCLI(t, usagePage())
	var errOut strings.Builder
	c.errOut = &errOut
	out, err := run("agent", "usage", "--cost")
	if err != nil || strings.Contains(out, "LIST") || !strings.Contains(errOut.String(), "The home daemon does not price usage. Update it: oversire update") {
		t.Fatalf("%v\n%s\n%s", err, out, errOut.String())
	}
	_ = d
}
