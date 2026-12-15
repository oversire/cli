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
// rows and the rows of the observed accounts that link to it. Group is 0 in each cell.
func (s *Store) AccountHours(ctx context.Context, account string, links AccountLinks, since, until time.Time) ([]UsageCell, error) {
	return s.accountCells(ctx, account, links, since, until, false)
}

// AccountItemHours is AccountHours with the item in each cell.
func (s *Store) AccountItemHours(ctx context.Context, account string, links AccountLinks, since, until time.Time) ([]UsageCell, error) {
	return s.accountCells(ctx, account, links, since, until, true)
}

func (s *Store) accountCells(ctx context.Context, account string, links AccountLinks, since, until time.Time, byItem bool) ([]UsageCell, error) {
	item := "''"
	if byItem {
		item = "COALESCE(item, '')"
	}
	query := `SELECT COALESCE(account, ''), COALESCE(observed_account, ''), model, ` + item + `, at / ` + strconv.Itoa(bucketMillis) + `,
		SUM(input), SUM(output), SUM(cache_read), SUM(cache_write_5m), SUM(cache_write_1h), SUM(reasoning) FROM usage
		WHERE at >= ? AND at < ? AND (account = ? OR (COALESCE(account, '') = '' AND COALESCE(observed_account, '') <> ''))
		GROUP BY 1, 2, 3, 4, 5`
	rows, err := s.read.QueryContext(ctx, query, since.UnixMilli(), until.UnixMilli(), account)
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
		if definedAccount(acct, observed, links) != account {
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
