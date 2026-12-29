package prices

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

// AccountSource lists the defined accounts (*agentaccount.Defs).
type AccountSource interface {
	List() ([]agent.AgentAccountView, error)
}

// AgentSource lists the shared agents (*agents.Catalog).
type AgentSource interface {
	List() ([]agent.AgentView, error)
}

// ItemUsage is the usage of the home rows (*usage.Store). ReadHours gives the usage of one account, or of all with "".
type ItemUsage interface {
	ReadHours(ctx context.Context, account string, bounds ...time.Time) (usage.UsageHours, error)
}

// KindPriceChanged is the event kind of a change of a rate card or of the price of an account (event-kinds.json).
const KindPriceChanged = "price.changed"

const (
	// loginDays is how far back a harness with usage and no defined account gets a Mac login row.
	loginDays = 31
	// unpricedDays is how far back the page shows the models with no price.
	unpricedDays = 30
)

// Events takes the event rows (*session.Writer).
type Events interface {
	AddFor(ctx context.Context, s session.DaemonSession, d event.Draft)
}

// Book reads and writes the rate cards and the pricing of the accounts, and makes the engine.
type Book struct {
	cards    fleet.Collection[usage.RateCard]
	pricing  fleet.Collection[usage.AccountPricing]
	accounts AccountSource
	agents   AgentSource
	usage    ItemUsage
	links    usage.AccountLinks
	events   Events
	zone     func() *time.Location
	clock    func() time.Time

	mu sync.Mutex // one write at a time
}

// NewBook makes the book. device gives the device id of this daemon, the writer of the store ops. zone is the zone of home.
func NewBook(l *fleet.Records, accounts AccountSource, agents AgentSource, rows ItemUsage, links usage.AccountLinks, ev Events,
	zone func() *time.Location, clock func() time.Time, device func() string) *Book {
	if clock == nil {
		clock = time.Now
	}
	if zone == nil {
		zone = func() *time.Location { return time.Local }
	}
	return &Book{cards: fleet.NewCollection[usage.RateCard](l, usage.CollectionRateCards, device),
		pricing:  fleet.NewCollection[usage.AccountPricing](l, usage.CollectionAgentPrices, device),
		accounts: accounts, agents: agents, usage: rows, links: links, events: ev, zone: zone, clock: clock}
}

// cardRecords reads the cards of the store. withBuiltIn adds the built-in card when no record has its id. The built-in card
// is first, then the other cards by id.
func (b *Book) cardRecords(withBuiltIn bool) (cards []usage.RateCard, edited bool, err error) {
	recs, err := b.cards.All()
	if err != nil {
		return nil, false, err
	}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		cards = append(cards, recs[id])
	}
	_, edited = recs[usage.BuiltInCard]
	if withBuiltIn && !edited {
		cards = append(cards, AnthropicAPI())
	}
	slices.SortStableFunc(cards, func(x, y usage.RateCard) int {
		return cmp.Or(cmp.Compare(b2i(y.ID == usage.BuiltInCard), b2i(x.ID == usage.BuiltInCard)), strings.Compare(x.ID, y.ID))
	})
	return cards, edited, nil
}

func b2i(v bool) int {
	if v {
		return 1
	}
	return 0
}

// Zone gives the time zone of home.
func (b *Book) Zone() *time.Location { return b.zone() }

// Engine reads the two collections and makes an engine for now.
func (b *Book) Engine(_ context.Context) (*Engine, error) {
	e, _, _, _, err := b.engine()
	return e, err
}

func (b *Book) engine() (*Engine, []usage.RateCard, map[string]usage.AccountPricing, bool, error) {
	cards, edited, err := b.cardRecords(true)
	if err != nil {
		return nil, nil, nil, false, err
	}
	pricing, err := b.pricing.All()
	if err != nil {
		return nil, nil, nil, false, err
	}
	e, err := NewEngine(cards, slices.Collect(maps.Values(pricing)), b.usage, b.links, b.zone(), b.clock())
	return e, cards, pricing, edited, err
}

// Cost prices the cells (usage.UsageCoster).
func (b *Book) Cost(ctx context.Context, cells []usage.UsageCell, groups int) (usage.UsageCost, []usage.UsageCost, error) {
	e, err := b.Engine(ctx)
	if err != nil {
		return usage.UsageCost{}, nil, err
	}
	return e.Cost(ctx, cells, groups)
}

