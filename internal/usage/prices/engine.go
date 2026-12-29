package prices

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/usage"
)

const maxUnpricedModels = 20

type factorKey struct {
	account string
	since   int64
}

type factorVal struct {
	factor, weighed, list float64
}

// Engine prices cells for one point in time. Make one for each request: it keeps the factors that it reads.
type Engine struct {
	cards   map[string]*Card
	order   []*Card // the built-in card, then the other cards by id
	pricing map[string]usage.AccountPricing
	usage   ItemUsage
	links   usage.AccountLinks
	zone    *time.Location
	now     time.Time

	mu      sync.Mutex
	factors map[factorKey]factorVal
}

// NewEngine makes an engine. The built-in card is there unless a record has its id. A card or a pricing that fails its check
// is skipped and logged: old bad data must not stop a route.
func NewEngine(cards []usage.RateCard, pricing []usage.AccountPricing, rows ItemUsage, links usage.AccountLinks, zone *time.Location, now time.Time) (*Engine, error) {
	if zone == nil {
		zone = time.UTC
	}
	e := &Engine{cards: map[string]*Card{}, pricing: map[string]usage.AccountPricing{}, usage: rows, links: links, zone: zone, now: now,
		factors: map[factorKey]factorVal{}}
	if !slices.ContainsFunc(cards, func(c usage.RateCard) bool { return c.ID == usage.BuiltInCard }) {
		cards = append([]usage.RateCard{AnthropicAPI()}, cards...)
	}
	for _, rc := range cards {
		c, err := NewCard(rc)
		if err != nil {
			slog.Warn("prices: skip a rate card", "card", rc.ID, "err", err)
			continue
		}
		e.cards[rc.ID] = c
	}
	first := func(c *Card) int {
		if c.card.ID == usage.BuiltInCard {
			return 0
		}
		return 1
	}
	e.order = slices.SortedFunc(maps.Values(e.cards), func(a, b *Card) int {
		return cmp.Or(first(a)-first(b), strings.Compare(a.card.ID, b.card.ID))
	})
	for _, p := range pricing {
		if err := p.Check(); err != nil {
			slog.Warn("prices: skip a pricing", "account", p.Account, "err", err)
			continue
		}
		e.pricing[p.Account] = p
	}
	return e, nil
}

func (e *Engine) weighCard(p usage.AccountPricing) *Card {
	if p.WeighCard == "" {
		return e.cards[usage.BuiltInCard]
	}
	return e.cards[p.WeighCard]
}

type tally struct {
	parts       CostParts
	list        float64
	provisional bool
	unTokens    int64
	unModels    map[string]bool
}

func (t *tally) add(o tally) {
	t.parts.Add(o.parts)
	t.list += o.list
	t.provisional = t.provisional || o.provisional
	t.unTokens += o.unTokens
	for m := range o.unModels {
		if t.unModels == nil {
			t.unModels = map[string]bool{}
		}
		t.unModels[m] = true
	}
}

// round6 rounds half away from zero to 6 decimals. It gives no negative zero.
func round6(v float64) float64 {
	r := math.Round(v*1e6) / 1e6
	if r == 0 {
		return 0
	}
	return r
}

func (t tally) cost() usage.UsageCost {
	c := usage.UsageCost{USD: round6(t.parts.Sum()), ListUSD: round6(t.list), Provisional: t.provisional, UnpricedTokens: t.unTokens,
		ByKind: &usage.CostKinds{Input: round6(t.parts.Input), Output: round6(t.parts.Output), CacheRead: round6(t.parts.CacheRead),
			CacheWrite5m: round6(t.parts.CacheWrite5m), CacheWrite1h: round6(t.parts.CacheWrite1h)}}
	for m := range t.unModels {
		c.UnpricedModels = append(c.UnpricedModels, m)
	}
	slices.Sort(c.UnpricedModels)
	if len(c.UnpricedModels) > maxUnpricedModels {
		c.UnpricedModels = c.UnpricedModels[:maxUnpricedModels]
	}
	return c
}

func unpriced(t usage.TokenCounts, model string) tally {
	out := tally{unTokens: t.Total()}
	if model != "" {
		out.unModels = map[string]bool{model: true}
	}
	return out
}

// Cost prices the cells. It gives the cost of all cells and of each group (a cell with Group -1 is in the total only).
// Each money value has 6 decimals: round half away from zero, once for each sum.
func (e *Engine) Cost(ctx context.Context, cells []usage.UsageCell, groups int) (total usage.UsageCost, byGroup []usage.UsageCost, err error) {
	return sum(cells, groups, func(c usage.UsageCell) (tally, error) { return e.cell(ctx, c) })
}

