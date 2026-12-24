package prices

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/wire"
)

var cardArg = action.Arg{Name: "card", Type: action.String, Help: "The id of the rate card, for example anthropic-api."}

// refused makes a check of the book a refusal of the action. Each other error stays a failure.
func refused(err error) error {
	return action.Refuse(err, ErrInvalid, ErrNotFound, ErrInUse, ErrStale)
}

// Actions gives the actions of the prices.
func (b *Book) Actions() []action.Spec {
	return []action.Spec{
		{ID: "prices.list", Title: "Prices", Help: "Reads the rate cards, the price and the cost of each agent account, the price of each agent, and the models with no price, from the home daemon.",
			Kind: action.Read, Command: "agent prices ls", Run: b.listAction},
		{ID: "prices.card", Title: "Rate card", Help: "Reads one rate card with its rows. The JSON is the form that prices.saveCard takes.",
			Kind: action.Read, Command: "agent prices show", Args: []action.Arg{cardArg}, Run: b.cardAction},
		{ID: "prices.saveCard", Title: "Save a rate card", Help: "Saves a whole rate card on the home daemon. A card that exists is replaced. `import` marks the save as an import in the event row.",
			Kind: action.Settings, Command: "agent prices set", Run: b.saveCardAction, Args: []action.Arg{
				{Name: "card", Type: action.Object, Help: "The rate card: id, name, rows with model, validFrom and the five prices for each 1M tokens."},
				{Name: "import", Type: action.Bool, Help: "Mark the save as an import."},
			}},
		{ID: "prices.removeCard", Title: "Remove a rate card", Help: "Removes a rate card. The built-in card resets to its prices. Only a person runs it. Home refuses when an account uses the card.",
			Kind: action.Settings, Command: "agent prices rm", Args: []action.Arg{cardArg}, HumanOnly: true, Run: b.removeCardAction},
		{ID: "prices.setAccount", Title: "Set the price of an account", Help: "Sets how an agent account is priced: a subscription with a fee, a rate card, or no price. A field that you leave out keeps its value.",
			Kind: action.Settings, Command: "agent account price", Run: b.setAccountAction, Args: []action.Arg{
				{Name: "account", Type: action.String, Help: "The account id, for example claude:personal."},
				{Name: "kind", Type: action.String, Help: "subscription, card or none."},
				{Name: "fee", Type: action.String, Help: "The fee in USD for each period, a number. A subscription needs it."},
				{Name: "period", Type: action.String, Help: "monthly or yearly."},
				{Name: "renewDay", Type: action.Int, Help: "The day of the month that the fee renews, 1 to 31."},
				{Name: "renewMonth", Type: action.Int, Help: "The month of a yearly fee, 1 to 12."},
				{Name: "weighCard", Type: action.String, Help: "The id of the card that weighs the tokens of a subscription."},
				{Name: "card", Type: action.String, Help: "The id of the rate card of a card account."},
				{Name: "discountPct", Type: action.String, Help: "A discount for the account in percent, a number from 0 to 100."},
			}},
	}
}

func count(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return strconv.Itoa(n) + " " + word
}

func (b *Book) listAction(ctx context.Context, _ action.Call) (action.Answer, error) {
	page, err := b.Page(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Data: page, Summary: fmt.Sprintf("%s, %s, %d with no price.",
		count(len(page.Cards), "rate card"), count(len(page.Accounts), "account"), len(page.Unpriced))}, nil
}

func (b *Book) cardAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct{ Card string }
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	v, err := b.Card(ctx, in.Card, nil)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	return action.Answer{Summary: fmt.Sprintf("%s: %d rows.", v.Card.Name, len(v.Card.Rows)), Data: v}, nil
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func (b *Book) saveCardAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct {
		Card   json.RawMessage
		Import bool
	}
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	var card wire.RateCard
	if len(in.Card) == 0 || in.Card[0] != '{' {
		return action.Answer{}, action.NotAllowed("Give the rate card as an object.")
	}
	if json.Unmarshal(in.Card, &card) != nil {
		return action.Answer{}, action.NotAllowed("The rate card needs a name and rows with model, validFrom and the five prices.")
	}
	if card.ID == "" {
		slug := notSlug.ReplaceAllString(strings.ToLower(card.Name), "-")
		card.ID = strings.Trim(wire.Clip(strings.TrimLeft(slug, "-"), 48), "-")
	}
	// The card replaces the card of home, also a newer one.
	card.UpdatedAt = time.Time{}
	via := ""
	if in.Import {
		via = "import"
	}
	v, err := b.PutCard(ctx, card, via, call.Who)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	return action.Answer{Summary: fmt.Sprintf("Saved %s with %d rows.", v.Card.Name, len(v.Card.Rows)), Data: v}, nil
}

func (b *Book) removeCardAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct{ Card string }
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.Card == "" {
		return action.Answer{}, action.NotAllowed("Give the id of the rate card.")
	}
	if err := b.RemoveCard(ctx, in.Card, call.Who); err != nil {
		return action.Answer{}, refused(err)
	}
	return action.Answer{Summary: "Removed the rate card " + in.Card + "."}, nil
}

// setAccountAction changes only the given fields of the price.
func (b *Book) setAccountAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct {
		Account     string
		Kind        wire.PricingKind
		Fee         json.Number
		Period      wire.PricePeriod
		RenewDay    *int
		RenewMonth  *int
		WeighCard   *string
		Card        *string
		DiscountPct json.Number
	}
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.Account == "" {
		return action.Answer{}, action.NotAllowed("Give the account id.")
	}
	view, err := b.Pricing(ctx, in.Account)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	switch in.Kind {
	case wire.PricingSubscription, wire.PricingCard, wire.PricingNone:
	default:
		return action.Answer{}, action.NotAllowed("The kind is subscription, card or none.")
	}
	p := view.Pricing
	p.Account, p.Kind = in.Account, in.Kind
	for _, f := range []struct {
		given json.Number
		field **float64
	}{{in.Fee, &p.Fee}, {in.DiscountPct, &p.DiscountPct}} {
		if f.given == "" {
			continue
		}
		v, err := f.given.Float64()
		if err != nil {
			return action.Answer{}, action.NotAllowed("The args of the call are not valid.")
		}
		*f.field = &v
	}
	p.Period = cmp.Or(in.Period, p.Period)
	if in.RenewDay != nil {
		p.RenewDay = in.RenewDay
	}
	if in.RenewMonth != nil {
		p.RenewMonth = in.RenewMonth
	}
	action.Set(&p.WeighCard, in.WeighCard)
	action.Set(&p.Card, in.Card)
	if p.Kind == wire.PricingSubscription {
		p.Period = cmp.Or(p.Period, wire.PeriodMonthly)
	}
	v, err := b.PutPricing(ctx, p, call.Who)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	text, err := b.priceText(ctx, v.Pricing)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: in.Account + " is priced as " + text + ".", Data: v}, nil
}

// priceText gives "Subscription · $200 a month", "Rate card · Z.ai" or "not set".
func (b *Book) priceText(ctx context.Context, p wire.AccountPricing) (string, error) {
	switch p.Kind {
	case wire.PricingSubscription:
		fee, per := 0.0, "month"
		if p.Fee != nil {
			fee = *p.Fee
		}
		if p.Period == wire.PeriodYearly {
			per = "year"
		}
		return "Subscription · $" + strconv.FormatFloat(fee, 'f', -1, 64) + " a " + per, nil
	case wire.PricingCard:
		v, err := b.Card(ctx, p.Card, nil)
		return "Rate card · " + v.Card.Name, err
	}
	return "not set", nil
}