// ListCost prices the cells at the list price (usage.UsageCoster).
func (b *Book) ListCost(ctx context.Context, cells []usage.UsageCell, groups int) (usage.UsageCost, []usage.UsageCost, error) {
	e, err := b.Engine(ctx)
	if err != nil {
		return usage.UsageCost{}, nil, err
	}
	return e.ListCost(ctx, cells, groups)
}

// UsageVersion gives a hash of the rate cards, the pricing of the accounts and the zone (usage.UsageVersioner).
// A change of one of them makes the kept usage answers old. A read error gives a new version each time.
func (b *Book) UsageVersion() string {
	cards, err1 := b.cards.All()
	pricing, err2 := b.pricing.All()
	if err1 != nil || err2 != nil {
		return "err:" + strconv.FormatInt(b.clock().UnixNano(), 10)
	}
	h := fnv.New64a()
	h.Write(mustJSON([]any{cards, pricing}))
	return b.zone().String() + ":" + strconv.FormatUint(h.Sum64(), 16)
}

// Page gives the cards, the accounts, the Mac login rows, the agents and the unpriced models.
func (b *Book) Page(ctx context.Context) (usage.PricesPage, error) {
	e, cards, pricing, edited, err := b.engine()
	if err != nil {
		return usage.PricesPage{}, err
	}
	zone, now := b.zone(), b.clock()
	page := usage.PricesPage{At: now.UTC(), TZ: zone.String(), Cards: []usage.RateCardView{}, Accounts: []usage.AccountPriceView{},
		Agents: []usage.AgentPriceView{}, Unpriced: []usage.UnpricedModel{}}
	for _, c := range cards {
		page.Cards = append(page.Cards, b.cardView(e, c, edited, pricing, nil))
	}
	defs, err := b.accounts.List()
	if err != nil {
		return page, err
	}
	if err := b.pageAccounts(ctx, e, &page, defs, pricing, now); err != nil {
		return page, err
	}
	return page, b.pageAgents(e, &page, defs, now)
}

// pageAccounts adds the accounts, the Mac login rows and the models with no price to page. It reads the usage one
// time for all of them.
func (b *Book) pageAccounts(ctx context.Context, e *Engine, page *usage.PricesPage, defs []agent.AgentAccountView,
	pricing map[string]usage.AccountPricing, now time.Time) error {
	rows := make([]agent.AgentAccountDef, 0, len(defs))
	for _, d := range defs {
		rows = append(rows, d.Def)
	}
	// The bounds of each cut below: the last days, and the period of each account. The zero pricing gives the month.
	bounds := []time.Time{now.AddDate(0, 0, -loginDays), now.AddDate(0, 0, -unpricedDays), now}
	for _, p := range append(slices.Collect(maps.Values(pricing)), usage.AccountPricing{}) {
		since, until := Period(p, now, b.zone())
		bounds = append(bounds, since, until)
	}
	hours, err := b.usage.ReadHours(ctx, "", bounds...)
	if err != nil {
		return err
	}
	logins := b.loginRows(hours, pricing, now)
	unpriced := map[string]*usage.UnpricedModel{}
	for _, def := range append(rows, logins...) {
		v, err := b.accountView(ctx, e, def, pricing, hours, now)
		if err != nil {
			return err
		}
		if v.MacLogin && v.Tokens == 0 && v.Pricing.Kind == usage.PricingNone {
			continue
		}
		page.Accounts = append(page.Accounts, v)
		b.addUnpriced(e, hours, def.ID, now, unpriced)
	}
	for _, u := range unpriced {
		page.Unpriced = append(page.Unpriced, *u)
	}
	slices.SortFunc(page.Unpriced, func(x, y usage.UnpricedModel) int {
		return cmp.Or(cmp.Compare(y.Tokens, x.Tokens), strings.Compare(x.Model, y.Model))
	})
	return nil
}

// addUnpriced adds the usage of the account in the last unpricedDays days that no card lists.
func (b *Book) addUnpriced(e *Engine, hours usage.UsageHours, account string, now time.Time, unpriced map[string]*usage.UnpricedModel) {
	for _, c := range hours.Cells(account, b.links, now.AddDate(0, 0, -unpricedDays), now, false) {
		if e.cardOf(c.Model, c.Hour) != nil {
			continue
		}
		u := unpriced[c.Model]
		if u == nil {
			u = &usage.UnpricedModel{Model: c.Model, Accounts: []string{}}
			unpriced[c.Model] = u
		}
		u.Tokens += c.Tokens.Total()
		if !slices.Contains(u.Accounts, account) {
			u.Accounts = append(u.Accounts, account)
		}
	}
}

