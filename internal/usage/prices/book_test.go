package prices

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

type fakeEvents struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (f *fakeEvents) AddFor(_ context.Context, _ session.DaemonSession, d event.Draft) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, d)
}

// take gives the rows and checks each one against the event catalog.
func (f *fakeEvents) take(t *testing.T) []event.Draft {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := f.rows
	f.rows = nil
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string            `json:"kind"`
			ActorTypes []event.ActorType `json:"actorTypes"`
			Payload    struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"payload"`
		} `json:"kinds"`
	}
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatal(err)
	}
	for _, d := range rows {
		var got map[string]any
		if err := json.Unmarshal(d.Payload, &got); err != nil {
			t.Fatalf("payload %s", d.Payload)
		}
		for _, k := range cat.Kinds {
			if k.Kind != d.Kind {
				continue
			}
			if !slices.Contains(k.ActorTypes, d.ActorType) {
				t.Errorf("%s: actor type %s", d.Kind, d.ActorType)
			}
			for name := range got {
				if _, ok := k.Payload.Properties[name]; !ok {
					t.Errorf("%s: payload has %s, which the catalog does not have", d.Kind, name)
				}
			}
			for _, name := range k.Payload.Required {
				if _, ok := got[name]; !ok {
					t.Errorf("%s: payload has no %s", d.Kind, name)
				}
			}
		}
	}
	return rows
}

type fakeAccounts []agent.AgentAccountView

func (f fakeAccounts) List() ([]agent.AgentAccountView, error) { return f, nil }

type fakeAgents []agent.AgentView

func (f fakeAgents) List() ([]agent.AgentView, error) { return f, nil }

type bookFixture struct {
	book   *Book
	log    *fleet.Records
	events *fakeEvents
	usage  *fakeUsage
	now    time.Time
	zone   *time.Location
	agents fakeAgents
}

var person = event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}

func acct(id string) agent.AgentAccountView {
	h, _, _ := strings.Cut(id, ":")
	return agent.AgentAccountView{Def: agent.AgentAccountDef{ID: id, Harness: h, Env: []agent.AgentEnvVar{}}}
}

func newBook(t *testing.T, accounts ...string) *bookFixture {
	t.Helper()
	f := &bookFixture{events: &fakeEvents{}, usage: &fakeUsage{}, zone: berlin(t)}
	f.now = day("2026-12-14 12:00", f.zone)
	log, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), fleet.Shapes{}, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	f.log = log
	var views fakeAccounts
	for _, a := range accounts {
		views = append(views, acct(a))
	}
	f.book = NewBook(log, views, agentList{f}, f.usage, nil, f.events, func() *time.Location { return f.zone },
		func() time.Time { return f.now }, func() string { return "dev-home" })
	return f
}

// agentList makes the agent source read f.agents at each call.
type agentList struct{ f *bookFixture }

func (a agentList) List() ([]agent.AgentView, error) { return a.f.agents, nil }

func TestBuiltInOverrideAndReset(t *testing.T) {
	f := newBook(t)
	ctx := context.Background()
	v, err := f.book.Card(ctx, usage.BuiltInCard, nil)
	if err != nil || !v.BuiltIn || v.Edited {
		t.Fatalf("%+v %v", v, err)
	}
	edited := AnthropicAPI()
	edited.Rows = []usage.RateRow{row("claude-opus-5-5", "2026-11-01", 9), row("claude-sonnet-5-5", "2026-11-01", 2)}
	if v, err = f.book.PutCard(ctx, edited, "", person); err != nil || !v.Edited || v.Card.Rows[0].Input != 9 || len(v.Card.Rows) != 2 {
		t.Fatalf("%+v %v", v, err)
	}
	f.events.take(t)
	if err := f.book.RemoveCard(ctx, usage.BuiltInCard, person); err != nil {
		t.Fatal(err)
	}
	if v, _ = f.book.Card(ctx, usage.BuiltInCard, nil); v.Edited || len(v.Card.Rows) != 4 {
		t.Errorf("not reset: %+v", v)
	}
	rows := f.events.take(t)
	if len(rows) != 1 || !strings.Contains(string(rows[0].Payload), `"reset"`) {
		t.Errorf("rows = %+v", rows)
	}
	if err := f.book.RemoveCard(ctx, usage.BuiltInCard, person); !app.NotFound.Of(err) {
		t.Errorf("a second reset: %v", err)
	}
}

func TestPutCardEvent(t *testing.T) {
	f := newBook(t)
	ctx := context.Background()
	z := zaiCard(t)
	if _, err := f.book.PutCard(ctx, z, "", person); err != nil {
		t.Fatal(err)
	}
	if rows := f.events.take(t); len(rows) != 1 || !strings.Contains(string(rows[0].Payload), `"created"`) {
		t.Fatalf("created: %+v", rows)
	}
	z.Rows = []usage.RateRow{{Model: "glm-5.3", ValidFrom: "2026-11-01", Input: 111, Output: 222}, row("glm-5.3-air", "2026-11-01", 321), row("keep", "2026-11-01", 5)}
	if _, err := f.book.PutCard(ctx, z, "", person); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Minute)
	z.Rows = []usage.RateRow{{Model: "glm-5.3", ValidFrom: "2026-11-01", Input: 112, Output: 223}, row("glm-5.3-air", "2026-11-01", 322), row("keep", "2026-11-01", 5)}
	f.events.take(t)
	if _, err := f.book.PutCard(ctx, z, "", person); err != nil {
		t.Fatal(err)
	}
	rows := f.events.take(t)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	var pl struct {
		Models []string `json:"models"`
		Action string   `json:"action"`
	}
	if err := json.Unmarshal(rows[0].Payload, &pl); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pl.Models, []string{"glm-5.3", "glm-5.3-air"}) || pl.Action != "saved" {
		t.Errorf("payload = %s", rows[0].Payload)
	}
	for _, n := range []string{"112", "223", "322"} {
		if strings.Contains(rows[0].Summary, n) {
			t.Errorf("the summary has a rate: %s", rows[0].Summary)
		}
	}
	if rows[0].ID != "price:card:zai:"+itoa(f.now.UnixMilli()) {
		t.Errorf("id = %s", rows[0].ID)
	}
	// The same body again writes nothing.
	if _, err := f.book.PutCard(ctx, z, "", person); err != nil {
		t.Fatal(err)
	}
	if rows := f.events.take(t); len(rows) != 0 {
		t.Errorf("a repeat wrote %+v", rows)
	}
	z.Rows = z.Rows[:1]
	if _, err := f.book.PutCard(ctx, z, "import", person); err != nil {
		t.Fatal(err)
	}
	if rows := f.events.take(t); len(rows) != 1 || !strings.Contains(string(rows[0].Payload), `"imported"`) {
		t.Errorf("import: %+v", rows)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestPutCardStale(t *testing.T) {
	f := newBook(t)
	ctx := context.Background()
	z := zaiCard(t)
	if _, err := f.book.PutCard(ctx, z, "", person); err != nil {
		t.Fatal(err)
	}
	z.UpdatedAt = f.now.Add(-time.Hour)
	z.Name = "Other"
	if _, err := f.book.PutCard(ctx, z, "", person); !app.Conflict.Of(err) {
		t.Errorf("err = %v", err)
	}
	z.UpdatedAt = time.Time{}
	z.ID = "BAD"
	if _, err := f.book.PutCard(ctx, z, "", person); !app.Invalid.Of(err) {
		t.Errorf("err = %v", err)
	}
}

func TestRemoveCardInUse(t *testing.T) {
	f := newBook(t, "claude:zai", "claude:personal")
	ctx := context.Background()
	if _, err := f.book.PutCard(ctx, zaiCard(t), "", person); err != nil {
		t.Fatal(err)
	}
	other := zaiCard(t)
	other.ID = "weigh"
	if _, err := f.book.PutCard(ctx, other, "", person); err != nil {
		t.Fatal(err)
	}
	if _, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard, Card: "zai"}, person); err != nil {
		t.Fatal(err)
	}
	fee := 200.0
	if _, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "claude:personal", Kind: usage.PricingSubscription, Fee: &fee, WeighCard: "weigh"}, person); err != nil {
		t.Fatal(err)
	}
	f.events.take(t)
	for card, account := range map[string]string{"zai": "claude:zai", "weigh": "claude:personal"} {
		err := f.book.RemoveCard(ctx, card, person)
		if !app.Conflict.Of(err) || !strings.Contains(err.Error(), account) {
			t.Errorf("%s: %v", card, err)
		}
	}
	if _, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingNone}, person); err != nil {
		t.Fatal(err)
	}
	if err := f.book.RemoveCard(ctx, "zai", person); err != nil {
		t.Fatal(err)
	}
	if err := f.book.RemoveCard(ctx, "zai", person); !app.NotFound.Of(err) {
		t.Errorf("err = %v", err)
	}
}

func TestPutPricingChecks(t *testing.T) {
	f := newBook(t, "claude:zai")
	ctx := context.Background()
	if _, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "claude:nobody", Kind: usage.PricingNone}, person); !app.NotFound.Of(err) {
		t.Errorf("unknown account: %v", err)
	}
	if _, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard, Card: "nope"}, person); !app.Invalid.Of(err) {
		t.Errorf("unknown card: %v", err)
	}
	if _, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingCard}, person); !app.Invalid.Of(err) {
		t.Errorf("no card: %v", err)
	}
	if rows := f.events.take(t); len(rows) != 0 {
		t.Errorf("rows = %+v", rows)
	}
	fee := 200.0
	p := usage.AccountPricing{Account: "claude:zai", Kind: usage.PricingSubscription, Fee: &fee}
	if _, err := f.book.PutPricing(ctx, p, event.Actor{Type: event.ActorAgent, Name: "claude-max", Via: "cli@mbp"}); err != nil {
		t.Fatal(err)
	}
	fee = 250
	if _, err := f.book.PutPricing(ctx, p, person); err != nil {
		t.Fatal(err)
	}
	rows := f.events.take(t)
	if len(rows) != 2 || !strings.Contains(string(rows[0].Payload), `"created"`) || !strings.Contains(string(rows[1].Payload), `"fee"`) ||
		strings.Contains(string(rows[1].Payload), "250") || strings.Contains(rows[1].Summary, "250") || rows[0].Actor != "claude-max" {
		t.Errorf("rows = %+v", rows)
	}
	if _, err := f.book.PutPricing(ctx, p, person); err != nil {
		t.Fatal(err)
	}
	if rows := f.events.take(t); len(rows) != 0 {
		t.Errorf("a repeat wrote %+v", rows)
	}
}

func TestForgetAccountRemovesPricing(t *testing.T) {
	f := newBook(t, "claude:btd")
	ctx := context.Background()
	if _, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "claude:btd", Kind: usage.PricingNone}, person); err != nil {
		t.Fatal(err)
	}
	f.events.take(t)
	f.book.Forget([]fleet.StoreOp{{Collection: "agents", ID: "claude:btd", Op: fleet.StoreDelete}})
	f.book.Forget([]fleet.StoreOp{{Collection: agent.CollectionAgentAccounts, ID: "claude:btd", Op: fleet.StorePut}})
	if _, ok, _ := f.log.Record(usage.CollectionAgentPrices, "claude:btd"); !ok || len(f.events.take(t)) != 0 {
		t.Fatal("Forget acted on another collection")
	}
	f.book.Forget([]fleet.StoreOp{{Collection: agent.CollectionAgentAccounts, ID: "claude:btd", Op: fleet.StoreDelete}})
	if _, ok, _ := f.log.Record(usage.CollectionAgentPrices, "claude:btd"); ok {
		t.Error("the pricing stays")
	}
	rows := f.events.take(t)
	if len(rows) != 1 || rows[0].ActorType != event.ActorSystem || !strings.Contains(string(rows[0].Payload), "account-removed") ||
		rows[0].ID != "price:account:claude:btd:"+itoa(f.now.UnixMilli()) {
		t.Errorf("rows = %+v", rows)
	}
	f.book.Forget([]fleet.StoreOp{{Collection: agent.CollectionAgentAccounts, ID: "claude:btd", Op: fleet.StoreDelete}})
	if rows := f.events.take(t); len(rows) != 0 {
		t.Errorf("an account with no pricing wrote %+v", rows)
	}
}

func TestPageBoard(t *testing.T) {
	f := newBook(t, "claude:personal", "claude:btd", "codex:personal", "claude:zai", "claude:zai-2", "claude:ocral")
	ctx := context.Background()
	z := f.zone
	f.usage.cells = []usage.UsageCell{
		cell("claude:personal", "claude-opus-5-5", "OVERSIRE-859", "2026-12-10 10:00", z, out(329_500)),
		cell("claude:personal", "claude-opus-5-5", "OVERSIRE-860", "2026-12-11 10:00", z, out(100_000_000)),
		cell("claude:personal", "claude-opus-5-5", "", "2026-12-11 11:00", z, out(230_170_500)),
		cell("claude:btd", "claude-opus-5-5", "BTD-212", "2026-12-10 10:00", z, out(205_000)),
		cell("claude:btd", "claude-opus-5-5", "BTD-300", "2026-12-10 10:00", z, out(164_795_000)),
		cell("codex:personal", "gpt-5.5-codex", "OVERSIRE-871", "2026-12-10 10:00", z, usage.TokenCounts{Input: 1_000_000}),
		cell("codex:personal", "gpt-5.5-codex", "OVERSIRE-872", "2026-12-10 10:00", z, usage.TokenCounts{Input: 5_000_000}),
		cell("claude:zai", "glm-5.3", "OVERSIRE-1", "2026-12-10 10:00", z, usage.TokenCounts{Input: 1_000_000}),
		cell("claude:ocral", "mystery-model-1", "X-1", "2026-12-10 10:00", z, out(1000)),
	}
	f.agents = fakeAgents{
		{Def: agent.AgentDef{Name: "claude-max", Model: "opus", Account: "claude:personal"}},
		{Def: agent.AgentDef{Name: "glm", Model: "glm-5.3", Account: "claude:zai"}},
		{Def: agent.AgentDef{Name: "intake"}},
	}
	if _, err := f.book.PutCard(ctx, zaiCard(t), "", person); err != nil {
		t.Fatal(err)
	}
	fee1, fee2, fee3, disc := 200.0, 150.0, 20.0, 20.0
	three := 3
	for _, p := range []usage.AccountPricing{
		{Account: "claude:personal", Kind: usage.PricingSubscription, Fee: &fee1, RenewDay: &three},
		{Account: "claude:btd", Kind: usage.PricingSubscription, Fee: &fee2, RenewDay: &three},
		{Account: "codex:personal", Kind: usage.PricingSubscription, Fee: &fee3, RenewDay: &three},
		{Account: "claude:zai", Kind: usage.PricingCard, Card: "zai", DiscountPct: &disc},
		{Account: "claude:zai-2", Kind: usage.PricingCard, Card: "zai"},
	} {
		if _, err := f.book.PutPricing(ctx, p, person); err != nil {
			t.Fatal(err)
		}
	}
	page, err := f.book.Page(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Accounts) != 6 || page.TZ != "Europe/Berlin" || len(page.Cards) != 2 || page.Cards[0].Card.ID != usage.BuiltInCard {
		t.Fatalf("page = %+v", page)
	}
	pers, btd := page.Accounts[0], page.Accounts[1]
	near(t, "personal factor", *pers.Factor, 0.030257, 1e-9)
	near(t, "btd factor", *btd.Factor, 0.045455, 1e-9)
	if pers.Example == nil || pers.Example.Item != "OVERSIRE-860" {
		t.Errorf("example = %+v", pers.Example)
	}
	if pers.Cost.USD != 200 || !pers.Cost.Provisional || pers.Period.Ended || pers.Tokens != 330_500_000 {
		t.Errorf("personal = %+v", pers)
	}
	cx := page.Accounts[2]
	if cx.Example == nil || cx.Example.Item != "OVERSIRE-872" || cx.Cost.ListUSD != 0 || !slices.Equal(cx.Cost.UnpricedModels, []string{"gpt-5.5-codex"}) {
		t.Errorf("codex = %+v", cx)
	}
	zai := page.Accounts[3]
	near(t, "zai usd", zai.Cost.USD, 100*0.9*0.8, 1e-6)
	if zai.Cost.Provisional || zai.Factor != nil {
		t.Errorf("zai = %+v", zai)
	}
	if ocral := page.Accounts[5]; ocral.Pricing.Kind != usage.PricingNone || ocral.Cost.UnpricedTokens != 1000 || ocral.Example != nil {
		t.Errorf("ocral = %+v", ocral)
	}
	if len(page.Unpriced) != 2 || page.Unpriced[0].Model != "gpt-5.5-codex" || page.Unpriced[0].Tokens != 6_000_000 ||
		!slices.Equal(page.Unpriced[1].Accounts, []string{"claude:ocral"}) {
		t.Errorf("unpriced = %+v", page.Unpriced)
	}
	if a := page.Agents[0]; a.Kind != usage.PricingSubscription || a.Row == nil || a.Factor == nil || *a.Factor != *pers.Factor {
		t.Errorf("agent 0 = %+v", a)
	}
	if a := page.Agents[1]; a.Kind != usage.PricingCard || a.Row == nil || a.Row.Input != 100 || *a.DiscountPct != 20 {
		t.Errorf("agent 1 = %+v", a)
	}
	if a := page.Agents[2]; a.Kind != usage.PricingNone {
		t.Errorf("agent 2 = %+v", a)
	}
	if v := page.Cards[0]; len(v.WeighFor) != 3 || len(v.UsedBy) != 0 {
		t.Errorf("builtin view = %+v", v)
	}
	if v := page.Cards[1]; !slices.Equal(v.UsedBy, []string{"claude:zai", "claude:zai-2"}) {
		t.Errorf("zai view = %+v", v)
	}
	// The book is an usage.UsageCoster.
	var _ usage.UsageCoster = f.book
	at := day("2026-12-12 00:00", z)
	if v, err := f.book.Card(ctx, "zai", &at); err != nil || len(v.InForce) != 1 {
		t.Errorf("in force: %+v %v", v, err)
	}
	if _, err := f.book.Card(ctx, "nope", nil); !app.NotFound.Of(err) {
		t.Errorf("err = %v", err)
	}
}

func TestPageReadsUsageOnce(t *testing.T) {
	f := newBook(t, "claude:personal", "claude:btd")
	f.usage.cells = []usage.UsageCell{
		cell("claude:personal", "claude-opus-5-5", "X-1", "2026-12-10 10:00", f.zone, out(1000)),
		cell("claude:btd", "claude-opus-5-5", "X-2", "2026-03-10 10:00", f.zone, out(1000)),
		cell("codex:login", "gpt-5.5-codex", "", "2026-12-10 10:00", f.zone, out(1000)),
	}
	fee := 200.0
	for _, p := range []usage.AccountPricing{
		{Account: "claude:personal", Kind: usage.PricingSubscription, Fee: &fee},
		{Account: "claude:btd", Kind: usage.PricingSubscription, Fee: &fee, Period: usage.PeriodYearly},
	} {
		if _, err := f.book.PutPricing(context.Background(), p, person); err != nil {
			t.Fatal(err)
		}
	}
	f.usage.reads = 0
	if _, err := f.book.Page(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.usage.reads != 1 {
		t.Errorf("Page reads the usage %d times, want 1", f.usage.reads)
	}
}

func TestPageLoginRows(t *testing.T) {
	f := newBook(t, "claude:personal")
	ctx := context.Background()
	z := f.zone
	f.usage.cells = []usage.UsageCell{
		cell("claude:personal", "claude-opus-5-5", "X-1", "2026-12-10 10:00", z, out(1_000_000)),
		cell("claude:login", "claude-opus-5-5", "X-2", "2026-12-10 10:00", z, out(2_000_000)),
		cell("claude:login", "mystery-model-1", "", "2026-12-11 10:00", z, out(500)),
		cell("codex:login", "gpt-5.5-codex", "", "2026-11-20 10:00", z, out(100)),
	}
	f.agents = fakeAgents{
		{Def: agent.AgentDef{Name: "claude", CLI: "claude"}},
		{Def: agent.AgentDef{Name: "max", CLI: "claude", Account: "claude:personal"}},
	}
	page, err := f.book.Page(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// codex has usage in the last 31 days, but none in its period and no price: no row.
	if len(page.Accounts) != 2 {
		t.Fatalf("accounts = %+v", page.Accounts)
	}
	login := page.Accounts[1]
	if login.Account != "claude:login" || !login.MacLogin || login.Label != "Claude · Mac login" || login.Tokens != 2_000_500 {
		t.Fatalf("login = %+v", login)
	}
	if login.ReferenceUSD == nil || login.ReferenceCard != usage.BuiltInCard || login.Cost.UnpricedTokens != 2_000_500 {
		t.Errorf("reference = %v %q %+v", login.ReferenceUSD, login.ReferenceCard, login.Cost)
	}
	near(t, "reference", *login.ReferenceUSD, 2*20, 1e-6)
	if page.Accounts[0].MacLogin || page.Accounts[0].ReferenceUSD == nil {
		t.Errorf("personal = %+v", page.Accounts[0])
	}
	if len(page.Unpriced) != 1 || !slices.Equal(page.Unpriced[0].Accounts, []string{"claude:login"}) {
		t.Errorf("unpriced = %+v", page.Unpriced)
	}
	if a := page.Agents[0]; a.Account != "claude:login" || a.Kind != usage.PricingNone {
		t.Errorf("agent with no account = %+v", a)
	}

	fee, one := 100.0, 1
	v, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "claude:login", Kind: usage.PricingSubscription, Fee: &fee, RenewDay: &one}, person)
	if err != nil || !v.MacLogin || v.Factor == nil || v.Cost.USD != 100 || v.ReferenceUSD != nil {
		t.Fatalf("put = %+v %v", v, err)
	}
	if ev := f.events.take(t); len(ev) != 1 || !strings.Contains(ev[0].Summary, "claude:login") {
		t.Errorf("events = %+v", ev)
	}
	if _, err := f.book.PutPricing(ctx, usage.AccountPricing{Account: "codex:login", Kind: usage.PricingSubscription, Fee: &fee}, person); err != nil {
		t.Fatal(err)
	}
	if _, err := f.book.Pricing(ctx, "claude:nope"); !app.NotFound.Of(err) {
		t.Errorf("err = %v", err)
	}
	page, err = f.book.Page(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Accounts) != 3 || page.Accounts[2].Account != "codex:login" || page.Accounts[2].Tokens != 0 {
		t.Fatalf("a priced login with no tokens shows: %+v", page.Accounts)
	}
	if a := page.Agents[0]; a.Kind != usage.PricingSubscription || a.Factor == nil || *a.Factor != *page.Accounts[1].Factor {
		t.Errorf("agent with no account = %+v", a)
	}
	// The engine prices the login usage of Insights too.
	e, err := f.book.Engine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	total, _, err := e.Cost(ctx, []usage.UsageCell{f.usage.cells[1]}, 0)
	if err != nil || total.USD <= 0 || total.UnpricedTokens != 0 {
		t.Errorf("cost = %+v %v", total, err)
	}
}

func TestUsageVersionFollowsCards(t *testing.T) {
	f := newBook(t)
	v1 := f.book.UsageVersion()
	if v1 != f.book.UsageVersion() {
		t.Fatal("the version changes with no write")
	}
	if _, err := f.book.PutCard(context.Background(), zaiCard(t), "", person); err != nil {
		t.Fatal(err)
	}
	if f.book.UsageVersion() == v1 {
		t.Error("a new card keeps the version")
	}
	var _ usage.UsageVersioner = f.book
}
