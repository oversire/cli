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

// RateRow is the price of one model from one day. USD for each 1M tokens. Output includes the reasoning tokens.
type RateRow struct {
	Model     string  `json:"model"`
	ValidFrom string  `json:"validFrom"` // YYYY-MM-DD
	Input     float64 `json:"input"`
	Output    float64 `json:"output"`
	Write5m   float64 `json:"write5m"`
	Write1h   float64 `json:"write1h"`
	CacheRead float64 `json:"cacheRead"`
	Note      string  `json:"note,omitempty"`
}

// RateCard is a record of the collection rate-cards.
type RateCard struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Provider    string    `json:"provider,omitempty"`
	DiscountPct *float64  `json:"discountPct,omitempty"`
	BaseModel   string    `json:"baseModel,omitempty"` // the row whose input price is one weight unit for a model with no row
	Rows        []RateRow `json:"rows"`
	UpdatedAt   time.Time `json:"updatedAt"`
	UpdatedBy   string    `json:"updatedBy,omitempty"`
}

// AccountPricing is a record of the collection agent-prices. The id is Account.
type AccountPricing struct {
	Account     string      `json:"account"`
	Kind        PricingKind `json:"kind"`
	Fee         *float64    `json:"fee,omitempty"`         // subscription: USD for each period
	Period      PricePeriod `json:"period,omitempty"`      // subscription. Empty: monthly
	RenewDay    *int        `json:"renewDay,omitempty"`    // subscription. Absent: 1
	RenewMonth  *int        `json:"renewMonth,omitempty"`  // yearly. Absent: 1
	WeighCard   string      `json:"weighCard,omitempty"`   // subscription. Empty: anthropic-api
	Card        string      `json:"card,omitempty"`        // card kind
	DiscountPct *float64    `json:"discountPct,omitempty"` // card kind; multiplies with the discount of the card
	UpdatedAt   time.Time   `json:"updatedAt"`
	UpdatedBy   string      `json:"updatedBy,omitempty"`
}

// CostKinds are the parts of UsageCost.USD for each token kind.
type CostKinds struct {
	Input        float64 `json:"input"`
	Output       float64 `json:"output"`
	CacheRead    float64 `json:"cacheRead"`
	CacheWrite5m float64 `json:"cacheWrite5m"`
	CacheWrite1h float64 `json:"cacheWrite1h"`
}

// UsageCost is the estimated cost of a group of rows.
type UsageCost struct {
	USD            float64    `json:"usd"`
	ListUSD        float64    `json:"listUsd"` // the value at list price of the priced tokens
	Provisional    bool       `json:"provisional"`
	UnpricedTokens int64      `json:"unpricedTokens"`
	UnpricedModels []string   `json:"unpricedModels,omitempty"` // at most 20
	ByKind         *CostKinds `json:"byKind,omitempty"`
}

// RateCardView is one rate card with what home knows about it.
type RateCardView struct {
	Card     RateCard  `json:"card"`
	BuiltIn  bool      `json:"builtIn"`
	Edited   bool      `json:"edited"`
	Dates    []string  `json:"dates"`
	UsedBy   []string  `json:"usedBy"`
	WeighFor []string  `json:"weighFor"`
	InForce  []RateRow `json:"inForce,omitempty"` // only with at: the row of that day for each model
}

// AccountPeriod is the period of an account now.
type AccountPeriod struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	Ended bool      `json:"ended"`
}

// CostExample is the item with the largest list value of the account in the period.
type CostExample struct {
	Item    string  `json:"item"`
	ListUSD float64 `json:"listUsd"`
	USD     float64 `json:"usd"`
}

// AccountPriceView is one defined account, or the Mac login of one harness, with its pricing, its tokens and its cost in the period.
type AccountPriceView struct {
	Account    string         `json:"account"`
	Label      string         `json:"label,omitempty"`
	Pricing    AccountPricing `json:"pricing"` // kind none when no record exists
	Period     AccountPeriod  `json:"period"`
	Tokens     int64          `json:"tokens"`
	Cost       UsageCost      `json:"cost"`
	Factor     *float64       `json:"factor,omitempty"`     // subscription: fee divided by WeighedUSD
	WeighedUSD *float64       `json:"weighedUsd,omitempty"` // subscription
	Example    *CostExample   `json:"example,omitempty"`
	// MacLogin: the usage with no defined account of one harness. Account is <harness>:login.
	MacLogin bool `json:"macLogin,omitempty"`
	// ReferenceUSD: kind none only, the value of the tokens on ReferenceCard, the reference card of the provider.
	ReferenceUSD  *float64 `json:"referenceUsd,omitempty"`
	ReferenceCard string   `json:"referenceCard,omitempty"`
}

// AgentPriceView is the price of one agent: the pricing of its account plus the row of its model, today.
type AgentPriceView struct {
	Agent       string      `json:"agent"`
	Account     string      `json:"account,omitempty"`
	Kind        PricingKind `json:"kind"`
	Card        string      `json:"card,omitempty"`
	Model       string      `json:"model,omitempty"`
	Row         *RateRow    `json:"row,omitempty"` // on the rate card (card kind) or the weigh card (subscription)
	DiscountPct *float64    `json:"discountPct,omitempty"`
	Fee         *float64    `json:"fee,omitempty"`
	Period      PricePeriod `json:"period,omitempty"`
	Factor      *float64    `json:"factor,omitempty"`
}

// UnpricedModel is a model with tokens in the last 30 days and no row on any card.
type UnpricedModel struct {
	Model    string   `json:"model"`
	Tokens   int64    `json:"tokens"`
	Accounts []string `json:"accounts"`
}

// PricesPage is the answer of GET /v1/prices. TZ is the time zone of home.
type PricesPage struct {
	At       time.Time          `json:"at"`
	TZ       string             `json:"tz"`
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