// pageAgents adds the agents to page. An agent of a subscription gets the factor of its account row.
func (b *Book) pageAgents(e *Engine, page *usage.PricesPage, defs []agent.AgentAccountView, now time.Time) error {
	agents, err := b.agents.List()
	if err != nil {
		return err
	}
	defByID := map[string]agent.AgentAccountDef{}
	for _, d := range defs {
		defByID[d.Def.ID] = d.Def
	}
	factors := map[string]float64{}
	for _, v := range page.Accounts {
		if v.Factor != nil {
			factors[v.Account] = *v.Factor
		}
	}
	for _, a := range agents {
		var def *agent.AgentAccountDef
		if d, ok := defByID[a.Def.Account]; ok {
			def = &d
		}
		v := e.AgentPrice(a.Def, def, now)
		if f, ok := factors[v.Account]; ok && v.Kind == usage.PricingSubscription {
			v.Factor = &f
		}
		page.Agents = append(page.Agents, v)
	}
	return nil
}

// loginRows gives a def for the Mac login of each harness with usage and no defined account in the last loginDays days,
// or with a login pricing record. The defs are in the order of the harness.
func (b *Book) loginRows(hours usage.UsageHours, pricing map[string]usage.AccountPricing, now time.Time) []agent.AgentAccountDef {
	harnesses := hours.LoginHarnesses(b.links, now.AddDate(0, 0, -loginDays), now)
	for id := range pricing {
		if h, ok := agent.LoginHarness(id); ok && !slices.Contains(harnesses, h) {
			harnesses = append(harnesses, h)
		}
	}
	slices.Sort(harnesses)
	out := make([]agent.AgentAccountDef, 0, len(harnesses))
	for _, h := range harnesses {
		out = append(out, loginDef(h))
	}
	return out
}

// loginDef is the def of the Mac login row of a harness. The provider picks the reference card.
func loginDef(harness string) agent.AgentAccountDef {
	provider := agent.ProviderAnthropic
	switch harness {
	case "codex":
		provider = agent.ProviderOpenAI
	}
	return agent.AgentAccountDef{ID: agent.LoginAccountID(harness), Label: agent.LoginLabel(harness), Harness: harness, Provider: provider}
}

func (b *Book) cardView(e *Engine, c usage.RateCard, edited bool, pricing map[string]usage.AccountPricing, at *time.Time) usage.RateCardView {
	v := usage.RateCardView{Card: c, BuiltIn: c.ID == usage.BuiltInCard, Dates: []string{}, UsedBy: []string{}, WeighFor: []string{}}
	v.Edited = v.BuiltIn && edited
	for _, r := range c.Rows {
		if !slices.Contains(v.Dates, r.ValidFrom) {
			v.Dates = append(v.Dates, r.ValidFrom)
		}
	}
	slices.Sort(v.Dates)
	for _, id := range slices.Sorted(maps.Keys(pricing)) {
		p := pricing[id]
		switch {
		case p.Kind == usage.PricingCard && p.Card == c.ID:
			v.UsedBy = append(v.UsedBy, id)
		case p.Kind == usage.PricingSubscription && (p.WeighCard == c.ID || p.WeighCard == "" && c.ID == usage.BuiltInCard):
			v.WeighFor = append(v.WeighFor, id)
		}
	}
	if at != nil {
		v.InForce = e.inForce(c, *at)
	}
	return v
}

// accountView gives the row of one account. hours holds the period of its pricing that holds now.
func (b *Book) accountView(ctx context.Context, e *Engine, def agent.AgentAccountDef, pricing map[string]usage.AccountPricing,
	hours usage.UsageHours, now time.Time) (usage.AccountPriceView, error) {
	p, ok := pricing[def.ID]
	if !ok {
		p = usage.AccountPricing{Account: def.ID, Kind: usage.PricingNone}
	}
	since, until := Period(p, now, b.zone())
	v := usage.AccountPriceView{Account: def.ID, Label: def.DisplayLabel(), Pricing: p,
		Period: usage.AccountPeriod{Since: since, Until: until, Ended: !now.Before(until)}}
	_, v.MacLogin = agent.LoginHarness(def.ID)
	e.keepFactor(def.ID, now, hours.Cells(def.ID, b.links, since, until, false))
	cells := hours.Cells(def.ID, b.links, since, until, true)
	for _, c := range cells {
		v.Tokens += c.Tokens.Total()
	}
	items := groupByItem(cells)
	total, groups, err := e.Cost(ctx, cells, len(items))
	if err != nil {
		return v, err
	}
	v.Cost = total
	if p.Kind == usage.PricingNone {
		v.ReferenceUSD, v.ReferenceCard = e.Reference(def.Provider, cells)
	}
	v.Example = costExample(items, groups)
	if p.Kind == usage.PricingSubscription {
		f, w, _, _, _, err := e.Factor(ctx, def.ID, now)
		if err != nil {
			return v, err
		}
		f, w = round6(f), round6(w)
		v.Factor, v.WeighedUSD = &f, &w
	}
	return v, nil
}

