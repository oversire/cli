// Package prices is the one place that calculates a cost. It holds the rate cards, the model match, the rate lookup, the
// subscription spread and the price book of the home daemon. A cost is never stored.
package prices

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/usage"
)

// The weights of a token kind for a model with no row. One unit is the input price of the base row.
const (
	weightOutput       = 5.0
	weightCacheRead    = 0.1
	weightCacheWrite5m = 1.25
	weightCacheWrite1h = 2.0
)

// CostParts is a value in USD for each token kind.
type CostParts struct {
	Input, Output, CacheRead, CacheWrite5m, CacheWrite1h float64
}

// Sum adds the five parts.
func (p CostParts) Sum() float64 {
	return p.Input + p.Output + p.CacheRead + p.CacheWrite5m + p.CacheWrite1h
}

// Scale gives each part times f.
func (p CostParts) Scale(f float64) CostParts {
	return CostParts{p.Input * f, p.Output * f, p.CacheRead * f, p.CacheWrite5m * f, p.CacheWrite1h * f}
}

// Add adds the parts of o.
func (p *CostParts) Add(o CostParts) {
	p.Input += o.Input
	p.Output += o.Output
	p.CacheRead += o.CacheRead
	p.CacheWrite5m += o.CacheWrite5m
	p.CacheWrite1h += o.CacheWrite1h
}

const perMillion = 1e6

// Card is a checked rate card with its rows indexed for the lookup.
type Card struct {
	card   usage.RateCard
	exact  map[string][]usage.RateRow // by the model of the row
	normal map[string][]usage.RateRow // by NormalModel of the model of the row
}

// NewCard checks rc and indexes its rows.
func NewCard(rc usage.RateCard) (*Card, error) {
	if err := rc.Check(); err != nil {
		return nil, fmt.Errorf("card %s: %w", rc.ID, err)
	}
	c := &Card{card: rc, exact: map[string][]usage.RateRow{}, normal: map[string][]usage.RateRow{}}
	for _, r := range rc.Rows {
		c.exact[r.Model] = append(c.exact[r.Model], r)
		n := usage.NormalModel(r.Model)
		c.normal[n] = append(c.normal[n], r)
	}
	for _, m := range []map[string][]usage.RateRow{c.exact, c.normal} {
		for _, rows := range m {
			slices.SortStableFunc(rows, func(a, b usage.RateRow) int { return strings.Compare(a.ValidFrom, b.ValidFrom) })
		}
	}
	return c, nil
}

// Row gives the row of a model on a day: the rows of the same model id first, else the rows of the same NormalModel.
// The row with the latest validFrom on or before the day applies. Before the first validFrom, the first row applies.
// The day is the calendar day of day in its own location.
func (c *Card) Row(model string, day time.Time) (usage.RateRow, bool) {
	rows := c.exact[model]
	if len(rows) == 0 {
		rows = c.normal[usage.NormalModel(model)]
	}
	if len(rows) == 0 {
		return usage.RateRow{}, false
	}
	d := day.Format(time.DateOnly)
	row := rows[0]
	for _, r := range rows {
		if r.ValidFrom > d {
			break
		}
		row = r
	}
	return row, true
}

// List gives the value at list price of t. It is false when the card has no row for the model. Reasoning has no price.
func (c *Card) List(model string, day time.Time, t usage.TokenCounts) (CostParts, bool) {
	r, ok := c.Row(model, day)
	if !ok {
		return CostParts{}, false
	}
	return CostParts{
		Input:        float64(t.Input) * r.Input / perMillion,
		Output:       float64(t.Output) * r.Output / perMillion,
		CacheRead:    float64(t.CacheRead) * r.CacheRead / perMillion,
		CacheWrite5m: float64(t.CacheWrite5m) * r.Write5m / perMillion,
		CacheWrite1h: float64(t.CacheWrite1h) * r.Write1h / perMillion,
	}, true
}

// weighParts is the weighed value of t for each kind. listed is false when the card has no row and the fixed kind weights apply.
func (c *Card) weighParts(model string, day time.Time, t usage.TokenCounts) (parts CostParts, listed bool) {
	if p, ok := c.List(model, day, t); ok {
		return p, true
	}
	unit := 1.0
	if r, ok := c.Row(c.card.BaseModel, day); ok && c.card.BaseModel != "" {
		unit = r.Input
	}
	unit /= perMillion
	return CostParts{
		Input:        float64(t.Input) * unit,
		Output:       float64(t.Output) * weightOutput * unit,
		CacheRead:    float64(t.CacheRead) * weightCacheRead * unit,
		CacheWrite5m: float64(t.CacheWrite5m) * weightCacheWrite5m * unit,
		CacheWrite1h: float64(t.CacheWrite1h) * weightCacheWrite1h * unit,
	}, false
}

// Weighed gives the weighed value of t in USD: the list value when the card has a row, else the fixed kind weights
// with the input price of the base model row.
func (c *Card) Weighed(model string, day time.Time, t usage.TokenCounts) (usd float64, listed bool) {
	p, listed := c.weighParts(model, day, t)
	return p.Sum(), listed
}

// latest gives the row of a day for the model with the latest validFrom among the models that start with prefix.
func (c *Card) latest(prefix string, day time.Time) (usage.RateRow, bool) {
	var best usage.RateRow
	found := false
	for n := range c.normal {
		if !strings.HasPrefix(n, prefix) {
			continue
		}
		r, _ := c.Row(n, day)
		if !found || r.ValidFrom > best.ValidFrom || r.ValidFrom == best.ValidFrom && r.Model > best.Model {
			best, found = r, true
		}
	}
	return best, found
}
