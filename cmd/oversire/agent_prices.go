package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/core/app"
	usagestore "github.com/oversire/cli/internal/usage"
)

const (
	accountPriceLine = `  oversire agent account price ACCOUNT [--subscription FEE [--period monthly|yearly] [--renews DAY|MM-DD] [--weigh CARD]
                                       | --card CARD [--discount PCT] | --none] [--json]
                                                       show or set the price of an account, or of the Mac login (claude:login)
`
	pricesLsLine = `  oversire agent prices ls [--json]                    list the accounts and the Mac logins with their cost, the rate cards
                                                       and the models with no price
`
	pricesShowLine = `  oversire agent prices show CARD [--at DATE] [--json] show the rows of a rate card
`
	pricesSetLine = `  oversire agent prices set CARD MODEL [--input N] [--output N] [--write-5m N] [--write-1h N] [--cache-read N] [--from DATE] [--note TEXT]
                                                       set the price of a model; N is USD for each 1M tokens
`
	pricesRmLine = `  oversire agent prices rm CARD MODEL [--from DATE]    remove the rows of a model, or one row
`
	pricesImportLine = `  oversire agent prices import CARD FILE|-             replace the rows of a card with a RateCard JSON file
`
	pricesExportLine = `  oversire agent prices export CARD                    print a card as JSON
`
	cardAddLine = `  oversire agent prices card add CARD --name TEXT [--provider P] [--discount PCT] [--copy CARD2]
                                                       make a rate card, empty or a copy of another card
`
	cardSetLine = `  oversire agent prices card set CARD [--name TEXT] [--provider P] [--discount PCT|none] [--base MODEL]
                                                       change a rate card
`
	cardRmLine = `  oversire agent prices card rm CARD                   remove a card that no account uses (a person only)
`
	pricesNote = `ACCOUNT is the full id (claude:btd), or the name after the colon (btd) when one account has it.
<harness>:login (claude:login) is the Mac login: the usage of the sessions with no account. Give its full id.
--renews is a day (1 to 31) for a monthly fee, and MM-DD for a yearly fee. --discount none removes the discount of a card.
All money is USD. A value with ≈ is not final. Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.
`
	oldHomePrices = "The home daemon does not keep prices. Update it: oversire update"
)

// pricesErr is agentErr with the text for a home that has no prices.
func pricesErr(err error) error {
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return errors.New(oldHomePrices)
	}
	return agentErr(err)
}

func cardPath(id string) string { return "/v1/prices/cards/" + url.PathEscape(id) }

// usd writes 0.20 as $0.20 and 6610 as $6,610.
func usd(v float64) string {
	if v < 1000 && v > -1000 {
		return fmt.Sprintf("$%.2f", v)
	}
	s := strconv.FormatFloat(v, 'f', 0, 64)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return "$" + s
}

// costCells gives the LIST and EST. COST texts of a cost.
func costCells(c usagestore.UsageCost) (list, est string) {
	priced := c.ListUSD > 0 || c.USD > 0
	unpriced := ""
	if c.UnpricedTokens > 0 {
		unpriced = tokens(c.UnpricedTokens) + " not priced"
	}
	list, est = "-", unpriced
	if priced || unpriced == "" {
		list, est = usd(c.ListUSD), usd(c.USD)
		if c.Provisional {
			est = "≈" + est
		}
		if unpriced != "" {
			est += " + " + unpriced
		}
	}
	return list, est
}

func fee(v float64) string { return "$" + strconv.FormatFloat(v, 'f', -1, 64) }

// describePricing gives the short text of a pricing.
func describePricing(p usagestore.AccountPricing) string {
	switch p.Kind {
	case usagestore.PricingSubscription:
		per, renew := "month", ""
		day := 1
		if p.RenewDay != nil {
			day = *p.RenewDay
		}
		if p.Period == usagestore.PeriodYearly {
			month := 1
			if p.RenewMonth != nil {
				month = *p.RenewMonth
			}
			per, renew = "year", fmt.Sprintf("%02d-%02d", month, day)
		} else {
			renew = strconv.Itoa(day)
		}
		f := 0.0
		if p.Fee != nil {
			f = *p.Fee
		}
		return fmt.Sprintf("subscription %s/%s, renews %s", fee(f), per, renew)
	case usagestore.PricingCard:
		s := "card " + p.Card
		if p.DiscountPct != nil && *p.DiscountPct != 0 {
			s += " -" + percent(*p.DiscountPct)
		}
		return s
	}
	return "not priced"
}