// groupByItem gives the items of the cells, sorted, and sets the group of each cell to its item. A cell with no item
// has the group -1.
func groupByItem(cells []usage.UsageCell) []string {
	var items []string
	for _, c := range cells {
		if c.Item != "" {
			items = append(items, c.Item)
		}
	}
	slices.Sort(items)
	items = slices.Compact(items)
	for i := range cells {
		cells[i].Group = -1
		if j, ok := slices.BinarySearch(items, cells[i].Item); ok && cells[i].Item != "" {
			cells[i].Group = j
		}
	}
	return items
}

// costExample gives the item with the largest list value. nil: no item has a cost.
func costExample(items []string, groups []usage.UsageCost) *usage.CostExample {
	best := -1
	for i, g := range groups {
		if g.ListUSD <= 0 && g.USD <= 0 {
			continue
		}
		if best < 0 || g.ListUSD > groups[best].ListUSD || g.ListUSD == groups[best].ListUSD && g.USD > groups[best].USD {
			best = i
		}
	}
	if best < 0 {
		return nil
	}
	return &usage.CostExample{Item: items[best], ListUSD: groups[best].ListUSD, USD: groups[best].USD}
}

// Card gives one card. With at, InForce holds the row of that day for each model.
func (b *Book) Card(_ context.Context, id string, at *time.Time) (usage.RateCardView, error) {
	e, cards, pricing, edited, err := b.engine()
	if err != nil {
		return usage.RateCardView{}, err
	}
	for _, c := range cards {
		if c.ID == id {
			return b.cardView(e, c, edited, pricing, at), nil
		}
	}
	return usage.RateCardView{}, app.Refuse(app.NotFound, "No card %s.", id)
}

// PutCard checks and saves a card. A body that changes nothing writes nothing. PutCard sets the stamp. via is "import" for
// a card that the user imports.
func (b *Book) PutCard(ctx context.Context, c usage.RateCard, via string, by event.Actor) (usage.RateCardView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.Rows == nil {
		c.Rows = []usage.RateRow{}
	}
	if err := c.Check(); err != nil {
		return usage.RateCardView{}, app.Refuse(app.Invalid, "%s", err)
	}
	cards, _, err := b.cardRecords(true)
	if err != nil {
		return usage.RateCardView{}, err
	}
	i := slices.IndexFunc(cards, func(o usage.RateCard) bool { return o.ID == c.ID })
	had := i >= 0
	var old usage.RateCard
	if had {
		old = cards[i]
	}
	if had && !c.UpdatedAt.IsZero() && c.UpdatedAt.Before(old.UpdatedAt) {
		return usage.RateCardView{}, app.Refuse(app.Conflict, "The card %s changed after you read it. Read it again.", c.ID)
	}
	fields := app.ChangedFields(old, c)
	fields = slices.DeleteFunc(fields, func(f string) bool { return f == "rows" })
	if old.Name != c.Name {
		fields = slices.Insert(fields, 0, "name")
	}
	models := changedModels(old.Rows, c.Rows)
	if had && len(fields) == 0 && len(models) == 0 {
		return b.Card(ctx, c.ID, nil)
	}
	now := b.clock().UTC()
	c.UpdatedAt, c.UpdatedBy = now, cmp.Or(by.Name, by.Machine)
	if err := writeError(c.ID, b.cards.Put(c.ID, c)); err != nil {
		return usage.RateCardView{}, err
	}
	b.add(ctx, by, cardSaved(c.ID, now, via, had, fields, models))
	return b.Card(ctx, c.ID, nil)
}