// ListCost prices the cells at the list price, as Cost does. It ignores the pricing of the accounts.
func (e *Engine) ListCost(_ context.Context, cells []usage.UsageCell, groups int) (total usage.UsageCost, byGroup []usage.UsageCost, err error) {
	return sum(cells, groups, func(c usage.UsageCell) (tally, error) {
		day := c.Hour.In(e.zone)
		card := e.cardOf(c.Model, day)
		if card == nil {
			return unpriced(c.Tokens, c.Model), nil
		}
		list, _ := card.List(c.Model, day, c.Tokens) // the card has a row for the model
		return tally{parts: list, list: list.Sum()}, nil
	})
}

// sum adds the price of each cell to the total and to its group.
func sum(cells []usage.UsageCell, groups int, price func(usage.UsageCell) (tally, error)) (usage.UsageCost, []usage.UsageCost, error) {
	var all tally
	parts := make([]tally, groups)
	for _, c := range cells {
		t, err := price(c)
		if err != nil {
			return usage.UsageCost{}, nil, err
		}
		all.add(t)
		if c.Group >= 0 && c.Group < groups {
			parts[c.Group].add(t)
		}
	}
	byGroup := make([]usage.UsageCost, groups)
	for i, t := range parts {
		byGroup[i] = t.cost()
	}
	return all.cost(), byGroup, nil
}

func (e *Engine) cell(ctx context.Context, c usage.UsageCell) (tally, error) {
	p, ok := e.pricing[c.Account]
	if c.Account == "" || !ok {
		return unpriced(c.Tokens, ""), nil
	}
	day := c.Hour.In(e.zone)
	switch p.Kind {
	case usage.PricingCard:
		card := e.cards[p.Card]
		if card == nil {
			return unpriced(c.Tokens, c.Model), nil
		}
		list, ok := card.List(c.Model, day, c.Tokens)
		if !ok {
			return unpriced(c.Tokens, c.Model), nil
		}
		return tally{parts: list.Scale(discount(card.card.DiscountPct) * discount(p.DiscountPct)), list: list.Sum()}, nil
	case usage.PricingSubscription:
		card := e.weighCard(p)
		if card == nil {
			return unpriced(c.Tokens, c.Model), nil
		}
		f, err := e.factor(ctx, c.Account, p, c.Hour)
		if err != nil {
			return tally{}, err
		}
		weighed, listed := card.weighParts(c.Model, day, c.Tokens)
		t := tally{parts: weighed.Scale(f.factor)}
		_, until := Period(p, c.Hour, e.zone)
		t.provisional = until.After(e.now)
		if listed {
			t.list = weighed.Sum()
		} else {
			t.unModels = map[string]bool{c.Model: true}
		}
		return t, nil
	}
	return unpriced(c.Tokens, ""), nil
}

func discount(pct *float64) float64 {
	if pct == nil {
		return 1
	}
	return 1 - *pct/100
}

// Factor gives the factor of the subscription period that holds at: the fee divided by the weighed value of all rows of
// the account in that period. weighedUsd and listUsd are the weighed value and the list value of those rows. An account
// with no subscription gives zeros. A period with no rows gives factor 0.
func (e *Engine) Factor(ctx context.Context, account string, at time.Time) (factor, weighedUsd, listUsd float64, since, until time.Time, err error) {
	p, ok := e.pricing[account]
	if !ok || p.Kind != usage.PricingSubscription {
		return 0, 0, 0, time.Time{}, time.Time{}, nil
	}
	f, err := e.factor(ctx, account, p, at)
	since, until = Period(p, at, e.zone)
	return f.factor, f.weighed, f.list, since, until, err
}

func (e *Engine) factor(ctx context.Context, account string, p usage.AccountPricing, at time.Time) (factorVal, error) {
	since, until := Period(p, at, e.zone)
	key := factorKey{account, since.UnixMilli()}
	e.mu.Lock()
	defer e.mu.Unlock()
	if f, ok := e.factors[key]; ok {
		return f, nil
	}
	var cells []usage.UsageCell
	if e.weighCard(p) != nil && e.usage != nil {
		hours, err := e.usage.ReadHours(ctx, account, since, until)
		if err != nil {
			return factorVal{}, err
		}
		cells = hours.Cells(account, e.links, since, until, false)
	}
	f := e.spread(p, cells)
	e.factors[key] = f
	return f, nil
}

// keepFactor keeps the factor of the subscription period that holds at, from the cells of that period with no item.
// Then the engine does not read them.
func (e *Engine) keepFactor(account string, at time.Time, cells []usage.UsageCell) {
	p, ok := e.pricing[account]
	if !ok || p.Kind != usage.PricingSubscription {
		return
	}
	since, _ := Period(p, at, e.zone)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.factors[factorKey{account, since.UnixMilli()}] = e.spread(p, cells)
}