func (c *cli) day(t time.Time) string {
	loc := c.zone
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("Jan 2")
}

func (c *cli) periodText(p usagestore.AccountPeriod) string {
	if p.Since.IsZero() {
		return "-"
	}
	return c.day(p.Since) + " to " + c.day(p.Until)
}

func (c *cli) pricesLs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent prices ls", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the page as JSON")
	if words, err := parseMixed(fs, args, pricesLsLine); err != nil || len(words) > 0 {
		return cmpErr(err, pricesLsLine)
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, "/v1/prices", nil, &raw); err != nil {
		return pricesErr(err)
	}
	if *asJSON {
		return c.printRaw(raw)
	}
	var page usagestore.PricesPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	if err := c.printPricedAccounts(page.Accounts); err != nil {
		return err
	}
	fmt.Fprintln(c.out)
	if err := c.printRateCards(page.Cards); err != nil {
		return err
	}
	for _, u := range page.Unpriced {
		fmt.Fprintf(c.out, "⚠ %s has %s tokens and no price on any card. Add it: oversire agent prices set CARD %s --input N --output N --write-5m N --write-1h N --cache-read N\n",
			u.Model, tokens(u.Tokens), u.Model)
	}
	return nil
}

// printPricedAccounts prints the accounts and the Mac logins with their cost.
func (c *cli) printPricedAccounts(accounts []usagestore.AccountPriceView) error {
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ACCOUNT\tPRICING\tPERIOD\tTOKENS\tLIST\tEST. COST\t%")
	for _, a := range accounts {
		list, est := costCells(a.Cost)
		if a.Pricing.Kind == usagestore.PricingNone && a.Tokens > 0 {
			list, est = "-", "not priced"
			if a.ReferenceUSD != nil {
				list = usd(*a.ReferenceUSD)
			}
		}
		pct := "-"
		if a.Factor != nil {
			pct = strconv.FormatFloat(*a.Factor*100, 'f', 1, 64) + "%"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", a.Account, describePricing(a.Pricing), c.periodText(a.Period), tokens(a.Tokens), list, est, pct)
	}
	if len(accounts) == 0 {
		fmt.Fprintln(tw, "No defined accounts and no usage with no account.")
	}
	return tw.Flush()
}

// printRateCards prints one line for each rate card.
func (c *cli) printRateCards(cards []usagestore.RateCardView) error {
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "CARD\tNAME\tPROVIDER\tMODELS\tDATES\tDISCOUNT\tUSED BY")
	for _, v := range cards {
		models := map[string]bool{}
		for _, r := range v.Card.Rows {
			models[usagestore.NormalModel(r.Model)] = true
		}
		dates := "-"
		if n := len(v.Dates); n == 1 {
			dates = v.Dates[0]
		} else if n > 1 {
			dates = fmt.Sprintf("%s (%d dates)", v.Dates[n-1], n)
		}
		disc := "-"
		if v.Card.DiscountPct != nil {
			disc = percent(*v.Card.DiscountPct)
		}
		used := strings.Join(v.UsedBy, ",")
		if len(v.WeighFor) > 0 {
			used = strings.TrimPrefix(used+" (weighs "+strings.Join(v.WeighFor, ",")+")", " ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\t%s\n", v.Card.ID, v.Card.Name, dash(v.Card.Provider), len(models), dates, disc, dash(used))
	}
	return tw.Flush()
}

func (c *cli) validCard(id, usage string) error {
	if !usagestore.ValidCardID(id) {
		return &exitError{2, fmt.Errorf("The card id has 1 to 48 characters: a-z, 0-9 and -, not %q.\n%s", id, usage)}
	}
	return nil
}

func validDate(flagName, v string) error {
	if _, err := time.Parse(time.DateOnly, v); err != nil {
		return &exitError{2, fmt.Errorf("Give --%s as a day, YYYY-MM-DD, not %q.", flagName, v)}
	}
	return nil
}

func (c *cli) today() string {
	loc := c.zone
	if loc == nil {
		loc = time.Local
	}
	return c.usageNow().In(loc).Format(time.DateOnly)
}

func (c *cli) pricesShow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent prices show", flag.ContinueOnError)
	at := fs.String("at", "", "the day")
	asJSON := fs.Bool("json", false, "print the card as JSON")
	words, err := parseMixed(fs, args, pricesShowLine)
	if err != nil {
		return err
	}
	id, err := oneName(words, pricesShowLine)
	if err != nil {
		return err
	}
	if err := c.validCard(id, pricesShowLine); err != nil {
		return err
	}
	path := cardPath(id)
	if *at != "" {
		if err := validDate("at", *at); err != nil {
			return err
		}
		path += "?at=" + url.QueryEscape(*at)
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return pricesErr(err)
	}
	if *asJSON {
		return c.printRaw(raw)
	}
	var v usagestore.RateCardView
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	rows := v.InForce
	if *at == "" {
		rows = latestRows(v.Card.Rows)
	}
	return c.printRateCard(v, rows)
}

