package server

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/usage"
)

const maxPriceBody = 1 << 20

// priceBook is the price book (prices.Book).
type priceBook interface {
	Zone() *time.Location
	Page(ctx context.Context) (usage.PricesPage, error)
	Card(ctx context.Context, id string, at *time.Time) (usage.RateCardView, error)
	PutCard(ctx context.Context, c usage.RateCard, via string, by event.Actor) (usage.RateCardView, error)
	RemoveCard(ctx context.Context, id string, by event.Actor) error
	Pricing(ctx context.Context, account string) (usage.AccountPriceView, error)
	PutPricing(ctx context.Context, p usage.AccountPricing, by event.Actor) (usage.AccountPriceView, error)
}

type priceRoutes struct {
	book priceBook
	self func() string
}

// PriceRoutes gives the /v1/prices routes and the price routes of the accounts. They run on home; a member forwards them.
// With no fwd, each daemon answers. Only a person removes a card. self gives the machine of this daemon.
func PriceRoutes(book priceBook, fwd *Forward, self func() string) []Route {
	rt := priceRoutes{book, self}
	home := func(h http.HandlerFunc) http.HandlerFunc {
		if fwd == nil {
			return h
		}
		return fwd.Wrap(h)
	}
	const noDaemon = "only an app or the CLI changes the prices"
	return []Route{
		{Pattern: "GET /v1/prices", Access: Member, Handle: home(rt.page)},
		{Pattern: "GET /v1/prices/cards/{card}", Access: Member, Handle: home(rt.getCard)},
		{Pattern: "PUT /v1/prices/cards/{card}", Access: Member, Handle: RefuseDaemonUnlessForwarded(noDaemon, home(rt.putCard))},
		{Pattern: "DELETE /v1/prices/cards/{card}", Access: Member,
			Handle: RefuseDaemonUnlessForwarded(noDaemon, HumanOnly("only a person removes a card", home(rt.deleteCard)))},
		{Pattern: "GET /v1/agent-accounts/{id}/price", Access: Member, Handle: home(rt.getPricing)},
		{Pattern: "PUT /v1/agent-accounts/{id}/price", Access: Member, Handle: RefuseDaemonUnlessForwarded(noDaemon, home(rt.putPricing))},
	}
}

func cardPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("card")
	if !usage.ValidCardID(id) {
		WriteError(w, http.StatusBadRequest, "The card id has 1 to 48 characters: a-z, 0-9 and -.")
		return "", false
	}
	return id, true
}

func accountPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !agent.ValidAccountID(id) {
		WriteError(w, http.StatusBadRequest, "The account id is <harness>:<name>, for example claude:btd.")
		return "", false
	}
	return id, true
}

