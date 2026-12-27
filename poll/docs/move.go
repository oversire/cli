package docs

import (
	"context"

	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/store"
)

// MoveState copies the docs of the old <data>/mirror.db to db, one time. The old file stays. Without this copy each
// read after the update would be a first read, with old events again.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	return db.ImportOnce(ctx, data, "mirror.db", func(tx *store.Tx) error {
		// An empty file has no table.
		var has bool
		err := tx.QueryRowContext(tx.Context(), "SELECT EXISTS (SELECT 1 FROM old.sqlite_master WHERE name = 'docs')").Scan(&has)
		if err != nil || !has {
			return err
		}
		// The settings doc has no reader and stays there.
		_, err = tx.ExecContext(tx.Context(), `
			WITH names (was, kind) AS (VALUES ('item', ?), ('project', ?), ('activity', ?), ('catalog', ?),
				('runs', ?), ('prs', ?), ('ciJobs', ?), ('ciChecks', ?), ('ciState', ?), ('ciHistory', ?))
			INSERT OR IGNORE INTO docs (kind, id, body)
			SELECT names.kind, o.id, o.body FROM old.docs o JOIN names ON names.was = o.kind WHERE o.deleted = 0`,
			kindItem, kindProject, kindActivity, kindCatalog,
			ci.KindRuns, ci.KindPRs, ci.KindJobs, ci.KindChecks, ci.KindState, ci.KindHistory)
		return err
	})
}
