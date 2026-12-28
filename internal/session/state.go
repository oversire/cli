package session

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"

	"github.com/oversire/cli/internal/core/store"
)

// The documents of core.db.
const (
	sessionKind = "session.sessions" // one for each session of the book
	accountKind = "session.accounts" // one for each explicit account record, by harness session
)

// MoveState copies <data>/sessions.json and <data>/session-accounts.json into core.db, one time.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	sessions, accounts := db.Docs(sessionKind), db.Docs(accountKind)
	// A file that does not read is an empty state. It does not stop the start.
	read := func(err error) error {
		if _, unread := errors.AsType[*fs.PathError](err); unread {
			return nil
		}
		return err
	}
	return errors.Join(
		read(db.CopyOnce(ctx, data, "sessions.json", func(tx *store.Tx, body []byte) error {
			var page DaemonSessionsPage
			if err := json.Unmarshal(body, &page); err != nil {
				slog.WarnContext(ctx, "sessions file", "err", err)
				return nil // a damaged file has no session
			}
			for _, s := range page.Sessions {
				if s.ID == "" {
					continue
				}
				if err := sessions.PutTx(tx, s.ID, s); err != nil {
					return err
				}
			}
			return nil
		})),
		read(db.CopyOnce(ctx, data, "session-accounts.json", func(tx *store.Tx, body []byte) error {
			var file struct {
				Records []SessionAccount `json:"records"`
			}
			if err := json.Unmarshal(body, &file); err != nil {
				slog.WarnContext(ctx, "session accounts file", "err", err)
				return nil // a damaged file has no record
			}
			for _, r := range file.Records {
				if r.Session == "" {
					continue
				}
				if err := accounts.PutTx(tx, r.Session, r); err != nil {
					return err
				}
			}
			return nil
		})))
}
