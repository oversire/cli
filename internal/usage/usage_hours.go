package usage

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
)

// UsageHour is the tokens of the usage rows with the same account, observed account, harness, model, item and time.
// At is the start of the 15-minute bucket, or the time of the rows when a bound of the read cuts the bucket.
type UsageHour struct {
	Account, Observed, Harness, Model, Item string
	At                                      time.Time
	Tokens                                  TokenCounts
}

// UsageHours is the usage of one read. It gives the cells of each account.
type UsageHours []UsageHour

// ReadHours reads the usage of all accounts from the first to the last of bounds. A later cut of the answer is exact at
// each of bounds, and at each start of a bucket.
func (s *Store) ReadHours(ctx context.Context, bounds ...time.Time) (UsageHours, error) {
	return s.readHours(ctx, bounds, "COALESCE(item, '')", "1")
}

// AccountHours gives the cells of one defined account in [since, until), by model and time bucket (UsageHours.Cells).
func (s *Store) AccountHours(ctx context.Context, account string, links AccountLinks, since, until time.Time) ([]UsageCell, error) {
	match, arg := `(account = ? OR (COALESCE(account, '') = '' AND COALESCE(observed_account, '') <> ''))`, account
	if harness, login := agent.LoginHarness(account); login {
		match, arg = `harness = ? AND COALESCE(account, '') = ''`, harness
	}
	hours, err := s.readHours(ctx, []time.Time{since, until}, "''", match, arg)
	if err != nil {
		return nil, err
	}
	return hours.Cells(account, links, since, until, false), nil
}

// readHours is ReadHours with the SQL of the item column and of a filter.
func (s *Store) readHours(ctx context.Context, bounds []time.Time, item, match string, args ...any) (UsageHours, error) {
	size := strconv.Itoa(bucketMillis)
	at := "at / " + size + " * " + size
	var cut []string
	for _, b := range bounds {
		if ms := b.UnixMilli(); ms%bucketMillis != 0 {
			cut = append(cut, strconv.FormatInt(ms/bucketMillis, 10))
		}
	}
	if len(cut) > 0 {
		at = "CASE WHEN at / " + size + " IN (" + strings.Join(cut, ",") + ") THEN at ELSE " + at + " END"
	}
	span := []any{slices.MinFunc(bounds, time.Time.Compare).UnixMilli(), slices.MaxFunc(bounds, time.Time.Compare).UnixMilli()}
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, `SELECT COALESCE(account, ''), COALESCE(observed_account, ''), harness, model, `+item+`, `+at+`,
		SUM(input), SUM(output), SUM(cache_read), SUM(cache_write_5m), SUM(cache_write_1h), SUM(reasoning) FROM usage
		WHERE at >= ? AND at < ? AND `+match+`
		GROUP BY 1, 2, 3, 4, 5, 6`, append(span, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out UsageHours
	for rows.Next() {
		var h UsageHour
		var ms int64
		t := &h.Tokens
		if err := rows.Scan(&h.Account, &h.Observed, &h.Harness, &h.Model, &h.Item, &ms,
			&t.Input, &t.Output, &t.CacheRead, &t.CacheWrite5m, &t.CacheWrite1h, &t.Reasoning); err != nil {
			return nil, err
		}
		h.At = time.UnixMilli(ms).UTC()
		out = append(out, h)
	}
	return out, rows.Err()
}

// within tells if h is in [since, until), with the milliseconds that the SQL compares.
func (h UsageHour) within(since, until time.Time) bool {
	ms := h.At.UnixMilli()
	return ms >= since.UnixMilli() && ms < until.UnixMilli()
}

// Cells gives the cells of one defined account in [since, until), by model and time bucket, and with byItem by item.
// The account has its own rows and the rows of the observed accounts that link to it. The Mac login id <harness>:login
// has the rows of the harness with no defined account. Group is 0 in each cell.
func (hs UsageHours) Cells(account string, links AccountLinks, since, until time.Time, byItem bool) []UsageCell {
	harness, login := agent.LoginHarness(account)
	type key struct {
		model, item string
		bucket      int64
	}
	sums := map[key]*UsageCell{}
	for _, h := range hs {
		switch {
		case !h.within(since, until):
			continue
		case login:
			if h.Harness != harness || h.Account != "" || definedAccount("", h.Observed, links) != "" {
				continue
			}
		case definedAccount(h.Account, h.Observed, links) != account:
			continue
		}
		k := key{model: h.Model, bucket: h.At.UnixMilli() / bucketMillis}
		if byItem {
			k.item = h.Item
		}
		c := sums[k]
		if c == nil {
			c = &UsageCell{Account: account, Model: k.model, Item: k.item, Hour: time.UnixMilli(k.bucket * bucketMillis).UTC()}
			sums[k] = c
		}
		c.Tokens.Add(h.Tokens)
	}
	out := make([]UsageCell, 0, len(sums))
	for _, c := range sums {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(a, b UsageCell) int {
		if c := a.Hour.Compare(b.Hour); c != 0 {
			return c
		}
		return strings.Compare(a.Model+"\x00"+a.Item, b.Model+"\x00"+b.Item)
	})
	return out
}

// LoginHarnesses gives the harnesses with rows in [since, until) and no defined account, sorted. It skips
// api-key: the calls of the daemon with the API key have no login on a Mac.
func (hs UsageHours) LoginHarnesses(links AccountLinks, since, until time.Time) []string {
	var out []string
	for _, h := range hs {
		if h.within(since, until) && h.Account == "" && h.Harness != "api-key" && definedAccount("", h.Observed, links) == "" &&
			!slices.Contains(out, h.Harness) {
			out = append(out, h.Harness)
		}
	}
	slices.Sort(out)
	return out
}
