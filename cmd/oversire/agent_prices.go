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

	"github.com/oversire/cli/wire"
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

func init() {
	addAgentCmd(agentCmd{path: "account price", order: 40, usage: accountPriceLine, run: (*cli).accountPrice})
	addAgentCmd(agentCmd{path: "prices ls", order: 60, usage: pricesLsLine, run: (*cli).pricesLs})
	addAgentCmd(agentCmd{path: "prices show", order: 61, usage: pricesShowLine, run: (*cli).pricesShow})
	addAgentCmd(agentCmd{path: "prices set", order: 62, usage: pricesSetLine, run: (*cli).pricesSet})
	addAgentCmd(agentCmd{path: "prices rm", order: 63, usage: pricesRmLine, run: (*cli).pricesRm})
	addAgentCmd(agentCmd{path: "prices import", order: 64, usage: pricesImportLine, run: (*cli).pricesImport})
	addAgentCmd(agentCmd{path: "prices export", order: 65, usage: pricesExportLine, run: (*cli).pricesExport})
	addAgentCmd(agentCmd{path: "prices card add", order: 66, usage: cardAddLine, run: (*cli).cardAdd})
	addAgentCmd(agentCmd{path: "prices card set", order: 67, usage: cardSetLine, run: (*cli).cardSet})
	addAgentCmd(agentCmd{path: "prices card rm", order: 68, usage: cardRmLine, human: true, run: (*cli).cardRm})
}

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
func costCells(c wire.UsageCost) (list, est string) {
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
func describePricing(p wire.AccountPricing) string {
	switch p.Kind {
	case wire.PricingSubscription:
		per, renew := "month", ""
		day := 1
		if p.RenewDay != nil {
			day = *p.RenewDay
		}
		if p.Period == wire.PeriodYearly {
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
	case wire.PricingCard:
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

func (c *cli) periodText(p wire.AccountPeriod) string {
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
	var page wire.PricesPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ACCOUNT\tPRICING\tPERIOD\tTOKENS\tLIST\tEST. COST\t%")
	for _, a := range page.Accounts {
		list, est := costCells(a.Cost)
		if a.Pricing.Kind == wire.PricingNone && a.Tokens > 0 {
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
	if len(page.Accounts) == 0 {
		fmt.Fprintln(tw, "No defined accounts and no usage with no account.")
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(c.out)
	tw = tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "CARD\tNAME\tPROVIDER\tMODELS\tDATES\tDISCOUNT\tUSED BY")
	for _, v := range page.Cards {
		models := map[string]bool{}
		for _, r := range v.Card.Rows {
			models[wire.NormalModel(r.Model)] = true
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
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, u := range page.Unpriced {
		fmt.Fprintf(c.out, "⚠ %s has %s tokens and no price on any card. Add it: oversire agent prices set CARD %s --input N --output N --write-5m N --write-1h N --cache-read N\n",
			u.Model, tokens(u.Tokens), u.Model)
	}
	return nil
}

func (c *cli) validCard(id, usage string) error {
	if !wire.ValidCardID(id) {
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
	var v wire.RateCardView
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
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
	rows := v.InForce
	if *at == "" {
		rows = latestRows(v.Card.Rows)
	}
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
func latestRows(rows []wire.RateRow) []wire.RateRow {
	var out []wire.RateRow
	for _, r := range rows {
		i := slices.IndexFunc(out, func(o wire.RateRow) bool { return sameModel(o.Model, r.Model) })
		switch {
		case i < 0:
			out = append(out, r)
		case r.ValidFrom > out[i].ValidFrom:
			out[i] = r
		}
	}
	return out
}

func sameModel(a, b string) bool { return a == b || wire.NormalModel(a) == wire.NormalModel(b) }

// editCard reads the card, runs edit on a copy and writes it. A 409 from a change in between gives one more try.
// edit gives the text to print. A missing card is an error unless create is set.
func (c *cli) editCard(ctx context.Context, d daemonClient, id, via string, create bool, edit func(card *wire.RateCard, created bool) (string, error)) (string, error) {
	for try := 0; ; try++ {
		var cur wire.RateCardView
		created := false
		switch err := d.call(ctx, http.MethodGet, cardPath(id), nil, &cur); {
		case isNotFound(err) && create:
			created, cur.Card = true, wire.RateCard{ID: id}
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
			card.Rows = []wire.RateRow{}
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
	usage := pricesSetLine + pricesNote
	fs := flag.NewFlagSet("agent prices set", flag.ContinueOnError)
	input := fs.Float64("input", 0, "input price")
	output := fs.Float64("output", 0, "output price")
	write5m := fs.Float64("write-5m", 0, "cache write 5m price")
	write1h := fs.Float64("write-1h", 0, "cache write 1h price")
	cacheRead := fs.Float64("cache-read", 0, "cache read price")
	from := fs.String("from", "", "the day the price starts")
	note := fs.String("note", "", "the note of the row")
	words, err := parseMixed(fs, args, usage)
	if err != nil {
		return err
	}
	if len(words) != 2 {
		return agentUsageError(usage)
	}
	id, model := words[0], words[1]
	if err := c.validCard(id, usage); err != nil {
		return err
	}
	set := changedFlags(fs)
	prices := map[string]*float64{"input": input, "output": output, "write-5m": write5m, "write-1h": write1h, "cache-read": cacheRead}
	if set["from"] {
		if err := validDate("from", *from); err != nil {
			return err
		}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	msg, err := c.editCard(ctx, d, id, "", false, func(card *wire.RateCard, _ bool) (string, error) {
		idx := -1
		date := *from
		if date == "" {
			latest := ""
			for _, r := range card.Rows {
				latest = max(latest, r.ValidFrom)
			}
			for i, r := range card.Rows {
				if sameModel(r.Model, model) && (idx < 0 || r.ValidFrom > card.Rows[idx].ValidFrom) {
					idx = i
				}
			}
			if date = latest; date == "" {
				date = c.today()
			}
		} else {
			idx = slices.IndexFunc(card.Rows, func(r wire.RateRow) bool { return sameModel(r.Model, model) && r.ValidFrom == date })
		}
		var row wire.RateRow
		if idx >= 0 {
			row = card.Rows[idx]
			if !(set["input"] || set["output"] || set["write-5m"] || set["write-1h"] || set["cache-read"] || set["note"]) {
				return "", agentUsageError(usage)
			}
		} else {
			var missing []string
			for _, k := range []string{"input", "output", "write-5m", "write-1h", "cache-read"} {
				if !set[k] {
					missing = append(missing, "--"+k)
				}
			}
			if len(missing) > 0 {
				return "", &exitError{2, fmt.Errorf("A new row needs all five prices. Missing: %s.", strings.Join(missing, ", "))}
			}
			row = wire.RateRow{Model: model, ValidFrom: date}
		}
		for k, dst := range map[string]*float64{"input": &row.Input, "output": &row.Output, "write-5m": &row.Write5m, "write-1h": &row.Write1h, "cache-read": &row.CacheRead} {
			if set[k] {
				*dst = *prices[k]
			}
		}
		if set["note"] {
			row.Note = *note
		}
		if idx >= 0 {
			card.Rows[idx] = row
		} else {
			card.Rows = append(card.Rows, row)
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
	msg, err := c.editCard(ctx, d, id, "", false, func(card *wire.RateCard, _ bool) (string, error) {
		n := len(card.Rows)
		card.Rows = slices.DeleteFunc(card.Rows, func(r wire.RateRow) bool {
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
	var in wire.RateCard
	if err := wire.Decode(data, &in); err != nil {
		return &exitError{2, fmt.Errorf("The file is not a RateCard JSON: %w", err)}
	}
	if in.ID != "" && in.ID != id {
		return &exitError{2, fmt.Errorf("The id in the file is %s, not %s.", in.ID, id)}
	}
	in.ID = id
	if in.Rows == nil {
		in.Rows = []wire.RateRow{}
	}
	if err := in.Check(); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	msg, err := c.editCard(ctx, d, id, "import", true, func(card *wire.RateCard, _ bool) (string, error) {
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
	var v wire.RateCardView
	if err := d.call(ctx, http.MethodGet, cardPath(id), nil, &v); err != nil {
		return pricesErr(err)
	}
	v.Card.UpdatedBy = ""
	if v.Card.Rows == nil {
		v.Card.Rows = []wire.RateRow{}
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
	fs := flag.NewFlagSet("agent prices card add", flag.ContinueOnError)
	name := fs.String("name", "", "the name")
	provider := fs.String("provider", "", "the provider")
	discount := fs.String("discount", "", "the discount in percent")
	copyFrom := fs.String("copy", "", "the card to copy")
	words, err := parseMixed(fs, args, cardAddLine)
	if err != nil {
		return err
	}
	id, err := oneName(words, cardAddLine)
	if err != nil {
		return err
	}
	if err := c.validCard(id, cardAddLine); err != nil {
		return err
	}
	set := changedFlags(fs)
	if *name == "" {
		return &exitError{2, errors.New("A card needs a name. Give --name TEXT.")}
	}
	if set["copy"] {
		if err := c.validCard(*copyFrom, cardAddLine); err != nil {
			return err
		}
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
	var have wire.RateCardView
	switch err := d.call(ctx, http.MethodGet, cardPath(id), nil, &have); {
	case err == nil:
		return fmt.Errorf("The card %s exists. Change it: oversire agent prices card set %s", id, id)
	case !isNotFound(err):
		return pricesErr(err)
	}
	card := wire.RateCard{ID: id, Rows: []wire.RateRow{}}
	if set["copy"] {
		var src wire.RateCardView
		if err := d.call(ctx, http.MethodGet, cardPath(*copyFrom), nil, &src); err != nil {
			if isNotFound(err) {
				return fmt.Errorf("No card %s to copy.", *copyFrom)
			}
			return pricesErr(err)
		}
		card.Provider, card.DiscountPct, card.BaseModel = src.Card.Provider, src.Card.DiscountPct, src.Card.BaseModel
		card.Rows = slices.Clone(src.Card.Rows)
	}
	card.Name = *name
	if set["provider"] {
		card.Provider = *provider
	}
	if set["discount"] {
		card.DiscountPct = pct
	}
	if err := d.call(ctx, http.MethodPut, cardPath(id), card, nil); err != nil {
		return pricesErr(err)
	}
	fmt.Fprintf(c.out, "Card %s created with %d rows.\n", id, len(card.Rows))
	return nil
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
	msg, err := c.editCard(ctx, d, id, "", false, func(card *wire.RateCard, _ bool) (string, error) {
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
	if id == wire.BuiltInCard {
		fmt.Fprintf(c.out, "Card %s reset to the built-in rows.\n", id)
		return nil
	}
	fmt.Fprintf(c.out, "Card %s removed.\n", id)
	return nil
}

func pricePath(id string) string { return accountPath(id) + "/price" }

func (c *cli) accountPrice(ctx context.Context, args []string) error {
	usage := accountPriceLine + pricesNote
	fs := flag.NewFlagSet("agent account price", flag.ContinueOnError)
	subscription := fs.Float64("subscription", 0, "the fee of a subscription")
	period := fs.String("period", "", "monthly or yearly")
	renews := fs.String("renews", "", "the renew day, or MM-DD")
	weigh := fs.String("weigh", "", "the card that weighs the work")
	card := fs.String("card", "", "the rate card")
	discount := fs.String("discount", "", "the discount in percent")
	none := fs.Bool("none", false, "no price")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	words, err := parseMixed(fs, args, usage)
	if err != nil {
		return err
	}
	q, err := oneName(words, usage)
	if err != nil {
		return err
	}
	set := changedFlags(fs)
	kinds := 0
	for _, k := range []string{"subscription", "card", "none"} {
		if set[k] {
			kinds++
		}
	}
	bad := func(format string, a ...any) error { return &exitError{2, fmt.Errorf(format, a...)} }
	switch {
	case kinds > 1:
		return bad("Give only one of --subscription, --card and --none.")
	case kinds == 0 && (set["period"] || set["renews"] || set["weigh"] || set["discount"]):
		return bad("--period, --renews and --weigh need --subscription. --discount needs --card.")
	case set["subscription"] && set["discount"], set["card"] && (set["period"] || set["renews"] || set["weigh"]):
		return bad("--period, --renews and --weigh are for --subscription. --discount is for --card.")
	case *none && (set["period"] || set["renews"] || set["weigh"] || set["discount"]):
		return bad("--none takes no other flag.")
	}
	if set["period"] && *period != "monthly" && *period != "yearly" {
		return bad("Give --period as monthly or yearly, not %q.", *period)
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	id, err := c.resolveAccount(ctx, d, q, false)
	if err != nil {
		return pricesErr(err)
	}
	if kinds == 0 {
		var raw json.RawMessage
		if err := d.call(ctx, http.MethodGet, pricePath(id), nil, &raw); err != nil {
			return pricesErr(err)
		}
		if *asJSON {
			return c.printRaw(raw)
		}
		var v wire.AccountPriceView
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("The daemon answer is not valid: %w", err)
		}
		return c.printAccountPrice(v)
	}
	var pct *float64
	if set["discount"] {
		if pct, _, err = parseDiscount(*discount); err != nil {
			return err
		}
	}
	for try := 0; ; try++ {
		var cur wire.AccountPriceView
		if err := d.call(ctx, http.MethodGet, pricePath(id), nil, &cur); err != nil {
			return pricesErr(err)
		}
		p := wire.AccountPricing{Account: id, Kind: wire.PricingNone, UpdatedAt: cur.Pricing.UpdatedAt}
		switch {
		case set["card"]:
			p.Kind, p.Card, p.DiscountPct = wire.PricingCard, *card, pct
		case set["subscription"]:
			p, err = subscriptionPricing(p, cur.Pricing, *subscription, *period, *renews, *weigh, set)
			if err != nil {
				return err
			}
		}
		var saved wire.AccountPriceView
		err := d.call(ctx, http.MethodPut, pricePath(id), p, &saved)
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusConflict && try == 0 {
			continue
		}
		if err != nil {
			return pricesErr(err)
		}
		if *asJSON {
			return json.NewEncoder(c.out).Encode(saved)
		}
		fmt.Fprintf(c.out, "Account %s priced: %s.\n", id, describePricing(saved.Pricing))
		return nil
	}
}

// subscriptionPricing makes a subscription pricing. A value that the flags do not give stays as it is on the old pricing.
func subscriptionPricing(p, old wire.AccountPricing, feeUSD float64, period, renews, weigh string, set map[string]bool) (wire.AccountPricing, error) {
	p.Kind, p.Fee = wire.PricingSubscription, &feeUSD
	if old.Kind == wire.PricingSubscription {
		p.Period, p.RenewDay, p.RenewMonth, p.WeighCard = old.Period, old.RenewDay, old.RenewMonth, old.WeighCard
	}
	if set["period"] {
		if wire.PricePeriod(period) != cmpPeriod(p.Period) {
			p.RenewDay, p.RenewMonth = nil, nil
		}
		p.Period = wire.PricePeriod(period)
	}
	if set["weigh"] {
		p.WeighCard = weigh
	}
	if set["renews"] {
		day, month, err := parseRenews(renews, cmpPeriod(p.Period) == wire.PeriodYearly)
		if err != nil {
			return p, err
		}
		p.RenewDay, p.RenewMonth = &day, nil
		if month > 0 {
			p.RenewMonth = &month
		}
	}
	return p, nil
}

func cmpPeriod(p wire.PricePeriod) wire.PricePeriod {
	if p == "" {
		return wire.PeriodMonthly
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

func (c *cli) printAccountPrice(v wire.AccountPriceView) error {
	fmt.Fprintf(c.out, "Account %s (%s)\n", v.Account, cmpFirst(v.Label, v.Account))
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	row := func(k, val string) { fmt.Fprintf(tw, "  %s\t%s\n", k, val) }
	pricing := describePricing(v.Pricing)
	if v.Pricing.Kind == wire.PricingSubscription {
		pricing += ", weighed with " + cmpFirst(v.Pricing.WeighCard, wire.BuiltInCard)
	}
	row("pricing", pricing)
	state := "open"
	if v.Period.Ended {
		state = "ended"
	}
	row("period", c.periodText(v.Period)+" ("+state+")")
	row("tokens", tokens(v.Tokens))
	list, est := costCells(v.Cost)
	if v.Pricing.Kind == wire.PricingNone && v.Tokens > 0 {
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
	if v.Pricing.Kind == wire.PricingSubscription && v.Factor != nil && v.WeighedUSD != nil && v.Pricing.Fee != nil {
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
