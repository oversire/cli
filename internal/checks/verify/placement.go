package verify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
)

const maxOrder = 64

// DefaultPlacement is the old rule: no order, and only heavy runs go to other machines.
func DefaultPlacement() checks.VerifyPlacement {
	return checks.VerifyPlacement{Order: []string{}, Place: checks.VerifyPlaceHeavy}
}

// Placement gives the stored placement, or the default when none is stored.
func (l *Ledger) Placement(ctx context.Context) (checks.VerifyPlacement, error) {
	var body string
	err := l.db.Read(ctx).QueryRowContext(ctx, `SELECT body FROM verify_placement WHERE id = 1`).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultPlacement(), nil
	}
	if err != nil {
		return checks.VerifyPlacement{}, err
	}
	var p checks.VerifyPlacement
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		return checks.VerifyPlacement{}, err
	}
	if p.Order == nil {
		p.Order = []string{}
	}
	if p.Place == "" {
		p.Place = checks.VerifyPlaceHeavy
	}
	return p, nil
}

// SetPlacement checks and stores the placement. by is the machine of the change.
func (l *Ledger) SetPlacement(ctx context.Context, p checks.VerifyPlacement, by string, now time.Time) (checks.VerifyPlacement, error) {
	if p.Place == "" {
		p.Place = checks.VerifyPlaceHeavy
	}
	switch p.Place {
	case checks.VerifyPlaceHeavy, checks.VerifyPlaceAll, checks.VerifyPlaceNone:
	default:
		return checks.VerifyPlacement{}, app.Refuse(app.Invalid, "place must be heavy, all or none.")
	}
	if len(p.Order) > maxOrder {
		return checks.VerifyPlacement{}, app.Refuse(app.Invalid, "The order has at most %d machines.", maxOrder)
	}
	order := make([]string, 0, len(p.Order))
	for _, m := range p.Order {
		switch {
		case strings.TrimSpace(m) == "":
			return checks.VerifyPlacement{}, app.Refuse(app.Invalid, "A machine name in the order is empty.")
		case slices.Contains(order, m):
			return checks.VerifyPlacement{}, app.Refuse(app.Invalid, "%s is twice in the order.", m)
		}
		order = append(order, m)
	}
	at := now.UTC()
	out := checks.VerifyPlacement{Order: order, Place: p.Place, UpdatedAt: &at, UpdatedBy: by}
	body, err := json.Marshal(out)
	if err != nil {
		return checks.VerifyPlacement{}, err
	}
	if _, err := l.db.ExecContext(ctx, `INSERT INTO verify_placement (id, body) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET body = excluded.body`, string(body)); err != nil {
		return checks.VerifyPlacement{}, fmt.Errorf("verify: store the placement: %w", err)
	}
	return out, nil
}