// printRateCard prints the head of a card and the rows.
func (c *cli) printRateCard(v usagestore.RateCardView, rows []usagestore.RateRow) error {
	head := fmt.Sprintf("Card %s (%s)", v.Card.ID, v.Card.Name)
	if v.Card.Provider != "" {
		head += ", " + v.Card.Provider
	}
	if v.Card.DiscountPct != nil {
		head += ", discount " + percent(*v.Card.DiscountPct)
	}
	switch {
	case v.Edited:
		head += ", built in, edited"
	case v.BuiltIn:
		head += ", built in"
	}
	fmt.Fprintln(c.out, head)
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "MODEL\tFROM\tINPUT\tOUTPUT\tWRITE 5M\tWRITE 1H\tCACHE READ\tNOTE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Model, r.ValidFrom, num(r.Input), num(r.Output), num(r.Write5m), num(r.Write1h), num(r.CacheRead), dash(r.Note))
	}
	if len(rows) == 0 {
		fmt.Fprintln(tw, "No rows.")
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "USD for each 1M tokens. Dates: %s\n", dash(strings.Join(v.Dates, ", ")))
	return nil
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// latestRows gives the row with the latest date for each model, in the order of the card.
func latestRows(rows []usagestore.RateRow) []usagestore.RateRow {
	var out []usagestore.RateRow
	for _, r := range rows {
		i := slices.IndexFunc(out, func(o usagestore.RateRow) bool { return sameModel(o.Model, r.Model) })
		switch {
		case i < 0:
			out = append(out, r)
		case r.ValidFrom > out[i].ValidFrom:
			out[i] = r
		}
	}
	return out
}

func sameModel(a, b string) bool {
	return a == b || usagestore.NormalModel(a) == usagestore.NormalModel(b)
}

// editCard reads the card, runs edit on a copy and writes it. A 409 from a change in between gives one more try.
// edit gives the text to print. A missing card is an error unless create is set.
func (c *cli) editCard(ctx context.Context, d daemonClient, id, via string, create bool, edit func(card *usagestore.RateCard, created bool) (string, error)) (string, error) {
	for try := 0; ; try++ {
		var cur usagestore.RateCardView
		created := false
		switch err := d.call(ctx, http.MethodGet, cardPath(id), nil, &cur); {
		case isNotFound(err) && create:
			created, cur.Card = true, usagestore.RateCard{ID: id}
		case isNotFound(err):
			return "", fmt.Errorf("No card %s. Make it: oversire agent prices card add %s --name TEXT", id, id)
		case err != nil:
			return "", pricesErr(err)
		}
		card := cur.Card
		card.Rows = slices.Clone(card.Rows)
		msg, err := edit(&card, created)
		if err != nil {
			return "", err
		}
		if card.Rows == nil {
			card.Rows = []usagestore.RateRow{}
		}
		path := cardPath(id)
		if via != "" {
			path += "?via=" + url.QueryEscape(via)
		}
		err = d.call(ctx, http.MethodPut, path, card, nil)
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusConflict && try == 0 {
			continue
		}
		if err != nil {
			return "", pricesErr(err)
		}
		return msg, nil
	}
}

func (c *cli) pricesSet(ctx context.Context, args []string) error {
	var edit priceEdit
	id, err := c.priceEditFlags(&edit, args)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	msg, err := c.editCard(ctx, d, id, "", false, func(card *usagestore.RateCard, _ bool) (string, error) {
		row, err := edit.apply(card, c.today())
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Card %s: %s from %s saved. USD for each 1M tokens: input %s, output %s, write 5m %s, write 1h %s, cache read %s.",
			id, row.Model, row.ValidFrom, num(row.Input), num(row.Output), num(row.Write5m), num(row.Write1h), num(row.CacheRead)), nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, msg)
	return nil
}

