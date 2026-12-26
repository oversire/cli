package usage

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/agent"
)

// The prices of the agent accounts and the estimated cost. USD only. Contract: contract/schema/store.json (RateRow,
// RateCard, AccountPricing), token-usage.json (CostKinds, UsageCost) and prices.json.
// The home daemon calculates the cost in one place and never stores it.

const (
	// CollectionRateCards is the home store collection of the rate cards. The id is the card id.
	CollectionRateCards = "rate-cards"
	// CollectionAgentPrices is the home store collection of the account pricing. The id is the account id.
	CollectionAgentPrices = "agent-prices"
	// BuiltInCard is the id of the built-in reference card. A store record with this id replaces it.
	BuiltInCard = "anthropic-api"

	MaxCardRows = 500
	MaxFee      = 100000
)

// PricingKind tells how an account is priced. Open set.
type PricingKind string

const (
	PricingSubscription PricingKind = "subscription" // a fee for each period, spread over the work of the period
	PricingCard         PricingKind = "card"         // a rate card: a price for each 1M tokens of each model
	PricingNone         PricingKind = "none"         // no price: the tokens show as not priced
)

// PricePeriod is the period of a subscription fee. Open set.
type PricePeriod string

const (
	PeriodMonthly PricePeriod = "monthly"
	PeriodYearly  PricePeriod = "yearly"
)

// One price row of a rate card: the price of one model from one day. USD for each 1M tokens, at most 6 decimals. A
// card refuses two rows with the same normal model and the same validFrom. A model that no row matches has no
// price on the card.
//
//contract:store
type RateRow struct {
	// A model id. A usage model matches the row with an equal id, else the row with an equal normal form (lower
	// case, no [..] suffix, no vendor prefix, no date or Bedrock suffix).
	Model string `json:"model" contract:"minLength=1 maxLength=200 pattern=^[^\\u0000-\\u001f\\u007f]+$"`
	// The first day of the row, YYYY-MM-DD. The row with the latest validFrom on or before the day of the tokens
	// applies. Before the first validFrom of a model, its first row applies.
	ValidFrom string  `json:"validFrom" contract:"pattern=^\\d{4}-\\d{2}-\\d{2}$ format=date"`
	Input     float64 `json:"input" contract:"minimum=0 maximum=10000"`
	// Includes the reasoning tokens.
	Output float64 `json:"output" contract:"minimum=0 maximum=10000"`
	// Cache write, 5 minute time to live.
	Write5m float64 `json:"write5m" contract:"minimum=0 maximum=10000"`
	// Cache write, 1 hour time to live.
	Write1h   float64 `json:"write1h" contract:"minimum=0 maximum=10000"`
	CacheRead float64 `json:"cacheRead" contract:"minimum=0 maximum=10000"`
	Note      string  `json:"note,omitempty" contract:"minLength=1 maxLength=120"`
}

// Collection rate-cards. The id is id. The prices of the models for each 1M tokens, with a start day for each
// price. USD only. The id anthropic-api replaces the built-in reference card.
//
//contract:store
type RateCard struct {
	ID   string `json:"id" contract:"ref=RateCardID"`
	Name string `json:"name" contract:"minLength=1 maxLength=80"`
	// An AgentProvider raw value. Open set.
	Provider string `json:"provider,omitempty" contract:"minLength=1 maxLength=40"`
	// A discount for all the models of the card.
	DiscountPct *float64 `json:"discountPct,omitempty" contract:"minimum=0 maximum=100"`
	// The model of the row whose input price is one weight unit for a model with no row (a subscription spread).
	BaseModel string    `json:"baseModel,omitempty" contract:"minLength=1 maxLength=200"`
	Rows      []RateRow `json:"rows" contract:"maxItems=500"`
	UpdatedAt time.Time `json:"updatedAt"`
	// The machine of the last edit.
	UpdatedBy string `json:"updatedBy,omitempty" contract:"minLength=1 maxLength=200"`
}

