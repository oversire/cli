package prices

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// The errors of the writes. Each has the HTTP status of its route.
var (
	ErrInvalid  = errors.New("invalid")   // 400
	ErrNotFound = errors.New("not found") // 404
	ErrStale    = errors.New("stale")     // 409
	ErrInUse    = errors.New("in use")    // 409
)

type refusal struct {
	kind error
	text string
}

func (e refusal) Error() string { return e.text }
func (e refusal) Unwrap() error { return e.kind }

func invalid(format string, a ...any) error { return refusal{ErrInvalid, fmt.Sprintf(format, a...)} }

// AccountSource lists the defined accounts (*agentaccount.Defs).
type AccountSource interface {
	List() ([]wire.AgentAccountView, error)
}

// AgentSource lists the shared agents (*agents.Catalog).
type AgentSource interface {
	List() ([]wire.AgentView, error)
}

// ItemUsage is the usage of the home rows (*events.Store). AccountItemHours gives the item of each cell. LoginHarnesses
// gives the harnesses with usage and no defined account.
type ItemUsage interface {
	PeriodUsage
	AccountItemHours(ctx context.Context, account string, links usage.AccountLinks, since, until time.Time) ([]usage.UsageCell, error)
	LoginHarnesses(ctx context.Context, links usage.AccountLinks, since, until time.Time) ([]string, error)
}

// loginDays is how far back a harness with usage and no defined account gets a Mac login row.
const loginDays = 31

// Events takes the event rows (*capture.Writer).
type Events interface {
	AddFor(ctx context.Context, s wire.DaemonSession, d wire.EventDraft)
}

// Book reads and writes the rate cards and the pricing of the accounts, and makes the engine.
type Book struct {
	cards    fleet.Collection[wire.RateCard]
	pricing  fleet.Collection[wire.AccountPricing]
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
func NewBook(l *fleet.Records, accounts AccountSource, agents AgentSource, usage ItemUsage, links usage.AccountLinks, ev Events,
	zone func() *time.Location, clock func() time.Time, device func() string) *Book {
	if clock == nil {
		clock = time.Now
	}
	if zone == nil {
		zone = func() *time.Location { return time.Local }
	}
	return &Book{cards: fleet.NewCollection[wire.RateCard](l, wire.CollectionRateCards, device),
		pricing:  fleet.NewCollection[wire.AccountPricing](l, wire.CollectionAgentPrices, device),
		accounts: accounts, agents: agents, usage: usage, links: links, events: ev, zone: zone, clock: clock}
}

// cardRecords reads the cards of the store. withBuiltIn adds the built-in card when no record has its id. The built-in card
// is first, then the other cards by id.
func (b *Book) cardRecords(withBuiltIn bool) (cards []wire.RateCard, edited bool, err error) {
	recs, err := b.cards.All()
	if err != nil {
		return nil, false, err
	}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		cards = append(cards, recs[id])
	}
	_, edited = recs[wire.BuiltInCard]
	if withBuiltIn && !edited {
		cards = append(cards, AnthropicAPI)
	}
	slices.SortStableFunc(cards, func(x, y wire.RateCard) int {
		return cmp.Or(cmp.Compare(b2i(y.ID == wire.BuiltInCard), b2i(x.ID == wire.BuiltInCard)), strings.Compare(x.ID, y.ID))
	})
	return cards, edited, nil
}

func b2i(v bool) int {
	if v {
		return 1
	}
	return 0
}

// Engine reads the two collections and makes an engine for now.
func (b *Book) Engine(_ context.Context) (*Engine, error) {
	e, _, _, _, err := b.engine()
	return e, err
}

