package prices

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

type fakeEvents struct {
	mu   sync.Mutex
	rows []wire.EventDraft
}

func (f *fakeEvents) AddFor(_ context.Context, _ wire.DaemonSession, d wire.EventDraft) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, d)
}

// take gives the rows and checks each one against the event catalog.
func (f *fakeEvents) take(t *testing.T) []wire.EventDraft {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := f.rows
	f.rows = nil
	data, err := os.ReadFile(filepath.Join("..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string           `json:"kind"`
			ActorTypes []wire.ActorType `json:"actorTypes"`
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

type fakeAccounts []wire.AgentAccountView

func (f fakeAccounts) List() ([]wire.AgentAccountView, error) { return f, nil }

type fakeAgents []wire.AgentView

func (f fakeAgents) List() ([]wire.AgentView, error) { return f, nil }

type bookFixture struct {
	book   *Book
	log    *fleet.Records
	events *fakeEvents
	usage  *fakeUsage
	now    time.Time
	zone   *time.Location
	agents fakeAgents
}

var person = server.Who{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}

func acct(id string) wire.AgentAccountView {
	h, _, _ := strings.Cut(id, ":")
	return wire.AgentAccountView{Def: wire.AgentAccountDef{ID: id, Harness: h, Env: []wire.AgentEnvVar{}}}
}

func newBook(t *testing.T, accounts ...string) *bookFixture {
	t.Helper()
	f := &bookFixture{events: &fakeEvents{}, usage: &fakeUsage{}, zone: berlin(t)}
	f.now = day("2026-12-14 12:00", f.zone)
	log, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), store.Shapes(), func() time.Time { return f.now })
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

func (a agentList) List() ([]wire.AgentView, error) { return a.f.agents, nil }

func TestBuiltInOverrideAndReset(t *testing.T) {
	f := newBook(t)
	ctx := context.Background()
	v, err := f.book.Card(ctx, wire.BuiltInCard, nil)
	if err != nil || !v.BuiltIn || v.Edited {
		t.Fatalf("%+v %v", v, err)
	}
	edited := AnthropicAPI
	edited.Rows = []wire.RateRow{row("claude-opus-5-5", "2026-11-01", 9), row("claude-sonnet-5-5", "2026-11-01", 2)}
	if v, err = f.book.PutCard(ctx, edited, "", person); err != nil || !v.Edited || v.Card.Rows[0].Input != 9 || len(v.Card.Rows) != 2 {
		t.Fatalf("%+v %v", v, err)
	}
	f.events.take(t)
	if err := f.book.RemoveCard(ctx, wire.BuiltInCard, person); err != nil {
		t.Fatal(err)
	}
	if v, _ = f.book.Card(ctx, wire.BuiltInCard, nil); v.Edited || len(v.Card.Rows) != 4 {
		t.Errorf("not reset: %+v", v)
	}
	rows := f.events.take(t)
	if len(rows) != 1 || !strings.Contains(string(rows[0].Payload), `"reset"`) {
		t.Errorf("rows = %+v", rows)
	}
	if err := f.book.RemoveCard(ctx, wire.BuiltInCard, person); !errors.Is(err, ErrNotFound) {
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
	z.Rows = []wire.RateRow{{Model: "glm-5.3", ValidFrom: "2026-11-01", Input: 111, Output: 222}, row("glm-5.3-air", "2026-11-01", 321), row("keep", "2026-11-01", 5)}
	if _, err := f.book.PutCard(ctx, z, "", person); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Minute)
	z.Rows = []wire.RateRow{{Model: "glm-5.3", ValidFrom: "2026-11-01", Input: 112, Output: 223}, row("glm-5.3-air", "2026-11-01", 322), row("keep", "2026-11-01", 5)}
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
	json.Unmarshal(rows[0].Payload, &pl)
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
	if _, err := f.book.PutCard(ctx, z, "", person); !errors.Is(err, ErrStale) {
		t.Errorf("err = %v", err)
	}
	z.UpdatedAt = time.Time{}
	z.ID = "BAD"
	if _, err := f.book.PutCard(ctx, z, "", person); !errors.Is(err, ErrInvalid) {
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
	if _, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "claude:zai", Kind: wire.PricingCard, Card: "zai"}, person); err != nil {
		t.Fatal(err)
	}
	fee := 200.0
	if _, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "claude:personal", Kind: wire.PricingSubscription, Fee: &fee, WeighCard: "weigh"}, person); err != nil {
		t.Fatal(err)
	}
	f.events.take(t)
	for card, account := range map[string]string{"zai": "claude:zai", "weigh": "claude:personal"} {
		err := f.book.RemoveCard(ctx, card, person)
		if !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), account) {
			t.Errorf("%s: %v", card, err)
		}
	}
	if _, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "claude:zai", Kind: wire.PricingNone}, person); err != nil {
		t.Fatal(err)
	}
	if err := f.book.RemoveCard(ctx, "zai", person); err != nil {
		t.Fatal(err)
	}
	if err := f.book.RemoveCard(ctx, "zai", person); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestPutPricingChecks(t *testing.T) {
	f := newBook(t, "claude:zai")
	ctx := context.Background()
	if _, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "claude:nobody", Kind: wire.PricingNone}, person); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown account: %v", err)
	}
	if _, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "claude:zai", Kind: wire.PricingCard, Card: "nope"}, person); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown card: %v", err)
	}
	if _, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "claude:zai", Kind: wire.PricingCard}, person); !errors.Is(err, ErrInvalid) {
		t.Errorf("no card: %v", err)
	}
	if rows := f.events.take(t); len(rows) != 0 {
		t.Errorf("rows = %+v", rows)
	}
	fee := 200.0
	p := wire.AccountPricing{Account: "claude:zai", Kind: wire.PricingSubscription, Fee: &fee}
	if _, err := f.book.PutPricing(ctx, p, server.Who{Type: wire.ActorAgent, Name: "claude-max", Via: "cli@mbp"}); err != nil {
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
	if _, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "claude:btd", Kind: wire.PricingNone}, person); err != nil {
		t.Fatal(err)
	}
	f.events.take(t)
	f.book.Forget([]wire.StoreOp{{Collection: "agents", ID: "claude:btd", Op: wire.StoreDelete}})
	f.book.Forget([]wire.StoreOp{{Collection: wire.CollectionAgentAccounts, ID: "claude:btd", Op: wire.StorePut}})
	if _, ok, _ := f.log.Record(wire.CollectionAgentPrices, "claude:btd"); !ok || len(f.events.take(t)) != 0 {
		t.Fatal("Forget acted on another collection")
	}
	f.book.Forget([]wire.StoreOp{{Collection: wire.CollectionAgentAccounts, ID: "claude:btd", Op: wire.StoreDelete}})
	if _, ok, _ := f.log.Record(wire.CollectionAgentPrices, "claude:btd"); ok {
		t.Error("the pricing stays")
	}
	rows := f.events.take(t)
	if len(rows) != 1 || rows[0].ActorType != wire.ActorSystem || !strings.Contains(string(rows[0].Payload), "account-removed") ||
		rows[0].ID != "price:account:claude:btd:"+itoa(f.now.UnixMilli()) {
		t.Errorf("rows = %+v", rows)
	}
	f.book.Forget([]wire.StoreOp{{Collection: wire.CollectionAgentAccounts, ID: "claude:btd", Op: wire.StoreDelete}})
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
		cell("codex:personal", "gpt-5.5-codex", "OVERSIRE-871", "2026-12-10 10:00", z, wire.TokenCounts{Input: 1_000_000}),
		cell("codex:personal", "gpt-5.5-codex", "OVERSIRE-872", "2026-12-10 10:00", z, wire.TokenCounts{Input: 5_000_000}),
		cell("claude:zai", "glm-5.3", "OVERSIRE-1", "2026-12-10 10:00", z, wire.TokenCounts{Input: 1_000_000}),
		cell("claude:ocral", "mystery-model-1", "X-1", "2026-12-10 10:00", z, out(1000)),
	}
	f.agents = fakeAgents{
		{Def: wire.AgentDef{Name: "claude-max", Model: "opus", Account: "claude:personal"}},
		{Def: wire.AgentDef{Name: "glm", Model: "glm-5.3", Account: "claude:zai"}},
		{Def: wire.AgentDef{Name: "intake"}},
	}
	if _, err := f.book.PutCard(ctx, zaiCard(t), "", person); err != nil {
		t.Fatal(err)
	}
	fee1, fee2, fee3, disc := 200.0, 150.0, 20.0, 20.0
	three := 3
	for _, p := range []wire.AccountPricing{
		{Account: "claude:personal", Kind: wire.PricingSubscription, Fee: &fee1, RenewDay: &three},
		{Account: "claude:btd", Kind: wire.PricingSubscription, Fee: &fee2, RenewDay: &three},
		{Account: "codex:personal", Kind: wire.PricingSubscription, Fee: &fee3, RenewDay: &three},
		{Account: "claude:zai", Kind: wire.PricingCard, Card: "zai", DiscountPct: &disc},
		{Account: "claude:zai-2", Kind: wire.PricingCard, Card: "zai"},
	} {
		if _, err := f.book.PutPricing(ctx, p, person); err != nil {
			t.Fatal(err)
		}
	}
	page, err := f.book.Page(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Accounts) != 6 || page.TZ != "Europe/Berlin" || len(page.Cards) != 2 || page.Cards[0].Card.ID != wire.BuiltInCard {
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
	if ocral := page.Accounts[5]; ocral.Pricing.Kind != wire.PricingNone || ocral.Cost.UnpricedTokens != 1000 || ocral.Example != nil {
		t.Errorf("ocral = %+v", ocral)
	}
	if len(page.Unpriced) != 2 || page.Unpriced[0].Model != "gpt-5.5-codex" || page.Unpriced[0].Tokens != 6_000_000 ||
		!slices.Equal(page.Unpriced[1].Accounts, []string{"claude:ocral"}) {
		t.Errorf("unpriced = %+v", page.Unpriced)
	}
	if a := page.Agents[0]; a.Kind != wire.PricingSubscription || a.Row == nil || a.Factor == nil || *a.Factor != *pers.Factor {
		t.Errorf("agent 0 = %+v", a)
	}
	if a := page.Agents[1]; a.Kind != wire.PricingCard || a.Row == nil || a.Row.Input != 100 || *a.DiscountPct != 20 {
		t.Errorf("agent 1 = %+v", a)
	}
	if a := page.Agents[2]; a.Kind != wire.PricingNone {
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
	if _, err := f.book.Card(ctx, "nope", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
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
		{Def: wire.AgentDef{Name: "claude", CLI: "claude"}},
		{Def: wire.AgentDef{Name: "max", CLI: "claude", Account: "claude:personal"}},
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
	if login.ReferenceUSD == nil || login.ReferenceCard != wire.BuiltInCard || login.Cost.UnpricedTokens != 2_000_500 {
		t.Errorf("reference = %v %q %+v", login.ReferenceUSD, login.ReferenceCard, login.Cost)
	}
	near(t, "reference", *login.ReferenceUSD, 2*20, 1e-6)
	if page.Accounts[0].MacLogin || page.Accounts[0].ReferenceUSD == nil {
		t.Errorf("personal = %+v", page.Accounts[0])
	}
	if len(page.Unpriced) != 1 || !slices.Equal(page.Unpriced[0].Accounts, []string{"claude:login"}) {
		t.Errorf("unpriced = %+v", page.Unpriced)
	}
	if a := page.Agents[0]; a.Account != "claude:login" || a.Kind != wire.PricingNone {
		t.Errorf("agent with no account = %+v", a)
	}

	fee, one := 100.0, 1
	v, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "claude:login", Kind: wire.PricingSubscription, Fee: &fee, RenewDay: &one}, person)
	if err != nil || !v.MacLogin || v.Factor == nil || v.Cost.USD != 100 || v.ReferenceUSD != nil {
		t.Fatalf("put = %+v %v", v, err)
	}
	if ev := f.events.take(t); len(ev) != 1 || !strings.Contains(ev[0].Summary, "claude:login") {
		t.Errorf("events = %+v", ev)
	}
	if _, err := f.book.PutPricing(ctx, wire.AccountPricing{Account: "codex:login", Kind: wire.PricingSubscription, Fee: &fee}, person); err != nil {
		t.Fatal(err)
	}
	if _, err := f.book.Pricing(ctx, "claude:nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	page, err = f.book.Page(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Accounts) != 3 || page.Accounts[2].Account != "codex:login" || page.Accounts[2].Tokens != 0 {
		t.Fatalf("a priced login with no tokens shows: %+v", page.Accounts)
	}
	if a := page.Agents[0]; a.Kind != wire.PricingSubscription || a.Factor == nil || *a.Factor != *page.Accounts[1].Factor {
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