// Collection agent-prices. The id is account. How one defined account is priced. subscription needs fee. card
// needs card. none has no other field. The rules by kind are in the checks of each language, not here. A change
// applies to all past usage. USD only.
//
//contract:store
type AccountPricing struct {
	Account string      `json:"account" contract:"ref=AgentAccountDefID"`
	Kind    PricingKind `json:"kind"`
	// USD for each period. subscription only. At most 6 decimals.
	Fee *float64 `json:"fee,omitempty" contract:"maximum=100000 exclusiveMinimum=0"` // subscription: USD for each period
	// subscription only. Absent: monthly.
	Period PricePeriod `json:"period,omitempty"` // subscription. Empty: monthly
	// subscription only. A day later than the end of a month uses the last day. Absent: 1.
	RenewDay *int `json:"renewDay,omitempty" contract:"minimum=1 maximum=31"` // subscription. Absent: 1
	// yearly only. Absent: 1.
	RenewMonth *int `json:"renewMonth,omitempty" contract:"minimum=1 maximum=12"` // yearly. Absent: 1
	// subscription only. The card that weighs the tokens. Absent: anthropic-api.
	WeighCard string `json:"weighCard,omitempty" contract:"ref=RateCardID"` // subscription. Empty: anthropic-api
	// card only. The rate card of the account.
	Card string `json:"card,omitempty" contract:"ref=RateCardID"` // card kind
	// card only. It multiplies with the discount of the card.
	DiscountPct *float64  `json:"discountPct,omitempty" contract:"minimum=0 maximum=100"` // card kind; multiplies with the discount of the card
	UpdatedAt   time.Time `json:"updatedAt"`
	// The machine of the last edit.
	UpdatedBy string `json:"updatedBy,omitempty" contract:"minLength=1 maxLength=200"`
}

// The parts of UsageCost.usd, for each token kind. USD.
//
//contract:token-usage
type CostKinds struct {
	Input float64 `json:"input" contract:"minimum=0"`
	// Includes the reasoning tokens.
	Output       float64 `json:"output" contract:"minimum=0"`
	CacheRead    float64 `json:"cacheRead" contract:"minimum=0"`
	CacheWrite5m float64 `json:"cacheWrite5m" contract:"minimum=0"`
	CacheWrite1h float64 `json:"cacheWrite1h" contract:"minimum=0"`
}

// The estimated cost of a group of rows. USD, at most 6 decimals. Only the home daemon calculates it, when a
// reader asks with cost=1. A row never holds a cost. usd is an estimate: a subscription spreads its fee over the
// work of its period, and it is provisional until the period ends.
//
//contract:token-usage
type UsageCost struct {
	// The estimate.
	USD float64 `json:"usd" contract:"minimum=0"`
	// The value at list price of the priced tokens: the tokens that the weigh card or the rate card prices.
	ListUSD float64 `json:"listUsd" contract:"minimum=0"`
	// True when the period of a subscription in the group has not ended.
	Provisional bool `json:"provisional"`
	// The tokens with no cost: an account with no pricing, or a model with no row on the rate card of the account.
	UnpricedTokens int64 `json:"unpricedTokens" contract:"minimum=0"`
	// The models with no row on the card, at most 20. A subscription still gives these models a cost, by fixed
	// kind weights.
	UnpricedModels []string   `json:"unpricedModels,omitempty" contract:"maxItems=20 items.minLength=1"`
	ByKind         *CostKinds `json:"byKind,omitempty"`
}

// One rate card with what the home daemon knows about it. builtIn: the card is the built-in Anthropic API card
// (id anthropic-api), edited or not. edited: a store record replaces the built-in card. dates: the distinct
// validFrom days of the rows, in order. usedBy: the accounts with this card as their rate card. weighFor: the
// subscriptions that weigh their tokens with this card. inForce: only when the request has at: one row for each
// model, the row of that day.
//
//contract:prices
type RateCardView struct {
	Card     RateCard  `json:"card" contract:"ref=store.RateCard"`
	BuiltIn  bool      `json:"builtIn"`
	Edited   bool      `json:"edited"`
	Dates    []string  `json:"dates" contract:"items.ref=Day"`
	UsedBy   []string  `json:"usedBy" contract:"items.ref=store.AgentAccountDefID"`
	WeighFor []string  `json:"weighFor" contract:"items.ref=store.AgentAccountDefID"`
	InForce  []RateRow `json:"inForce,omitempty" contract:"items.ref=store.RateRow"`
}

// The period of an account now. A subscription: the period of its fee. A rate card: the calendar month in the
// time zone of home. ended: the period has ended at the time of the answer.
//
//contract:prices
type AccountPeriod struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	Ended bool      `json:"ended"`
}