func (b *Book) engine() (*Engine, []wire.RateCard, map[string]wire.AccountPricing, bool, error) {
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
func (b *Book) Cost(ctx context.Context, cells []usage.UsageCell, groups int) (wire.UsageCost, []wire.UsageCost, error) {
	e, err := b.Engine(ctx)
	if err != nil {
		return wire.UsageCost{}, nil, err
	}
	return e.Cost(ctx, cells, groups)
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
func (b *Book) Page(ctx context.Context) (wire.PricesPage, error) {
	e, cards, pricing, edited, err := b.engine()
	if err != nil {
		return wire.PricesPage{}, err
	}
	zone, now := b.zone(), b.clock()
	page := wire.PricesPage{At: now.UTC(), TZ: zone.String(), Cards: []wire.RateCardView{}, Accounts: []wire.AccountPriceView{},
		Agents: []wire.AgentPriceView{}, Unpriced: []wire.UnpricedModel{}}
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

// pageAccounts adds the accounts, the Mac login rows and the models with no price to page.
func (b *Book) pageAccounts(ctx context.Context, e *Engine, page *wire.PricesPage, defs []wire.AgentAccountView,
	pricing map[string]wire.AccountPricing, now time.Time) error {
	rows := make([]wire.AgentAccountDef, 0, len(defs))
	for _, d := range defs {
		rows = append(rows, d.Def)
	}
	logins, err := b.loginRows(ctx, pricing, now)
	if err != nil {
		return err
	}
	unpriced := map[string]*wire.UnpricedModel{}
	for _, def := range append(rows, logins...) {
		v, err := b.accountView(ctx, e, def, pricing)
		if err != nil {
			return err
		}
		if v.MacLogin && v.Tokens == 0 && v.Pricing.Kind == wire.PricingNone {
			continue
		}
		page.Accounts = append(page.Accounts, v)
		if err := b.addUnpriced(ctx, e, def.ID, now, unpriced); err != nil {
			return err
		}
	}
	for _, u := range unpriced {
		page.Unpriced = append(page.Unpriced, *u)
	}
	slices.SortFunc(page.Unpriced, func(x, y wire.UnpricedModel) int {
		return cmp.Or(cmp.Compare(y.Tokens, x.Tokens), strings.Compare(x.Model, y.Model))
	})
	return nil
}

// addUnpriced adds the usage of the account in the last 30 days that no card lists.
func (b *Book) addUnpriced(ctx context.Context, e *Engine, account string, now time.Time, unpriced map[string]*wire.UnpricedModel) error {
	cells, err := b.usage.AccountHours(ctx, account, b.links, now.AddDate(0, 0, -30), now)
	if err != nil {
		return err
	}
	for _, c := range cells {
		if e.listed(c.Model, c.Hour) {
			continue
		}
		u := unpriced[c.Model]
		if u == nil {
			u = &wire.UnpricedModel{Model: c.Model, Accounts: []string{}}
			unpriced[c.Model] = u
		}
		u.Tokens += c.Tokens.Total()
		if !slices.Contains(u.Accounts, account) {
			u.Accounts = append(u.Accounts, account)
		}
	}
	return nil
}

// pageAgents adds the agents to page. An agent of a subscription gets the factor of its account row.
func (b *Book) pageAgents(e *Engine, page *wire.PricesPage, defs []wire.AgentAccountView, now time.Time) error {
	agents, err := b.agents.List()
	if err != nil {
		return err
	}
	defByID := map[string]wire.AgentAccountDef{}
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
		var def *wire.AgentAccountDef
		if d, ok := defByID[a.Def.Account]; ok {
			def = &d
		}
		v := e.AgentPrice(a.Def, def, now)
		if f, ok := factors[v.Account]; ok && v.Kind == wire.PricingSubscription {
			v.Factor = &f
		}
		page.Agents = append(page.Agents, v)
	}
	return nil
}

// loginRows gives a def for the Mac login of each harness with usage and no defined account in the last loginDays days,
// or with a login pricing record. The defs are in the order of the harness.
func (b *Book) loginRows(ctx context.Context, pricing map[string]wire.AccountPricing, now time.Time) ([]wire.AgentAccountDef, error) {
	harnesses, err := b.usage.LoginHarnesses(ctx, b.links, now.AddDate(0, 0, -loginDays), now)
	if err != nil {
		return nil, err
	}
	for id := range pricing {
		if h, ok := wire.LoginHarness(id); ok && !slices.Contains(harnesses, h) {
			harnesses = append(harnesses, h)
		}
	}
	slices.Sort(harnesses)
	out := make([]wire.AgentAccountDef, 0, len(harnesses))
	for _, h := range harnesses {
		out = append(out, loginDef(h))
	}
	return out, nil
}

// loginDef is the def of the Mac login row of a harness. The provider picks the reference card.
func loginDef(harness string) wire.AgentAccountDef {
	provider := wire.ProviderAnthropic
	switch harness {
	case "codex":
		provider = wire.ProviderOpenAI
	}
	return wire.AgentAccountDef{ID: wire.LoginAccountID(harness), Label: wire.LoginLabel(harness), Harness: harness, Provider: provider}
}

func (b *Book) cardView(e *Engine, c wire.RateCard, edited bool, pricing map[string]wire.AccountPricing, at *time.Time) wire.RateCardView {
	v := wire.RateCardView{Card: c, BuiltIn: c.ID == wire.BuiltInCard, Dates: []string{}, UsedBy: []string{}, WeighFor: []string{}}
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
		case p.Kind == wire.PricingCard && p.Card == c.ID:
			v.UsedBy = append(v.UsedBy, id)
		case p.Kind == wire.PricingSubscription && (p.WeighCard == c.ID || p.WeighCard == "" && c.ID == wire.BuiltInCard):
			v.WeighFor = append(v.WeighFor, id)
		}
	}
	if at != nil {
		v.InForce = e.inForce(c, *at)
	}
	return v
}