// priceEdit is the change that `agent prices set` makes to the rows of a card.
type priceEdit struct {
	model, from, note string
	prices            map[string]*float64
	set               map[string]bool
}

// priceEditFlags reads the words of `agent prices set` into e and gives the card id.
func (c *cli) priceEditFlags(e *priceEdit, args []string) (string, error) {
	usage := pricesSetLine + pricesNote
	fs := flag.NewFlagSet("agent prices set", flag.ContinueOnError)
	e.prices = map[string]*float64{
		"input":      fs.Float64("input", 0, "input price"),
		"output":     fs.Float64("output", 0, "output price"),
		"write-5m":   fs.Float64("write-5m", 0, "cache write 5m price"),
		"write-1h":   fs.Float64("write-1h", 0, "cache write 1h price"),
		"cache-read": fs.Float64("cache-read", 0, "cache read price"),
	}
	fs.StringVar(&e.from, "from", "", "the day the price starts")
	fs.StringVar(&e.note, "note", "", "the note of the row")
	words, err := parseMixed(fs, args, usage)
	if err != nil {
		return "", err
	}
	if len(words) != 2 {
		return "", agentUsageError(usage)
	}
	id := words[0]
	e.model = words[1]
	if err := c.validCard(id, usage); err != nil {
		return "", err
	}
	e.set = changedFlags(fs)
	if e.set["from"] {
		if err := validDate("from", e.from); err != nil {
			return "", err
		}
	}
	return id, nil
}

// target gives the index and the day of the row to change. The index is -1 for a new row.
func (e priceEdit) target(rows []usagestore.RateRow) (int, string) {
	if e.from != "" {
		return slices.IndexFunc(rows, func(r usagestore.RateRow) bool { return sameModel(r.Model, e.model) && r.ValidFrom == e.from }), e.from
	}
	idx, latest := -1, ""
	for _, r := range rows {
		latest = max(latest, r.ValidFrom)
	}
	for i, r := range rows {
		if sameModel(r.Model, e.model) && (idx < 0 || r.ValidFrom > rows[idx].ValidFrom) {
			idx = i
		}
	}
	return idx, latest
}

// apply changes or adds the row of the model and gives it. today is the day of a new row in an empty card.
func (e priceEdit) apply(card *usagestore.RateCard, today string) (usagestore.RateRow, error) {
	var row usagestore.RateRow
	idx, date := e.target(card.Rows)
	if date == "" {
		date = today
	}
	if idx >= 0 {
		row = card.Rows[idx]
		if !slices.ContainsFunc([]string{"input", "output", "write-5m", "write-1h", "cache-read", "note"}, func(k string) bool { return e.set[k] }) {
			return row, agentUsageError(pricesSetLine + pricesNote)
		}
	} else {
		var missing []string
		for _, k := range []string{"input", "output", "write-5m", "write-1h", "cache-read"} {
			if !e.set[k] {
				missing = append(missing, "--"+k)
			}
		}
		if len(missing) > 0 {
			return row, &exitError{2, fmt.Errorf("A new row needs all five prices. Missing: %s.", strings.Join(missing, ", "))}
		}
		row = usagestore.RateRow{Model: e.model, ValidFrom: date}
	}
	e.fill(&row)
	if idx >= 0 {
		card.Rows[idx] = row
	} else {
		card.Rows = append(card.Rows, row)
	}
	return row, nil
}

// fill writes the values of the flags into row.
func (e priceEdit) fill(row *usagestore.RateRow) {
	for k, dst := range map[string]*float64{"input": &row.Input, "output": &row.Output, "write-5m": &row.Write5m, "write-1h": &row.Write1h, "cache-read": &row.CacheRead} {
		if e.set[k] {
			*dst = *e.prices[k]
		}
	}
	if e.set["note"] {
		row.Note = e.note
	}
}

