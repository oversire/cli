package vendors

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/oversire/cli/internal/core/store"
)

// The documents in core.db. The accounts and the sign-in are one document each, with the id of the old file.
const (
	accountsKind, accountsID = "vendors.accounts", "vendor-accounts"
	cloudKind, cloudID       = "vendors.cloud", "cloud"
	cursorsKind              = "vendors.cursors" // one document for each feed
)

// MoveState makes the table of the hints, and copies the old files of the data folder into core.db, one time for
// each file.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	if err := db.Migrate(ctx, "hints", []store.Step{{Name: "tables", SQL: HintsSchema}}); err != nil {
		return err
	}
	if err := db.Docs(accountsKind).Copy(ctx, data, accountsID+".json", nil); err != nil {
		return err
	}
	if err := db.Docs(cloudKind).Copy(ctx, data, cloudID+".json", nil); err != nil {
		return err
	}
	cursors := db.Docs(cursorsKind)
	err := db.CopyOnce(ctx, data, "poll-cursors.json", func(tx *store.Tx, body []byte) error {
		var book map[string]Cursor
		if json.Unmarshal(body, &book) != nil {
			return nil // a bad file is an empty book
		}
		for key, cur := range book {
			if err := cursors.PutTx(tx, key, cur); err != nil {
				return err
			}
		}
		return nil
	})
	// A cursor file that does not read is an empty book too. It does not stop the start.
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		return nil
	}
	return err
}
