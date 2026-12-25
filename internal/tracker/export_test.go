package tracker

import (
	"context"
	"database/sql"
)

type counted struct {
	q querier
	n *int
}

func (c counted) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	*c.n++
	return c.q.QueryContext(ctx, query, args...)
}

func (c counted) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	*c.n++
	return c.q.QueryRowContext(ctx, query, args...)
}

// CountReads gives the number of the queries of the reads of s from now on.
func CountReads(s *Store) *int {
	n, reads := new(int), s.reads
	s.reads = func(ctx context.Context) querier { return counted{reads(ctx), n} }
	return n
}