// The item with the largest list value of the account in the period, with its list value and its cost.
//
//contract:prices
type CostExample struct {
	Item    string  `json:"item" contract:"minLength=1"`
	ListUSD float64 `json:"listUsd" contract:"minimum=0"`
	USD     float64 `json:"usd" contract:"minimum=0"`
}

// One defined account, or the Mac login of one harness, with its pricing, its tokens and its cost in the period.
// pricing has kind none when no record exists. factor and weighedUsd: only for a subscription. factor is fee
// divided by weighedUsd. weighedUsd is the sum of the weighed values of all rows of the account in the period.
// example: absent when the period has no item. macLogin: the row is the usage with no defined account of one
// harness; the account is <harness>:login. referenceUsd and referenceCard: kind none only, when the tokens have a
// price on the reference card of the provider (the built-in card for anthropic, else the first card of the
// provider, else the built-in card).
//
//contract:prices
type AccountPriceView struct {
	Account string         `json:"account" contract:"ref=store.AgentAccountDefID"`
	Label   string         `json:"label,omitempty" contract:"minLength=1 maxLength=80"`
	Pricing AccountPricing `json:"pricing" contract:"ref=store.AccountPricing"`
	Period  AccountPeriod  `json:"period"`
	// The total tokens of the period: input, output, cache read and cache write. Not reasoning.
	Tokens     int64        `json:"tokens" contract:"minimum=0"`
	Cost       UsageCost    `json:"cost" contract:"ref=token-usage.UsageCost"`
	Factor     *float64     `json:"factor,omitempty" contract:"minimum=0"`
	WeighedUSD *float64     `json:"weighedUsd,omitempty" contract:"minimum=0"`
	Example    *CostExample `json:"example,omitempty"`
	MacLogin   bool         `json:"macLogin,omitempty"`
	// Go-only: the value of the tokens on ReferenceCard.
	ReferenceUSD  *float64 `json:"referenceUsd,omitempty" contract:"minimum=0"`
	ReferenceCard string   `json:"referenceCard,omitempty" contract:"ref=store.RateCardID"`
}

// The price of one agent: the pricing of its account plus the row of its model, today. An agent with no account
// and a harness has the account <harness>:login, the Mac login row. row: on the rate card of the account (kind
// card) or on the weigh card (kind subscription). Absent: no model on the agent, or no row. discountPct: the
// discount of the account (kind card). fee, period and factor: kind subscription.
//
//contract:prices
type AgentPriceView struct {
	Agent       string      `json:"agent" contract:"minLength=1 maxLength=200"`
	Account     string      `json:"account,omitempty" contract:"ref=store.AgentAccountDefID"`
	Kind        PricingKind `json:"kind"`
	Card        string      `json:"card,omitempty" contract:"ref=store.RateCardID"`
	Model       string      `json:"model,omitempty" contract:"minLength=1 maxLength=200"`
	Row         *RateRow    `json:"row,omitempty" contract:"ref=store.RateRow"`
	DiscountPct *float64    `json:"discountPct,omitempty" contract:"minimum=0 maximum=100"`
	Fee         *float64    `json:"fee,omitempty" contract:"exclusiveMinimum=0"`
	Period      PricePeriod `json:"period,omitempty"`
	Factor      *float64    `json:"factor,omitempty" contract:"minimum=0"`
}

// A model with tokens in the last 30 days and no row on any card.
//
//contract:prices
type UnpricedModel struct {
	Model    string   `json:"model" contract:"minLength=1"`
	Tokens   int64    `json:"tokens" contract:"minimum=0"`
	Accounts []string `json:"accounts"`
}

// The answer of GET /v1/prices. at: the time of the answer. tz: the time zone of home, for the days of the rows
// and for the period of a rate card account. accounts: the defined accounts, then one macLogin row for each
// harness with usage and no defined account in the last 31 days, or with a login pricing of kind subscription or
// card. A login row with no tokens in its period and no price is not in the list.
//
//contract:prices
type PricesPage struct {
	At       time.Time          `json:"at"`
	TZ       string             `json:"tz" contract:"minLength=1"`
	Cards    []RateCardView     `json:"cards"`
	Accounts []AccountPriceView `json:"accounts"`
	Agents   []AgentPriceView   `json:"agents"`
	Unpriced []UnpricedModel    `json:"unpriced"`
}

var (
	cardID       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	modelBracket = regexp.MustCompile(`\[[^\]]*\]$`)
	bedrockHead  = regexp.MustCompile(`^(us|eu|apac|global)\.`)
	bedrockTail  = regexp.MustCompile(`-v\d+(:\d+)?$`)
	modelDate    = regexp.MustCompile(`[@-]\d{8}$`)
)

