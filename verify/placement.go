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

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxOrder = 64

// DefaultPlacement is the old rule: no order, and only heavy runs go to other machines.
func DefaultPlacement() wire.VerifyPlacement {
	return wire.VerifyPlacement{Order: []string{}, Place: wire.VerifyPlaceHeavy}
}

// Placement gives the stored placement, or the default when none is stored.
func (l *Ledger) Placement(ctx context.Context) (wire.VerifyPlacement, error) {
	var body string
	err := l.db.QueryRowContext(ctx, `SELECT body FROM placement WHERE id = 1`).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultPlacement(), nil
	}
	if err != nil {
		return wire.VerifyPlacement{}, err
	}
	var p wire.VerifyPlacement
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		return wire.VerifyPlacement{}, err
	}
	if p.Order == nil {
		p.Order = []string{}
	}
	if p.Place == "" {
		p.Place = wire.VerifyPlaceHeavy
	}
	return p, nil
}

// SetPlacement checks and stores the placement. by is the machine of the change.
func (l *Ledger) SetPlacement(ctx context.Context, p wire.VerifyPlacement, by string, now time.Time) (wire.VerifyPlacement, error) {
	if p.Place == "" {
		p.Place = wire.VerifyPlaceHeavy
	}
	switch p.Place {
	case wire.VerifyPlaceHeavy, wire.VerifyPlaceAll, wire.VerifyPlaceNone:
	default:
		return wire.VerifyPlacement{}, server.Refuse(server.Invalid, "place must be heavy, all or none.")
	}
	if len(p.Order) > maxOrder {
		return wire.VerifyPlacement{}, server.Refuse(server.Invalid, "The order has at most %d machines.", maxOrder)
	}
	order := make([]string, 0, len(p.Order))
	for _, m := range p.Order {
		switch {
		case strings.TrimSpace(m) == "":
			return wire.VerifyPlacement{}, server.Refuse(server.Invalid, "A machine name in the order is empty.")
		case slices.Contains(order, m):
			return wire.VerifyPlacement{}, server.Refuse(server.Invalid, "%s is twice in the order.", m)
		}
		order = append(order, m)
	}
	at := now.UTC()
	out := wire.VerifyPlacement{Order: order, Place: p.Place, UpdatedAt: &at, UpdatedBy: by}
	body, err := json.Marshal(out)
	if err != nil {
		return wire.VerifyPlacement{}, err
	}
	if _, err := l.db.ExecContext(ctx, `INSERT INTO placement (id, body) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET body = excluded.body`, string(body)); err != nil {
		return wire.VerifyPlacement{}, fmt.Errorf("verify: store the placement: %w", err)
	}
	return out, nil
}