func (c *cli) pricesRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent prices rm", flag.ContinueOnError)
	from := fs.String("from", "", "the day of the row")
	words, err := parseMixed(fs, args, pricesRmLine)
	if err != nil {
		return err
	}
	if len(words) != 2 {
		return agentUsageError(pricesRmLine)
	}
	id, model := words[0], words[1]
	if err := c.validCard(id, pricesRmLine); err != nil {
		return err
	}
	if changedFlags(fs)["from"] {
		if err := validDate("from", *from); err != nil {
			return err
		}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	msg, err := c.editCard(ctx, d, id, "", false, func(card *usagestore.RateCard, _ bool) (string, error) {
		n := len(card.Rows)
		card.Rows = slices.DeleteFunc(card.Rows, func(r usagestore.RateRow) bool {
			return sameModel(r.Model, model) && (*from == "" || r.ValidFrom == *from)
		})
		if len(card.Rows) == n {
			return "", fmt.Errorf("Card %s has no row for %s%s.", id, model, map[bool]string{true: " on " + *from}[*from != ""])
		}
		return fmt.Sprintf("Card %s: %d row(s) of %s removed.", id, n-len(card.Rows), model), nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, msg)
	return nil
}

func (c *cli) pricesImport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent prices import", flag.ContinueOnError)
	words, err := parseMixed(fs, args, pricesImportLine)
	if err != nil {
		return err
	}
	if len(words) != 2 {
		return agentUsageError(pricesImportLine)
	}
	id, file := words[0], words[1]
	if err := c.validCard(id, pricesImportLine); err != nil {
		return err
	}
	var data []byte
	if file == "-" {
		data, err = io.ReadAll(c.in)
	} else {
		data, err = os.ReadFile(file)
	}
	if err != nil {
		return err
	}
	var in usagestore.RateCard
	if err := app.Decode(data, &in); err != nil {
		return &exitError{2, fmt.Errorf("The file is not a RateCard JSON: %w", err)}
	}
	if in.ID != "" && in.ID != id {
		return &exitError{2, fmt.Errorf("The id in the file is %s, not %s.", in.ID, id)}
	}
	in.ID = id
	if in.Rows == nil {
		in.Rows = []usagestore.RateRow{}
	}
	if err := in.Check(); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	msg, err := c.editCard(ctx, d, id, "import", true, func(card *usagestore.RateCard, _ bool) (string, error) {
		in.UpdatedAt, in.UpdatedBy = card.UpdatedAt, ""
		*card = in
		return fmt.Sprintf("Card %s imported: %d rows.", id, len(in.Rows)), nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, msg)
	return nil
}

func (c *cli) pricesExport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent prices export", flag.ContinueOnError)
	words, err := parseMixed(fs, args, pricesExportLine)
	if err != nil {
		return err
	}
	id, err := oneName(words, pricesExportLine)
	if err != nil {
		return err
	}
	if err := c.validCard(id, pricesExportLine); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var v usagestore.RateCardView
	if err := d.call(ctx, http.MethodGet, cardPath(id), nil, &v); err != nil {
		return pricesErr(err)
	}
	v.Card.UpdatedBy = ""
	if v.Card.Rows == nil {
		v.Card.Rows = []usagestore.RateRow{}
	}
	out, err := json.MarshalIndent(v.Card, "", "  ")
	if err != nil {
		return err
	}
	return c.printRaw(out)
}

// parseDiscount reads PCT or none. none gives clear.
func parseDiscount(v string) (pct *float64, clear bool, err error) {
	if v == "none" {
		return nil, true, nil
	}
	f, perr := strconv.ParseFloat(v, 64)
	if perr != nil || f < 0 || f > 100 {
		return nil, false, &exitError{2, fmt.Errorf("Give --discount as a number from 0 to 100, or none, not %q.", v)}
	}
	return &f, false, nil
}

func (c *cli) cardAdd(ctx context.Context, args []string) error {
	var add newCard
	if err := c.cardAddFlags(&add, args); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var have usagestore.RateCardView
	switch err := d.call(ctx, http.MethodGet, cardPath(add.id), nil, &have); {
	case err == nil:
		return fmt.Errorf("The card %s exists. Change it: oversire agent prices card set %s", add.id, add.id)
	case !isNotFound(err):
		return pricesErr(err)
	}
	card, err := c.buildCard(ctx, d, add)
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodPut, cardPath(add.id), card, nil); err != nil {
		return pricesErr(err)
	}
	fmt.Fprintf(c.out, "Card %s created with %d rows.\n", add.id, len(card.Rows))
	return nil
}

// newCard is the card that `agent prices card add` makes.
type newCard struct {
	id, name, provider, copyFrom string
	discount                     *float64
	set                          map[string]bool
}