// ValidCardID reports whether s is a rate card id.
func ValidCardID(s string) bool { return cardID.MatchString(s) }

// NormalModel gives the compare form of a model id: lower case, no [..] suffix, no vendor prefix, no Bedrock
// or date suffix. A prefix does not match: claude-opus-5 stays apart from claude-opus-5-5.
func NormalModel(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	s = modelBracket.ReplaceAllString(s, "")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = bedrockHead.ReplaceAllString(s, "")
	s = strings.TrimPrefix(s, "anthropic.")
	s = bedrockTail.ReplaceAllString(s, "")
	return modelDate.ReplaceAllString(s, "")
}

func inRange(v, lo, hi float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= lo && v <= hi
}

// money reports whether v is in [lo, hi] with at most 6 decimals.
func money(v, lo, hi float64) bool {
	return inRange(v, lo, hi) && math.Abs(v*1e6-math.Round(v*1e6)) < 0.01
}

func validDay(s string) bool {
	if len(s) != 10 {
		return false
	}
	t, err := time.Parse("2006-01-02", s)
	return err == nil && t.Format("2006-01-02") == s
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

// Problems gives the problems of the card, one line each, in a fixed order. The Swift RateCard.problems gives the same lines.
func (c RateCard) Problems() []string {
	out := c.headProblems()
	out = append(out, c.baseModelProblems()...)
	if len(c.Rows) > MaxCardRows {
		out = append(out, fmt.Sprintf("A card has at most %d rows.", MaxCardRows))
	}
	for i, r := range c.Rows {
		out = append(out, r.problems(i+1)...)
	}
	return append(out, c.repeatProblems()...)
}

func (c RateCard) headProblems() []string {
	var out []string
	if !ValidCardID(c.ID) {
		out = append(out, "The card id has 1 to 48 characters: a-z, 0-9 and -.")
	}
	if n := utf8.RuneCountInString(c.Name); n < 1 || n > 80 {
		out = append(out, "The name has 1 to 80 characters.")
	}
	if n := utf8.RuneCountInString(c.Provider); c.Provider != "" && n > 40 {
		out = append(out, "The provider has 1 to 40 characters.")
	}
	if c.DiscountPct != nil && !inRange(*c.DiscountPct, 0, 100) {
		out = append(out, "The discount is a number from 0 to 100.")
	}
	return out
}

func (c RateCard) baseModelProblems() []string {
	b := c.BaseModel
	if b == "" {
		return nil
	}
	if utf8.RuneCountInString(b) > 200 {
		return []string{"The base model has 1 to 200 characters."}
	}
	for _, r := range c.Rows {
		if r.Model == b || NormalModel(r.Model) == NormalModel(b) {
			return nil
		}
	}
	return []string{fmt.Sprintf("The base model %s has no row.", b)}
}

// problems gives the problems of row n of a card.
func (r RateRow) problems(n int) []string {
	var out []string
	if m := utf8.RuneCountInString(r.Model); m < 1 || m > 200 || hasControl(r.Model) {
		out = append(out, fmt.Sprintf("Row %d: the model has 1 to 200 characters, with no control character.", n))
	}
	if !validDay(r.ValidFrom) {
		out = append(out, fmt.Sprintf("Row %d: validFrom is a day, YYYY-MM-DD.", n))
	}
	for _, p := range []struct {
		key string
		v   float64
	}{{"input", r.Input}, {"output", r.Output}, {"write5m", r.Write5m}, {"write1h", r.Write1h}, {"cacheRead", r.CacheRead}} {
		if !money(p.v, 0, 10000) {
			out = append(out, fmt.Sprintf("Row %d: %s is a number from 0 to 10000 with at most 6 decimals.", n, p.key))
		}
	}
	if r.Note != "" && utf8.RuneCountInString(r.Note) > 120 {
		out = append(out, fmt.Sprintf("Row %d: the note has 1 to 120 characters.", n))
	}
	return out
}

// repeatProblems gives one line for each row with the model and the day of an earlier row.
func (c RateCard) repeatProblems() []string {
	type seenRow struct {
		row   int
		model string
	}
	var out []string
	seen := map[string]seenRow{}
	for i, r := range c.Rows {
		key := NormalModel(r.Model) + "|" + r.ValidFrom
		if first, ok := seen[key]; ok {
			out = append(out, fmt.Sprintf("Rows %d and %d: the models %s and %s are the same model on %s.", first.row, i+1, first.model, r.Model, r.ValidFrom))
		} else {
			seen[key] = seenRow{i + 1, r.Model}
		}
	}
	return out
}

// Check gives an error with all the problems of the card, or nil.
func (c RateCard) Check() error { return joinProblems(c.Problems()) }

// Problems gives the problems of the pricing, one line each, in a fixed order. The Swift AccountPricing.problems gives the same lines.
func (p AccountPricing) Problems() []string {
	var out []string
	if !agent.ValidAccountID(p.Account) {
		out = append(out, "The account id is <harness>:<name>, for example claude:btd.")
	}
	if p.Card != "" && !ValidCardID(p.Card) {
		out = append(out, "The card id has 1 to 48 characters: a-z, 0-9 and -.")
	}
	if p.WeighCard != "" && !ValidCardID(p.WeighCard) {
		out = append(out, "The weigh card id has 1 to 48 characters: a-z, 0-9 and -.")
	}
	switch p.Kind {
	case PricingSubscription:
		return append(out, p.subscriptionProblems()...)
	case PricingCard:
		return append(out, p.cardProblems()...)
	case PricingNone:
		return append(out, p.noneProblems()...)
	}
	return append(out, "The kind is subscription, card or none.")
}

// pricingField is one optional field of AccountPricing and whether it is set.
type pricingField struct {
	name    string
	present bool
}

// onlyFor gives one line for each set field that belongs only to kind.
func onlyFor(kind PricingKind, fields ...pricingField) []string {
	var out []string
	for _, f := range fields {
		if f.present {
			out = append(out, fmt.Sprintf("%s is only for the kind %s.", f.name, kind))
		}
	}
	return out
}

func (p AccountPricing) subscriptionProblems() []string {
	var out []string
	if p.Fee == nil {
		out = append(out, "A subscription needs a fee.")
	} else if !money(*p.Fee, 0.000001, MaxFee) {
		out = append(out, "The fee is a number above 0 and at most 100000, with at most 6 decimals.")
	}
	if p.Period != "" && p.Period != PeriodMonthly && p.Period != PeriodYearly {
		out = append(out, "The period is monthly or yearly.")
	}
	if p.RenewDay != nil && (*p.RenewDay < 1 || *p.RenewDay > 31) {
		out = append(out, "The renew day is a number from 1 to 31.")
	}
	if p.RenewMonth != nil {
		if p.Period != PeriodYearly {
			out = append(out, "renewMonth is only for the period yearly.")
		} else if *p.RenewMonth < 1 || *p.RenewMonth > 12 {
			out = append(out, "The renew month is a number from 1 to 12.")
		}
	}
	return append(out, onlyFor(PricingCard, pricingField{"card", p.Card != ""}, pricingField{"discountPct", p.DiscountPct != nil})...)
}

func (p AccountPricing) cardProblems() []string {
	var out []string
	if p.Card == "" {
		out = append(out, "A rate card account needs a card.")
	}
	if p.DiscountPct != nil && !inRange(*p.DiscountPct, 0, 100) {
		out = append(out, "The discount is a number from 0 to 100.")
	}
	return append(out, onlyFor(PricingSubscription, pricingField{"fee", p.Fee != nil}, pricingField{"period", p.Period != ""},
		pricingField{"renewDay", p.RenewDay != nil}, pricingField{"renewMonth", p.RenewMonth != nil},
		pricingField{"weighCard", p.WeighCard != ""})...)
}

func (p AccountPricing) noneProblems() []string {
	var out []string
	for _, f := range []pricingField{{"fee", p.Fee != nil}, {"period", p.Period != ""}, {"renewDay", p.RenewDay != nil},
		{"renewMonth", p.RenewMonth != nil}, {"weighCard", p.WeighCard != ""}, {"card", p.Card != ""},
		{"discountPct", p.DiscountPct != nil}} {
		if f.present {
			out = append(out, f.name+" is not for the kind none.")
		}
	}
	return out
}

// Check gives an error with all the problems of the pricing, or nil.
func (p AccountPricing) Check() error { return joinProblems(p.Problems()) }

func joinProblems(p []string) error {
	if len(p) == 0 {
		return nil
	}
	return errors.New(strings.Join(p, " "))
}