func (b *Book) accountView(ctx context.Context, e *Engine, def wire.AgentAccountDef, pricing map[string]wire.AccountPricing) (wire.AccountPriceView, error) {
	now := b.clock()
	p, ok := pricing[def.ID]
	if !ok {
		p = wire.AccountPricing{Account: def.ID, Kind: wire.PricingNone}
	}
	since, until := Period(p, now, b.zone())
	v := wire.AccountPriceView{Account: def.ID, Label: def.DisplayLabel(), Pricing: p,
		Period: wire.AccountPeriod{Since: since, Until: until, Ended: !now.Before(until)}}
	_, v.MacLogin = wire.LoginHarness(def.ID)
	cells, err := b.usage.AccountItemHours(ctx, def.ID, b.links, since, until)
	if err != nil {
		return v, err
	}
	for _, c := range cells {
		v.Tokens += c.Tokens.Total()
	}
	items := groupByItem(cells)
	total, groups, err := e.Cost(ctx, cells, len(items))
	if err != nil {
		return v, err
	}
	v.Cost = total
	if p.Kind == wire.PricingNone {
		v.ReferenceUSD, v.ReferenceCard = e.Reference(def.Provider, cells)
	}
	v.Example = costExample(items, groups)
	if p.Kind == wire.PricingSubscription {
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
func costExample(items []string, groups []wire.UsageCost) *wire.CostExample {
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
	return &wire.CostExample{Item: items[best], ListUSD: groups[best].ListUSD, USD: groups[best].USD}
}

// Card gives one card. With at, InForce holds the row of that day for each model.
func (b *Book) Card(_ context.Context, id string, at *time.Time) (wire.RateCardView, error) {
	e, cards, pricing, edited, err := b.engine()
	if err != nil {
		return wire.RateCardView{}, err
	}
	for _, c := range cards {
		if c.ID == id {
			return b.cardView(e, c, edited, pricing, at), nil
		}
	}
	return wire.RateCardView{}, refusal{ErrNotFound, fmt.Sprintf("No card %s.", id)}
}

// PutCard checks and saves a card. A body that changes nothing writes nothing. PutCard sets the stamp. via is "import" for
// a card that the user imports.
func (b *Book) PutCard(ctx context.Context, c wire.RateCard, via string, by server.Who) (wire.RateCardView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.Rows == nil {
		c.Rows = []wire.RateRow{}
	}
	if err := c.Check(); err != nil {
		return wire.RateCardView{}, invalid("%s", err)
	}
	cards, _, err := b.cardRecords(true)
	if err != nil {
		return wire.RateCardView{}, err
	}
	i := slices.IndexFunc(cards, func(o wire.RateCard) bool { return o.ID == c.ID })
	had := i >= 0
	var old wire.RateCard
	if had {
		old = cards[i]
	}
	if had && !c.UpdatedAt.IsZero() && c.UpdatedAt.Before(old.UpdatedAt) {
		return wire.RateCardView{}, refusal{ErrStale, fmt.Sprintf("The card %s changed after you read it. Read it again.", c.ID)}
	}
	fields := wire.ChangedFields(old, c)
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
		return wire.RateCardView{}, err
	}
	b.add(ctx, by, cardSaved(c.ID, now, via, had, fields, models))
	return b.Card(ctx, c.ID, nil)
}

// cardSaved gives the event row of a save. had tells that the card was there before.
func cardSaved(id string, now time.Time, via string, had bool, fields, models []string) wire.EventDraft {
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
	return wire.EventDraft{ID: eventID("card", id, now), At: now, Kind: wire.KindPriceChanged, Summary: summary, Payload: mustJSON(pl)}
}

// changedModels gives the models whose rows differ between a and b, sorted.
func changedModels(a, b []wire.RateRow) []string {
	group := func(rows []wire.RateRow) map[string][]wire.RateRow {
		m := map[string][]wire.RateRow{}
		for _, r := range rows {
			m[r.Model] = append(m[r.Model], r)
		}
		for _, rs := range m {
			slices.SortFunc(rs, func(x, y wire.RateRow) int { return strings.Compare(x.ValidFrom, y.ValidFrom) })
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
func (b *Book) RemoveCard(ctx context.Context, id string, by server.Who) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok, err := b.cards.Get(id); !ok {
		if err == nil {
			err = refusal{ErrNotFound, fmt.Sprintf("No card %s.", id)}
		}
		return err
	}
	action := "reset"
	if id != wire.BuiltInCard {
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
			return refusal{ErrInUse, fmt.Sprintf("The card %s is used by the accounts %s. Change them first.", id, strings.Join(users, ", "))}
		}
	}
	now := b.clock().UTC()
	if err := writeError(id, b.cards.Delete(id)); err != nil {
		return err
	}
	b.add(ctx, by, wire.EventDraft{ID: eventID("card", id, now), At: now, Kind: wire.KindPriceChanged, Summary: "Card " + id + " " + action,
		Payload: mustJSON(map[string]any{"target": "card", "card": id, "action": action})})
	return nil
}

// priceAccount gives the def of a defined account, or of the Mac login row of a harness.
func (b *Book) priceAccount(id string) (wire.AgentAccountDef, error) {
	if h, ok := wire.LoginHarness(id); ok {
		return loginDef(h), nil
	}
	defs, err := b.accounts.List()
	if err != nil {
		return wire.AgentAccountDef{}, err
	}
	for _, d := range defs {
		if d.Def.ID == id {
			return d.Def, nil
		}
	}
	return wire.AgentAccountDef{}, refusal{ErrNotFound, fmt.Sprintf("No account %s.", id)}
}

// Pricing gives the pricing of a defined account, or of a Mac login row, with its period, tokens and cost.
func (b *Book) Pricing(ctx context.Context, account string) (wire.AccountPriceView, error) {
	def, err := b.priceAccount(account)
	if err != nil {
		return wire.AccountPriceView{}, err
	}
	e, _, pricing, _, err := b.engine()
	if err != nil {
		return wire.AccountPriceView{}, err
	}
	return b.accountView(ctx, e, def, pricing)
}

// PutPricing checks and saves the pricing of a defined account, or of a Mac login row. A body that changes nothing writes nothing.
func (b *Book) PutPricing(ctx context.Context, p wire.AccountPricing, by server.Who) (wire.AccountPriceView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.checkPricing(p); err != nil {
		return wire.AccountPriceView{}, err
	}
	pricing, err := b.pricing.All()
	if err != nil {
		return wire.AccountPriceView{}, err
	}
	old, had := pricing[p.Account]
	if had && !p.UpdatedAt.IsZero() && p.UpdatedAt.Before(old.UpdatedAt) {
		return wire.AccountPriceView{}, refusal{ErrStale, fmt.Sprintf("The pricing of %s changed after you read it. Read it again.", p.Account)}
	}
	fields := wire.ChangedFields(old, p)
	fields = slices.DeleteFunc(fields, func(f string) bool { return f == "account" || f == "kind" && !had })
	if had && len(fields) == 0 {
		return b.Pricing(ctx, p.Account)
	}
	now := b.clock().UTC()
	p.UpdatedAt, p.UpdatedBy = now, cmp.Or(by.Name, by.Machine)
	if err := writeError(p.Account, b.pricing.Put(p.Account, p)); err != nil {
		return wire.AccountPriceView{}, err
	}
	b.add(ctx, by, pricingSaved(p, now, had, fields))
	return b.Pricing(ctx, p.Account)
}

// checkPricing checks the pricing, its account and its cards.
func (b *Book) checkPricing(p wire.AccountPricing) error {
	if err := p.Check(); err != nil {
		return invalid("%s", err)
	}
	if _, err := b.priceAccount(p.Account); err != nil {
		return err
	}
	cards, _, err := b.cardRecords(true)
	if err != nil {
		return err
	}
	for _, id := range []string{p.Card, p.WeighCard} {
		if id != "" && !slices.ContainsFunc(cards, func(c wire.RateCard) bool { return c.ID == id }) {
			return invalid("The card %s does not exist.", id)
		}
	}
	return nil
}

// pricingSaved gives the event row of a save. had tells that the account had a pricing before.
func pricingSaved(p wire.AccountPricing, now time.Time, had bool, fields []string) wire.EventDraft {
	action, summary := "saved", "Account "+p.Account+" priced as "+string(p.Kind)
	if !had {
		action = "created"
	}
	if p.Kind == wire.PricingNone {
		summary = "Account " + p.Account + " set to not priced"
	}
	pl := map[string]any{"target": "account", "account": p.Account, "action": action, "kind": p.Kind}
	if len(fields) > 0 {
		pl["fields"] = fields
	}
	return wire.EventDraft{ID: eventID("account", p.Account, now), At: now, Kind: wire.KindPriceChanged, Summary: summary, Payload: mustJSON(pl)}
}

// Forget removes the pricing of each account that the home store deleted (store.OpLog.OnApply). Call it on home only.
func (b *Book) Forget(accepted []wire.StoreOp) {
	for _, op := range accepted {
		if op.Op != wire.StoreDelete || op.Collection != wire.CollectionAgentAccounts {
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
		b.add(context.Background(), server.Who{Type: wire.ActorSystem, Via: "daemon"}, wire.EventDraft{ID: eventID("account", op.ID, now), At: now,
			Kind: wire.KindPriceChanged, Summary: "Pricing of account " + op.ID + " removed",
			Payload: mustJSON(map[string]any{"target": "account", "account": op.ID, "action": "removed", "reason": "account-removed"})})
	}
}

// writeError maps the error of a write of the record id to the text for the user.
func writeError(id string, err error) error {
	var bad *fleet.InvalidError
	switch {
	case errors.As(err, &bad):
		return invalid("%s", bad.Text)
	case errors.Is(err, fleet.ErrStale):
		return refusal{ErrStale, fmt.Sprintf("%s changed at the same time. Try again.", id)}
	}
	return err
}

func (b *Book) add(ctx context.Context, by server.Who, d wire.EventDraft) {
	if b.events == nil {
		return
	}
	d.ActorType, d.Actor, d.Via = by.Type, by.Name, by.Via
	b.events.AddFor(ctx, wire.DaemonSession{}, d)
}

func eventID(target, id string, at time.Time) string {
	return "price:" + target + ":" + id + ":" + strconv.FormatInt(at.UnixMilli(), 10)
}

func mustJSON(v any) json.RawMessage {
	out, _ := json.Marshal(v)
	return out
}