// cardAddFlags reads the words of `agent prices card add` into n.
func (c *cli) cardAddFlags(n *newCard, args []string) error {
	fs := flag.NewFlagSet("agent prices card add", flag.ContinueOnError)
	fs.StringVar(&n.name, "name", "", "the name")
	fs.StringVar(&n.provider, "provider", "", "the provider")
	discount := fs.String("discount", "", "the discount in percent")
	fs.StringVar(&n.copyFrom, "copy", "", "the card to copy")
	words, err := parseMixed(fs, args, cardAddLine)
	if err != nil {
		return err
	}
	if n.id, err = oneName(words, cardAddLine); err != nil {
		return err
	}
	if err := c.validCard(n.id, cardAddLine); err != nil {
		return err
	}
	n.set = changedFlags(fs)
	if n.name == "" {
		return &exitError{2, errors.New("A card needs a name. Give --name TEXT.")}
	}
	if n.set["copy"] {
		if err := c.validCard(n.copyFrom, cardAddLine); err != nil {
			return err
		}
	}
	if n.set["discount"] {
		if n.discount, _, err = parseDiscount(*discount); err != nil {
			return err
		}
	}
	return nil
}

// buildCard makes the new card: empty, or a copy of another card. The flags win over the copy.
func (c *cli) buildCard(ctx context.Context, d daemonClient, n newCard) (usagestore.RateCard, error) {
	card := usagestore.RateCard{ID: n.id, Rows: []usagestore.RateRow{}}
	if n.set["copy"] {
		var src usagestore.RateCardView
		if err := d.call(ctx, http.MethodGet, cardPath(n.copyFrom), nil, &src); err != nil {
			if isNotFound(err) {
				return card, fmt.Errorf("No card %s to copy.", n.copyFrom)
			}
			return card, pricesErr(err)
		}
		card.Provider, card.DiscountPct, card.BaseModel = src.Card.Provider, src.Card.DiscountPct, src.Card.BaseModel
		card.Rows = slices.Clone(src.Card.Rows)
	}
	card.Name = n.name
	if n.set["provider"] {
		card.Provider = n.provider
	}
	if n.set["discount"] {
		card.DiscountPct = n.discount
	}
	return card, nil
}

func (c *cli) cardSet(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent prices card set", flag.ContinueOnError)
	name := fs.String("name", "", "the name")
	provider := fs.String("provider", "", "the provider")
	discount := fs.String("discount", "", "the discount in percent, or none")
	base := fs.String("base", "", "the base model")
	words, err := parseMixed(fs, args, cardSetLine)
	if err != nil {
		return err
	}
	id, err := oneName(words, cardSetLine)
	if err != nil {
		return err
	}
	if err := c.validCard(id, cardSetLine); err != nil {
		return err
	}
	set := changedFlags(fs)
	if len(set) == 0 {
		return agentUsageError(cardSetLine)
	}
	var pct *float64
	if set["discount"] {
		if pct, _, err = parseDiscount(*discount); err != nil {
			return err
		}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	msg, err := c.editCard(ctx, d, id, "", false, func(card *usagestore.RateCard, _ bool) (string, error) {
		if set["name"] {
			card.Name = *name
		}
		if set["provider"] {
			card.Provider = *provider
		}
		if set["discount"] {
			card.DiscountPct = pct
		}
		if set["base"] {
			card.BaseModel = *base
		}
		return "Card " + id + " saved.", nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, msg)
	return nil
}

func (c *cli) cardRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent prices card rm", flag.ContinueOnError)
	words, err := parseMixed(fs, args, cardRmLine)
	if err != nil {
		return err
	}
	id, err := oneName(words, cardRmLine)
	if err != nil {
		return err
	}
	if err := c.validCard(id, cardRmLine); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodDelete, cardPath(id), nil, nil); err != nil {
		return pricesErr(err)
	}
	if id == usagestore.BuiltInCard {
		fmt.Fprintf(c.out, "Card %s reset to the built-in rows.\n", id)
		return nil
	}
	fmt.Fprintf(c.out, "Card %s removed.\n", id)
	return nil
}

func pricePath(id string) string { return accountPath(id) + "/price" }