// cardSaved gives the event row of a save. had tells that the card was there before.
func cardSaved(id string, now time.Time, via string, had bool, fields, models []string) event.Draft {
	action := "saved"
	switch {
	case via == "import":
		action = "imported"
	case !had:
		action = "created"
	}
	pl := map[string]any{"target": "card", "card": id, "action": action}
	if len(models) > 0 {
		pl["models"] = models[:min(len(models), 50)]
	}
	if had && len(fields) > 0 {
		pl["fields"] = fields
	}
	summary := "Card " + id + " " + action
	if had && len(models) > 0 {
		summary += " (" + strings.Join(models[:min(len(models), 5)], ", ")
		if len(models) > 5 {
			summary += " and others"
		}
		summary += ")"
	}
	return event.Draft{ID: eventID("card", id, now), At: now, Kind: KindPriceChanged, Summary: summary, Payload: mustJSON(pl)}
}

// changedModels gives the models whose rows differ between a and b, sorted.
func changedModels(a, b []usage.RateRow) []string {
	group := func(rows []usage.RateRow) map[string][]usage.RateRow {
		m := map[string][]usage.RateRow{}
		for _, r := range rows {
			m[r.Model] = append(m[r.Model], r)
		}
		for _, rs := range m {
			slices.SortFunc(rs, func(x, y usage.RateRow) int { return strings.Compare(x.ValidFrom, y.ValidFrom) })
		}
		return m
	}
	ga, gb := group(a), group(b)
	set := map[string]bool{}
	for m, rs := range ga {
		if !reflect.DeepEqual(rs, gb[m]) {
			set[m] = true
		}
	}
	for m, rs := range gb {
		if !reflect.DeepEqual(rs, ga[m]) {
			set[m] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// RemoveCard deletes a card that no account uses. The built-in card has no delete: its record goes and the built-in rows
// come back (a reset).
func (b *Book) RemoveCard(ctx context.Context, id string, by event.Actor) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok, err := b.cards.Get(id); !ok {
		if err == nil {
			err = app.Refuse(app.NotFound, "No card %s.", id)
		}
		return err
	}
	action := "reset"
	if id != usage.BuiltInCard {
		action = "removed"
		pricing, err := b.pricing.All()
		if err != nil {
			return err
		}
		var users []string
		for acct, p := range pricing {
			if p.Card == id || p.WeighCard == id {
				users = append(users, acct)
			}
		}
		if len(users) > 0 {
			slices.Sort(users)
			return app.Refuse(app.Conflict, "The card %s is used by the accounts %s. Change them first.", id, strings.Join(users, ", "))
		}
	}
	now := b.clock().UTC()
	if err := writeError(id, b.cards.Delete(id)); err != nil {
		return err
	}
	b.add(ctx, by, event.Draft{ID: eventID("card", id, now), At: now, Kind: KindPriceChanged, Summary: "Card " + id + " " + action,
		Payload: mustJSON(map[string]any{"target": "card", "card": id, "action": action})})
	return nil
}

// priceAccount gives the def of a defined account, or of the Mac login row of a harness.
func (b *Book) priceAccount(id string) (agent.AgentAccountDef, error) {
	if h, ok := agent.LoginHarness(id); ok {
		return loginDef(h), nil
	}
	defs, err := b.accounts.List()
	if err != nil {
		return agent.AgentAccountDef{}, err
	}
	for _, d := range defs {
		if d.Def.ID == id {
			return d.Def, nil
		}
	}
	return agent.AgentAccountDef{}, app.Refuse(app.NotFound, "No account %s.", id)
}

// Pricing gives the pricing of a defined account, or of a Mac login row, with its period, tokens and cost.
func (b *Book) Pricing(ctx context.Context, account string) (usage.AccountPriceView, error) {
	def, err := b.priceAccount(account)
	if err != nil {
		return usage.AccountPriceView{}, err
	}
	e, _, pricing, _, err := b.engine()
	if err != nil {
		return usage.AccountPriceView{}, err
	}
	now := b.clock()
	since, until := Period(pricing[def.ID], now, b.zone())
	hours, err := b.usage.ReadHours(ctx, def.ID, since, until)
	if err != nil {
		return usage.AccountPriceView{}, err
	}
	return b.accountView(ctx, e, def, pricing, hours, now)
}

// PutPricing checks and saves the pricing of a defined account, or of a Mac login row. A body that changes nothing writes nothing.
func (b *Book) PutPricing(ctx context.Context, p usage.AccountPricing, by event.Actor) (usage.AccountPriceView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.checkPricing(p); err != nil {
		return usage.AccountPriceView{}, err
	}
	pricing, err := b.pricing.All()
	if err != nil {
		return usage.AccountPriceView{}, err
	}
	old, had := pricing[p.Account]
	if had && !p.UpdatedAt.IsZero() && p.UpdatedAt.Before(old.UpdatedAt) {
		return usage.AccountPriceView{}, app.Refuse(app.Conflict, "The pricing of %s changed after you read it. Read it again.", p.Account)
	}
	fields := app.ChangedFields(old, p)
	fields = slices.DeleteFunc(fields, func(f string) bool { return f == "account" || f == "kind" && !had })
	if had && len(fields) == 0 {
		return b.Pricing(ctx, p.Account)
	}
	now := b.clock().UTC()
	p.UpdatedAt, p.UpdatedBy = now, cmp.Or(by.Name, by.Machine)
	if err := writeError(p.Account, b.pricing.Put(p.Account, p)); err != nil {
		return usage.AccountPriceView{}, err
	}
	b.add(ctx, by, pricingSaved(p, now, had, fields))
	return b.Pricing(ctx, p.Account)
}

// checkPricing checks the pricing, its account and its cards.
func (b *Book) checkPricing(p usage.AccountPricing) error {
	if err := p.Check(); err != nil {
		return app.Refuse(app.Invalid, "%s", err)
	}
	if _, err := b.priceAccount(p.Account); err != nil {
		return err
	}
	cards, _, err := b.cardRecords(true)
	if err != nil {
		return err
	}
	for _, id := range []string{p.Card, p.WeighCard} {
		if id != "" && !slices.ContainsFunc(cards, func(c usage.RateCard) bool { return c.ID == id }) {
			return app.Refuse(app.Invalid, "The card %s does not exist.", id)
		}
	}
	return nil
}

// pricingSaved gives the event row of a save. had tells that the account had a pricing before.
func pricingSaved(p usage.AccountPricing, now time.Time, had bool, fields []string) event.Draft {
	action, summary := "saved", "Account "+p.Account+" priced as "+string(p.Kind)
	if !had {
		action = "created"
	}
	if p.Kind == usage.PricingNone {
		summary = "Account " + p.Account + " set to not priced"
	}
	pl := map[string]any{"target": "account", "account": p.Account, "action": action, "kind": p.Kind}
	if len(fields) > 0 {
		pl["fields"] = fields
	}
	return event.Draft{ID: eventID("account", p.Account, now), At: now, Kind: KindPriceChanged, Summary: summary, Payload: mustJSON(pl)}
}

// Forget removes the pricing of each account that the home store deleted (fleet.Records.OnApply). Call it on home only.
func (b *Book) Forget(accepted []fleet.StoreOp) {
	for _, op := range accepted {
		if op.Op != fleet.StoreDelete || op.Collection != agent.CollectionAgentAccounts {
			continue
		}
		if _, ok, _ := b.pricing.Get(op.ID); !ok {
			continue
		}
		b.mu.Lock()
		now := b.clock().UTC()
		err := writeError(op.ID, b.pricing.Delete(op.ID))
		b.mu.Unlock()
		if err != nil {
			slog.Warn("prices: forget the pricing of a removed account", "account", op.ID, "err", err)
			continue
		}
		b.add(context.Background(), event.Actor{Type: event.ActorSystem, Via: "daemon"}, event.Draft{ID: eventID("account", op.ID, now), At: now,
			Kind: KindPriceChanged, Summary: "Pricing of account " + op.ID + " removed",
			Payload: mustJSON(map[string]any{"target": "account", "account": op.ID, "action": "removed", "reason": "account-removed"})})
	}
}

// writeError maps the error of a write of the record id to the text for the user.
func writeError(id string, err error) error {
	var bad *fleet.InvalidError
	switch {
	case errors.As(err, &bad):
		return app.Refuse(app.Invalid, "%s", bad.Text)
	case errors.Is(err, fleet.ErrStale):
		return app.Refuse(app.Conflict, "%s changed at the same time. Try again.", id)
	}
	return err
}

func (b *Book) add(ctx context.Context, by event.Actor, d event.Draft) {
	if b.events == nil {
		return
	}
	d.ActorType, d.Actor, d.Via = by.Type, by.Name, by.Via
	b.events.AddFor(ctx, session.DaemonSession{}, d)
}

func eventID(target, id string, at time.Time) string {
	return "price:" + target + ":" + id + ":" + strconv.FormatInt(at.UnixMilli(), 10)
}

func mustJSON(v any) json.RawMessage {
	out, _ := json.Marshal(v)
	return out
}