func (rt priceRoutes) page(w http.ResponseWriter, r *http.Request) {
	page, err := rt.book.Page(r.Context())
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

func (rt priceRoutes) getCard(w http.ResponseWriter, r *http.Request) {
	id, ok := cardPath(w, r)
	if !ok {
		return
	}
	var at *time.Time
	if s := r.URL.Query().Get("at"); s != "" {
		d, err := time.ParseInLocation(time.DateOnly, s, rt.book.Zone())
		if err != nil {
			WriteError(w, http.StatusBadRequest, "at is a day, YYYY-MM-DD.")
			return
		}
		at = &d
	}
	v, err := rt.book.Card(r.Context(), id, at)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

func (rt priceRoutes) putCard(w http.ResponseWriter, r *http.Request) {
	id, ok := cardPath(w, r)
	if !ok {
		return
	}
	via := r.URL.Query().Get("via")
	if via != "" && via != "import" {
		WriteError(w, http.StatusBadRequest, "via is import or empty.")
		return
	}
	var c usage.RateCard
	if !Decode(w, r, maxPriceBody, "bad json: ", &c) {
		return
	}
	if c.ID == "" {
		c.ID = id
	}
	if c.ID != id {
		WriteError(w, http.StatusBadRequest, "The id in the body must be the id in the path.")
		return
	}
	v, err := rt.book.PutCard(r.Context(), c, via, WhoCalls(r, rt.self()))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

func (rt priceRoutes) deleteCard(w http.ResponseWriter, r *http.Request) {
	id, ok := cardPath(w, r)
	if !ok {
		return
	}
	if err := rt.book.RemoveCard(r.Context(), id, WhoCalls(r, rt.self())); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt priceRoutes) getPricing(w http.ResponseWriter, r *http.Request) {
	id, ok := accountPath(w, r)
	if !ok {
		return
	}
	v, err := rt.book.Pricing(r.Context(), id)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

func (rt priceRoutes) putPricing(w http.ResponseWriter, r *http.Request) {
	id, ok := accountPath(w, r)
	if !ok {
		return
	}
	var p usage.AccountPricing
	if !Decode(w, r, maxPriceBody, "bad json: ", &p) {
		return
	}
	if p.Account == "" {
		p.Account = id
	}
	if p.Account != id {
		WriteError(w, http.StatusBadRequest, "The account in the body must be the account in the path.")
		return
	}
	v, err := rt.book.PutPricing(r.Context(), p, WhoCalls(r, rt.self()))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, v)
}

type priceActions struct{ book priceBook }

// PriceActions gives the actions of the prices.
func PriceActions(book priceBook) []Action {
	a := priceActions{book}
	cardArg := ActionArg{Name: "card", Type: ArgString, Help: "The id of the rate card, for example anthropic-api."}
	return []Action{
		{ID: "prices.list", Title: "Prices", Help: "Reads the rate cards, the price and the cost of each agent account, the price of each agent, and the models with no price, from the home daemon.",
			Kind: ActionRead, Command: "agent prices ls", Run: a.list},
		{ID: "prices.card", Title: "Rate card", Help: "Reads one rate card with its rows. The JSON is the form that prices.saveCard takes.",
			Kind: ActionRead, Command: "agent prices show", Args: []ActionArg{cardArg}, Run: a.card},
		{ID: "prices.saveCard", Title: "Save a rate card", Help: "Saves a whole rate card on the home daemon. A card that exists is replaced. `import` marks the save as an import in the event row.",
			Kind: ActionSettings, Command: "agent prices set", Run: a.saveCard, Args: []ActionArg{
				{Name: "card", Type: ArgObject, Help: "The rate card: id, name, rows with model, validFrom and the five prices for each 1M tokens."},
				{Name: "import", Type: ArgBool, Help: "Mark the save as an import."},
			}},
		{ID: "prices.removeCard", Title: "Remove a rate card", Help: "Removes a rate card. The built-in card resets to its prices. Only a person runs it. Home refuses when an account uses the card.",
			Kind: ActionSettings, Command: "agent prices rm", Args: []ActionArg{cardArg}, HumanOnly: true, Run: a.removeCard},
		{ID: "prices.setAccount", Title: "Set the price of an account", Help: "Sets how an agent account is priced: a subscription with a fee, a rate card, or no price. A field that you leave out keeps its value.",
			Kind: ActionSettings, Command: "agent account price", Run: a.setAccount, Args: []ActionArg{
				{Name: "account", Type: ArgString, Help: "The account id, for example claude:personal."},
				{Name: "kind", Type: ArgString, Help: "subscription, card or none."},
				{Name: "fee", Type: ArgString, Help: "The fee in USD for each period, a number. A subscription needs it."},
				{Name: "period", Type: ArgString, Help: "monthly or yearly."},
				{Name: "renewDay", Type: ArgInt, Help: "The day of the month that the fee renews, 1 to 31."},
				{Name: "renewMonth", Type: ArgInt, Help: "The month of a yearly fee, 1 to 12."},
				{Name: "weighCard", Type: ArgString, Help: "The id of the card that weighs the tokens of a subscription."},
				{Name: "card", Type: ArgString, Help: "The id of the rate card of a card account."},
				{Name: "discountPct", Type: ArgString, Help: "A discount for the account in percent, a number from 0 to 100."},
			}},
	}
}

func countOf(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return strconv.Itoa(n) + " " + word
}

func (a priceActions) list(ctx context.Context, _ Call) (Answer, error) {
	page, err := a.book.Page(ctx)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Data: page, Summary: fmt.Sprintf("%s, %s, %d with no price.",
		countOf(len(page.Cards), "rate card"), countOf(len(page.Accounts), "account"), len(page.Unpriced))}, nil
}

func (a priceActions) card(ctx context.Context, call Call) (Answer, error) {
	var in struct{ Card string }
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	v, err := a.book.Card(ctx, in.Card, nil)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: fmt.Sprintf("%s: %d rows.", v.Card.Name, len(v.Card.Rows)), Data: v}, nil
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func (a priceActions) saveCard(ctx context.Context, call Call) (Answer, error) {
	var in struct {
		Card   json.RawMessage
		Import bool
	}
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	var card usage.RateCard
	if len(in.Card) == 0 || in.Card[0] != '{' {
		return Answer{}, NotAllowed("Give the rate card as an object.")
	}
	if json.Unmarshal(in.Card, &card) != nil {
		return Answer{}, NotAllowed("The rate card needs a name and rows with model, validFrom and the five prices.")
	}
	if card.ID == "" {
		slug := notSlug.ReplaceAllString(strings.ToLower(card.Name), "-")
		card.ID = strings.Trim(app.Clip(strings.TrimLeft(slug, "-"), 48), "-")
	}
	// The card replaces the card of home, also a newer one.
	card.UpdatedAt = time.Time{}
	via := ""
	if in.Import {
		via = "import"
	}
	v, err := a.book.PutCard(ctx, card, via, call.Who)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: fmt.Sprintf("Saved %s with %d rows.", v.Card.Name, len(v.Card.Rows)), Data: v}, nil
}

func (a priceActions) removeCard(ctx context.Context, call Call) (Answer, error) {
	var in struct{ Card string }
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	if in.Card == "" {
		return Answer{}, NotAllowed("Give the id of the rate card.")
	}
	if err := a.book.RemoveCard(ctx, in.Card, call.Who); err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Removed the rate card " + in.Card + "."}, nil
}

// priceArgs are the args of prices.setAccount. A field that is not given keeps its value.
type priceArgs struct {
	Account     string
	Kind        usage.PricingKind
	Fee         json.Number
	Period      usage.PricePeriod
	RenewDay    *int
	RenewMonth  *int
	WeighCard   *string
	Card        *string
	DiscountPct json.Number
}

// apply changes p by the given args.
func (in priceArgs) apply(p *usage.AccountPricing) error {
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
			return NotAllowed("The args of the call are not valid.")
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
	setIf(&p.WeighCard, in.WeighCard)
	setIf(&p.Card, in.Card)
	if p.Kind == usage.PricingSubscription {
		p.Period = cmp.Or(p.Period, usage.PeriodMonthly)
	}
	return nil
}

// setAccount changes only the given fields of the price.
func (a priceActions) setAccount(ctx context.Context, call Call) (Answer, error) {
	var in priceArgs
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	if in.Account == "" {
		return Answer{}, NotAllowed("Give the account id.")
	}
	view, err := a.book.Pricing(ctx, in.Account)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	switch in.Kind {
	case usage.PricingSubscription, usage.PricingCard, usage.PricingNone:
	default:
		return Answer{}, NotAllowed("The kind is subscription, card or none.")
	}
	p := view.Pricing
	if err := in.apply(&p); err != nil {
		return Answer{}, err
	}
	v, err := a.book.PutPricing(ctx, p, call.Who)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	text, err := a.priceText(ctx, v.Pricing)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: in.Account + " is priced as " + text + ".", Data: v}, nil
}

// priceText gives "Subscription · $200 a month", "Rate card · Z.ai" or "not set".
func (a priceActions) priceText(ctx context.Context, p usage.AccountPricing) (string, error) {
	switch p.Kind {
	case usage.PricingSubscription:
		fee, per := 0.0, "month"
		if p.Fee != nil {
			fee = *p.Fee
		}
		if p.Period == usage.PeriodYearly {
			per = "year"
		}
		return "Subscription · $" + strconv.FormatFloat(fee, 'f', -1, 64) + " a " + per, nil
	case usage.PricingCard:
		v, err := a.book.Card(ctx, p.Card, nil)
		return "Rate card · " + v.Card.Name, err
	}
	return "not set", nil
}