func (c *cli) accountPrice(ctx context.Context, args []string) error {
	var change priceChange
	if err := change.parse(args); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	id, err := c.resolveAccount(ctx, d, change.account, false)
	if err != nil {
		return pricesErr(err)
	}
	if change.kinds() == 0 {
		var raw json.RawMessage
		if err := d.call(ctx, http.MethodGet, pricePath(id), nil, &raw); err != nil {
			return pricesErr(err)
		}
		if change.asJSON {
			return c.printRaw(raw)
		}
		var v usagestore.AccountPriceView
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("The daemon answer is not valid: %w", err)
		}
		return c.printAccountPrice(v)
	}
	if change.set["discount"] {
		if change.pct, _, err = parseDiscount(change.discount); err != nil {
			return err
		}
	}
	saved, err := c.saveAccountPrice(ctx, d, id, change)
	if err != nil {
		return err
	}
	if change.asJSON {
		return json.NewEncoder(c.out).Encode(saved)
	}
	fmt.Fprintf(c.out, "Account %s priced: %s.\n", id, describePricing(saved.Pricing))
	return nil
}

// priceChange is what `agent account price` asks for.
type priceChange struct {
	account, period, renews, weigh, card, discount string
	subscription                                   float64
	none, asJSON                                   bool
	set                                            map[string]bool
	pct                                            *float64 // the value of --discount
}

// parse reads the words of `agent account price` and refuses flags that do not go together.
func (p *priceChange) parse(args []string) error {
	usage := accountPriceLine + pricesNote
	fs := flag.NewFlagSet("agent account price", flag.ContinueOnError)
	fs.Float64Var(&p.subscription, "subscription", 0, "the fee of a subscription")
	fs.StringVar(&p.period, "period", "", "monthly or yearly")
	fs.StringVar(&p.renews, "renews", "", "the renew day, or MM-DD")
	fs.StringVar(&p.weigh, "weigh", "", "the card that weighs the work")
	fs.StringVar(&p.card, "card", "", "the rate card")
	fs.StringVar(&p.discount, "discount", "", "the discount in percent")
	fs.BoolVar(&p.none, "none", false, "no price")
	fs.BoolVar(&p.asJSON, "json", false, "print the answer as JSON")
	words, err := parseMixed(fs, args, usage)
	if err != nil {
		return err
	}
	if p.account, err = oneName(words, usage); err != nil {
		return err
	}
	p.set = changedFlags(fs)
	return p.check()
}

// kinds counts the flags that give a kind of price.
func (p priceChange) kinds() int {
	n := 0
	for _, k := range []string{"subscription", "card", "none"} {
		if p.set[k] {
			n++
		}
	}
	return n
}

func (p priceChange) check() error {
	set, kinds := p.set, p.kinds()
	terms := set["period"] || set["renews"] || set["weigh"]
	extra := terms || set["discount"] // a flag that needs a kind of price
	bad := func(format string, a ...any) error { return &exitError{2, fmt.Errorf(format, a...)} }
	switch {
	case kinds > 1:
		return bad("Give only one of --subscription, --card and --none.")
	case kinds == 0 && extra:
		return bad("--period, --renews and --weigh need --subscription. --discount needs --card.")
	case set["subscription"] && set["discount"], set["card"] && terms:
		return bad("--period, --renews and --weigh are for --subscription. --discount is for --card.")
	case p.none && extra:
		return bad("--none takes no other flag.")
	}
	if set["period"] && p.period != "monthly" && p.period != "yearly" {
		return bad("Give --period as monthly or yearly, not %q.", p.period)
	}
	return nil
}

// saveAccountPrice reads the price of the account and writes the new one. A conflict gives one more try.
func (c *cli) saveAccountPrice(ctx context.Context, d daemonClient, id string, change priceChange) (usagestore.AccountPriceView, error) {
	for try := 0; ; try++ {
		var cur, saved usagestore.AccountPriceView
		if err := d.call(ctx, http.MethodGet, pricePath(id), nil, &cur); err != nil {
			return saved, pricesErr(err)
		}
		p, err := change.pricing(id, cur.Pricing)
		if err != nil {
			return saved, err
		}
		err = d.call(ctx, http.MethodPut, pricePath(id), p, &saved)
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusConflict && try == 0 {
			continue
		}
		if err != nil {
			return saved, pricesErr(err)
		}
		return saved, nil
	}
}

// pricing gives the new pricing of an account from its old pricing and the flags.
func (p priceChange) pricing(id string, old usagestore.AccountPricing) (usagestore.AccountPricing, error) {
	next := usagestore.AccountPricing{Account: id, Kind: usagestore.PricingNone, UpdatedAt: old.UpdatedAt}
	switch {
	case p.set["card"]:
		next.Kind, next.Card, next.DiscountPct = usagestore.PricingCard, p.card, p.pct
	case p.set["subscription"]:
		return p.subscriptionPricing(next, old)
	}
	return next, nil
}

