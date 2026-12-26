package events

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
)

// AccountHours gives the cells of one defined account in [since, until), by model and time bucket. The account has its own
// rows and the rows of the observed accounts that link to it. The Mac login id <harness>:login has the rows of the harness
// with no defined account. Group is 0 in each cell.
func (s *UsageStore) AccountHours(ctx context.Context, account string, links AccountLinks, since, until time.Time) ([]UsageCell, error) {
	return s.accountCells(ctx, account, links, since, until, false)
}

// AccountItemHours is AccountHours with the item in each cell.
func (s *UsageStore) AccountItemHours(ctx context.Context, account string, links AccountLinks, since, until time.Time) ([]UsageCell, error) {
	return s.accountCells(ctx, account, links, since, until, true)
}

func (s *UsageStore) accountCells(ctx context.Context, account string, links AccountLinks, since, until time.Time, byItem bool) ([]UsageCell, error) {
	item := "''"
	if byItem {
		item = "COALESCE(item, '')"
	}
	match, arg := `(account = ? OR (COALESCE(account, '') = '' AND COALESCE(observed_account, '') <> ''))`, account
	harness, login := wire.LoginHarness(account)
	if login {
		match, arg = `harness = ? AND COALESCE(account, '') = ''`, harness
	}
	query := `SELECT COALESCE(account, ''), COALESCE(observed_account, ''), model, ` + item + `, at / ` + strconv.Itoa(bucketMillis) + `,
		SUM(input), SUM(output), SUM(cache_read), SUM(cache_write_5m), SUM(cache_write_1h), SUM(reasoning) FROM usage
		WHERE at >= ? AND at < ? AND ` + match + `
		GROUP BY 1, 2, 3, 4, 5`
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, query, since.UnixMilli(), until.UnixMilli(), arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type key struct {
		model, item string
		bucket      int64
	}
	sums := map[key]*UsageCell{}
	for rows.Next() {
		var acct, observed, model, it string
		var bucket int64
		var t wire.TokenCounts
		if err := rows.Scan(&acct, &observed, &model, &it, &bucket, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite5m, &t.CacheWrite1h, &t.Reasoning); err != nil {
			return nil, err
		}
		if d := definedAccount(acct, observed, links); login && d != "" || !login && d != account {
			continue
		}
		k := key{model, it, bucket}
		c := sums[k]
		if c == nil {
			c = &UsageCell{Account: account, Model: model, Item: it, Hour: time.UnixMilli(bucket * bucketMillis).UTC()}
			sums[k] = c
		}
		c.Tokens.Add(t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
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
	return out, nil
}

// LoginHarnesses gives the harnesses with rows in [since, until) and no defined account, sorted. It skips
// api-key: the calls of the daemon with the API key have no login on a Mac.
func (s *UsageStore) LoginHarnesses(ctx context.Context, links AccountLinks, since, until time.Time) ([]string, error) {
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, `SELECT DISTINCT harness, COALESCE(observed_account, '') FROM usage
		WHERE at >= ? AND at < ? AND COALESCE(account, '') = '' AND harness <> 'api-key'`, since.UnixMilli(), until.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var harness, observed string
		if err := rows.Scan(&harness, &observed); err != nil {
			return nil, err
		}
		if definedAccount("", observed, links) == "" && !slices.Contains(out, harness) {
			out = append(out, harness)
		}
	}
	slices.Sort(out)
	return out, rows.Err()
}
