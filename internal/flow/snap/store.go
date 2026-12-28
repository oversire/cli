package snap

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/oversire/cli/internal/core/store"
)

// basketsKind is the documents in core.db: one for each basket, with the id of its folder.
const basketsKind = "flow.snaps"

// MoveState copies each <data>/snaps/<id>/basket.json into core.db, one time. The pictures stay files. A file that
// does not read is not copied: it was no basket before, and the start must go on.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	dirs, err := os.ReadDir(filepath.Join(data, "snaps"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.WarnContext(ctx, "snap load", "err", err)
	}
	docs := db.Docs(basketsKind)
	for _, d := range dirs {
		id := d.Name()
		if d.Type().IsRegular() || !nameRx.MatchString(id) {
			continue
		}
		err := docs.Copy(ctx, data, "snaps/"+id+"/basket.json", func(string) string { return id })
		if _, unread := errors.AsType[*fs.PathError](err); unread {
			slog.WarnContext(ctx, "snap load", "err", err)
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (b *Book) get(id string) (record, error) {
	var r record
	if !nameRx.MatchString(id) {
		return r, errNoBasket
	}
	// A basket with no folder is gone.
	if _, err := os.Stat(b.path(id)); errors.Is(err, fs.ErrNotExist) {
		return r, errNoBasket
	}
	found, err := b.docs.Get(context.Background(), id, &r)
	if err == nil && !found {
		err = errNoBasket
	}
	return r, err
}

// save writes the record. It has no context of a caller: the write must end also when a request stops.
func (b *Book) save(r *record) error {
	r.Revision++
	defer b.changed()
	return b.docs.Put(context.Background(), r.ID, r)
}

// drop removes a basket: the record first, then the pictures.
func (b *Book) drop(id string) error {
	if err := b.docs.Delete(context.Background(), id); err != nil {
		return err
	}
	return os.RemoveAll(b.path(id))
}