// subscriptionPricing makes a subscription pricing. A value that the flags do not give stays as it is on the old pricing.
func (p priceChange) subscriptionPricing(next, old usagestore.AccountPricing) (usagestore.AccountPricing, error) {
	next.Kind, next.Fee = usagestore.PricingSubscription, &p.subscription
	if old.Kind == usagestore.PricingSubscription {
		next.Period, next.RenewDay, next.RenewMonth, next.WeighCard = old.Period, old.RenewDay, old.RenewMonth, old.WeighCard
	}
	if p.set["period"] {
		if usagestore.PricePeriod(p.period) != cmpPeriod(next.Period) {
			next.RenewDay, next.RenewMonth = nil, nil
		}
		next.Period = usagestore.PricePeriod(p.period)
	}
	if p.set["weigh"] {
		next.WeighCard = p.weigh
	}
	if p.set["renews"] {
		day, month, err := parseRenews(p.renews, cmpPeriod(next.Period) == usagestore.PeriodYearly)
		if err != nil {
			return next, err
		}
		next.RenewDay, next.RenewMonth = &day, nil
		if month > 0 {
			next.RenewMonth = &month
		}
	}
	return next, nil
}

func cmpPeriod(p usagestore.PricePeriod) usagestore.PricePeriod {
	if p == "" {
		return usagestore.PeriodMonthly
	}
	return p
}

// parseRenews reads a day for a monthly fee, or MM-DD for a yearly fee.
func parseRenews(v string, yearly bool) (day, month int, err error) {
	if yearly {
		m, d, ok := strings.Cut(v, "-")
		month, merr := strconv.Atoi(m)
		day, derr := strconv.Atoi(d)
		if !ok || merr != nil || derr != nil || month < 1 || month > 12 || day < 1 || day > 31 {
			return 0, 0, &exitError{2, fmt.Errorf("Give --renews as MM-DD for a yearly fee, not %q.", v)}
		}
		return day, month, nil
	}
	day, derr := strconv.Atoi(v)
	if derr != nil || day < 1 || day > 31 {
		return 0, 0, &exitError{2, fmt.Errorf("Give --renews as a day from 1 to 31 for a monthly fee, not %q.", v)}
	}
	return day, 0, nil
}

func (c *cli) printAccountPrice(v usagestore.AccountPriceView) error {
	fmt.Fprintf(c.out, "Account %s (%s)\n", v.Account, cmpFirst(v.Label, v.Account))
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	row := func(k, val string) { fmt.Fprintf(tw, "  %s\t%s\n", k, val) }
	pricing := describePricing(v.Pricing)
	if v.Pricing.Kind == usagestore.PricingSubscription {
		pricing += ", weighed with " + cmpFirst(v.Pricing.WeighCard, usagestore.BuiltInCard)
	}
	row("pricing", pricing)
	state := "open"
	if v.Period.Ended {
		state = "ended"
	}
	row("period", c.periodText(v.Period)+" ("+state+")")
	row("tokens", tokens(v.Tokens))
	list, est := costCells(v.Cost)
	if v.Pricing.Kind == usagestore.PricingNone && v.Tokens > 0 {
		list, est = "-", "not priced"
		if v.ReferenceUSD != nil {
			list = usd(*v.ReferenceUSD) + " (card " + v.ReferenceCard + ")"
		}
	}
	row("list value", list)
	row("cost", strings.Replace(est, "≈", "≈ ", 1))
	if err := tw.Flush(); err != nil {
		return err
	}
	if v.Pricing.Kind == usagestore.PricingSubscription && v.Factor != nil && v.WeighedUSD != nil && v.Pricing.Fee != nil {
		line := fmt.Sprintf("List value %s · fee %s · factor × %.3f", usd(*v.WeighedUSD), usd(*v.Pricing.Fee), *v.Factor)
		if e := v.Example; e != nil {
			mark := "≈ "
			if !v.Cost.Provisional {
				mark = ""
			}
			line += fmt.Sprintf(" · %s %s → %s%s", e.Item, usd(e.ListUSD), mark, usd(e.USD))
		}
		fmt.Fprintln(c.out, line)
	}
	return nil
}
