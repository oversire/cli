package verify

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
)

const maxUnitKeys = 2000

// UnitPasses gives the unit passes of the keys. An unknown key is not in the answer.
func (l *Ledger) UnitPasses(ctx context.Context, keys []string) (map[string]checks.UnitPass, error) {
	out := map[string]checks.UnitPass{}
	for i := 0; i < len(keys); i += 500 {
		part := keys[i:min(i+500, len(keys))]
		args := make([]any, len(part))
		for j, k := range part {
			args[j] = k
		}
		rows, err := l.db.QueryContext(ctx, `SELECT key, repo, suite, unit, run, machine, at FROM unit_passes WHERE key IN (?`+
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
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range passes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO unit_passes (key, repo, suite, unit, run, machine, at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET repo = excluded.repo, suite = excluded.suite, unit = excluded.unit, run = excluded.run,
			machine = excluded.machine, at = excluded.at WHERE excluded.at >= unit_passes.at`,
			p.Key, p.Repo, p.Suite, p.Unit, p.Run, p.Machine, p.At.UnixMilli()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PruneUnitPasses drops the passes from before before.
func (l *Ledger) PruneUnitPasses(ctx context.Context, before time.Time) (int64, error) {
	res, err := l.db.ExecContext(ctx, `DELETE FROM unit_passes WHERE at < ?`, before.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UnitPasses calls POST /v1/verify/unit-passes/query.
func (h *HomeClient) UnitPasses(ctx context.Context, keys []string) (map[string]checks.UnitPass, error) {
	var page checks.UnitPassesPage
	if err := h.do(ctx, http.MethodPost, "/v1/verify/unit-passes/query", nil, 0, checks.UnitPassQuery{Keys: keys}, &page); err != nil {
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
	return h.do(ctx, http.MethodPost, "/v1/verify/unit-passes", nil, 0, checks.UnitPassesPage{Passes: passes}, nil)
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

// UnitPassRoutes are POST /v1/verify/unit-passes/query and POST /v1/verify/unit-passes, on home. A member forwards them.
type UnitPassRoutes struct {
	l   *Ledger
	fwd *webserver.Forward
}

func NewUnitPassRoutes(l *Ledger, fwd *webserver.Forward) *UnitPassRoutes {
	return &UnitPassRoutes{l: l, fwd: fwd}
}

func (ur *UnitPassRoutes) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/verify/unit-passes/query", Access: server.Member, Handle: ur.fwd.Wrap(ur.query)},
		{Pattern: "POST /v1/verify/unit-passes", Access: server.Member, Handle: ur.fwd.Wrap(ur.add)},
	}
}

func (ur *UnitPassRoutes) query(w http.ResponseWriter, r *http.Request) {
	var q checks.UnitPassQuery
	if !server.Decode(w, r, maxRequest, "", &q) {
		return
	}
	if len(q.Keys) > maxUnitKeys {
		server.WriteError(w, http.StatusBadRequest, "Ask for at most 2000 keys.")
		return
	}
	got, err := ur.l.UnitPasses(r.Context(), q.Keys)
	if err != nil {
		server.Fail(w, err)
		return
	}
	page := checks.UnitPassesPage{Passes: []checks.UnitPass{}}
	for _, k := range q.Keys {
		if p, ok := got[k]; ok {
			page.Passes = append(page.Passes, p)
			delete(got, k)
		}
	}
	server.WriteJSON(w, http.StatusOK, page)
}

func (ur *UnitPassRoutes) add(w http.ResponseWriter, r *http.Request) {
	c := callerOf(r)
	if !c.Loopback && !c.IsDaemon() {
		server.WriteError(w, http.StatusForbidden, "Only a daemon can write unit passes.")
		return
	}
	var page checks.UnitPassesPage
	if !server.Decode(w, r, 4<<20, "", &page) {
		return
	}
	for _, p := range page.Passes {
		if p.Key == "" || p.Machine == "" {
			server.WriteError(w, http.StatusBadRequest, "Each pass needs a key and a machine.")
			return
		}
	}
	if err := ur.l.AddUnitPasses(r.Context(), page.Passes); err != nil {
		server.Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
