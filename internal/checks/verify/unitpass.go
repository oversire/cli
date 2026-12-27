package verify

import (
	"context"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/store"
)

// UnitPasses gives the unit passes of the keys. An unknown key is not in the answer.
func (l *Ledger) UnitPasses(ctx context.Context, keys []string) (map[string]checks.UnitPass, error) {
	out := map[string]checks.UnitPass{}
	for i := 0; i < len(keys); i += 500 {
		part := keys[i:min(i+500, len(keys))]
		args := make([]any, len(part))
		for j, k := range part {
			args[j] = k
		}
		rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT key, repo, suite, unit, run, machine, at FROM verify_unit_passes WHERE key IN (?`+
			strings.Repeat(", ?", len(part)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p checks.UnitPass
			var at int64
			if err := rows.Scan(&p.Key, &p.Repo, &p.Suite, &p.Unit, &p.Run, &p.Machine, &at); err != nil {
				rows.Close()
				return nil, err
			}
			p.At = time.UnixMilli(at).UTC()
			out[p.Key] = p
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// AddUnitPasses keeps the newest pass of each key.
func (l *Ledger) AddUnitPasses(ctx context.Context, passes []checks.UnitPass) error {
	return l.db.Tx(ctx, func(tx *store.Tx) error {
		for _, p := range passes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO verify_unit_passes (key, repo, suite, unit, run, machine, at) VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(key) DO UPDATE SET repo = excluded.repo, suite = excluded.suite, unit = excluded.unit, run = excluded.run,
				machine = excluded.machine, at = excluded.at WHERE excluded.at >= verify_unit_passes.at`,
				p.Key, p.Repo, p.Suite, p.Unit, p.Run, p.Machine, p.At.UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
}

// PruneUnitPasses drops the passes from before before.
func (l *Ledger) PruneUnitPasses(ctx context.Context, before time.Time) (int64, error) {
	res, err := l.db.ExecContext(ctx, `DELETE FROM verify_unit_passes WHERE at < ?`, before.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UnitPasses calls POST /v1/verify/unit-passes/query.
func (h *HomeClient) UnitPasses(ctx context.Context, keys []string) (map[string]checks.UnitPass, error) {
	var page checks.UnitPassesPage
	if err := h.do(ctx, "POST", "/v1/verify/unit-passes/query", nil, 0, checks.UnitPassQuery{Keys: keys}, &page); err != nil {
		return nil, err
	}
	out := map[string]checks.UnitPass{}
	for _, p := range page.Passes {
		out[p.Key] = p
	}
	return out, nil
}

// AddUnitPasses calls POST /v1/verify/unit-passes.
func (h *HomeClient) AddUnitPasses(ctx context.Context, passes []checks.UnitPass) error {
	return h.do(ctx, "POST", "/v1/verify/unit-passes", nil, 0, checks.UnitPassesPage{Passes: passes}, nil)
}

// UnitStore is the unit ledger of the selector (testmap.UnitLedger): the home ledger, else the local ledger.
type UnitStore struct {
	local *Ledger
	home  *HomeClient // nil: local only
}

func NewUnitStore(local *Ledger, home *HomeClient) *UnitStore {
	return &UnitStore{local: local, home: home}
}

func (u *UnitStore) UnitPasses(ctx context.Context, keys []string) (map[string]checks.UnitPass, error) {
	if len(keys) == 0 {
		return map[string]checks.UnitPass{}, nil
	}
	if u.home != nil && !u.home.IsHome() {
		got, err := u.home.UnitPasses(ctx, keys)
		if !homeGone(err) {
			return got, err
		}
	}
	return u.local.UnitPasses(ctx, keys)
}

func (u *UnitStore) AddUnitPasses(ctx context.Context, passes []checks.UnitPass) error {
	if len(passes) == 0 {
		return nil
	}
	if u.home != nil && !u.home.IsHome() {
		err := u.home.AddUnitPasses(ctx, passes)
		if !homeGone(err) {
			return err
		}
	}
	return u.local.AddUnitPasses(ctx, passes)
}