// spread gives the factor of a subscription from the cells of one period.
func (e *Engine) spread(p usage.AccountPricing, cells []usage.UsageCell) factorVal {
	var f factorVal
	card := e.weighCard(p)
	if card == nil {
		return f
	}
	for _, c := range cells {
		w, listed := card.weighParts(c.Model, c.Hour.In(e.zone), c.Tokens)
		f.weighed += w.Sum()
		if listed {
			f.list += w.Sum()
		}
	}
	if f.weighed > 0 && p.Fee != nil {
		f.factor = *p.Fee / f.weighed
	}
	return f
}

// AgentPrice gives the price of an agent: the pricing of its account and the row of its model on day (agentModel).
// The factor is not set: it needs the usage.
func (e *Engine) AgentPrice(a agent.AgentDef, def *agent.AgentAccountDef, day time.Time) usage.AgentPriceView {
	v := usage.AgentPriceView{Agent: a.Name, Account: a.Account, Kind: usage.PricingNone}
	if v.Account == "" && a.CLI != "" {
		v.Account = agent.LoginAccountID(a.CLI)
	}
	p, ok := e.pricing[v.Account]
	if v.Account == "" || !ok {
		return v
	}
	var card *Card
	switch p.Kind {
	case usage.PricingCard:
		v.Kind, v.Card, v.DiscountPct, card = p.Kind, p.Card, p.DiscountPct, e.cards[p.Card]
	case usage.PricingSubscription:
		v.Kind, v.Fee, card = p.Kind, p.Fee, e.weighCard(p)
		v.Period = p.Period
		if v.Period == "" {
			v.Period = usage.PeriodMonthly
		}
	default:
		return v
	}
	if a.Model == "" {
		return v
	}
	day = day.In(e.zone)
	v.Model = agentModel(a.Model, def, card, day)
	if card != nil {
		if r, ok := card.Row(v.Model, day); ok {
			v.Row = &r
		}
	}
	return v
}

// agentModel gives the model of an agent. The model of an alias (opus, sonnet, haiku, fable) comes from the models of the
// account, else from the row of the card with the latest validFrom among the models that start with claude-<alias>-.
func agentModel(model string, def *agent.AgentAccountDef, card *Card, day time.Time) string {
	alias := usage.NormalModel(model)
	switch alias {
	case "opus", "sonnet", "haiku", "fable":
	default:
		return model
	}
	if def != nil && def.Models[alias] != "" {
		return def.Models[alias]
	}
	if card != nil {
		if r, ok := card.latest("claude-"+alias+"-", day); ok {
			return r.Model
		}
	}
	return model
}

// inForce gives the row of the day for each model of c. nil: the engine skips the card.
func (e *Engine) inForce(c usage.RateCard, day time.Time) []usage.RateRow {
	card := e.cards[c.ID]
	if card == nil {
		return nil
	}
	var out []usage.RateRow
	seen := map[string]bool{}
	for _, r := range c.Rows {
		if seen[r.Model] {
			continue
		}
		seen[r.Model] = true
		if row, ok := card.Row(r.Model, day.In(e.zone)); ok {
			out = append(out, row)
		}
	}
	return out
}

// Reference gives the value of the cells on the reference card of the provider, and the id of that card: the built-in card
// for anthropic, else the first card of the provider by id, else the built-in card. nil: no cell has a row on it.
func (e *Engine) Reference(provider agent.AgentProvider, cells []usage.UsageCell) (*float64, string) {
	card := e.cards[usage.BuiltInCard]
	if provider != "" && provider != agent.ProviderAnthropic {
		for _, id := range slices.Sorted(maps.Keys(e.cards)) {
			if c := e.cards[id]; id != usage.BuiltInCard && c.card.Provider == string(provider) {
				card = c
				break
			}
		}
	}
	if card == nil {
		return nil, ""
	}
	var sum CostParts
	listed := false
	for _, c := range cells {
		if p, ok := card.List(c.Model, c.Hour.In(e.zone), c.Tokens); ok {
			sum.Add(p)
			listed = true
		}
	}
	if !listed {
		return nil, ""
	}
	v := round6(sum.Sum())
	return &v, card.card.ID
}

// cardOf gives the first card of e.order that has a row for the model on day, or nil.
func (e *Engine) cardOf(model string, day time.Time) *Card {
	for _, c := range e.order {
		if _, ok := c.Row(model, day.In(e.zone)); ok {
			return c
		}
	}
	return nil
}
