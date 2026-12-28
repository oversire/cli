package pace

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"

	"github.com/oversire/cli/internal/core/store"
)

// The documents of the pace in core.db. pace/gate.json stays a file: the hook reads it with no daemon.
const (
	stateKind  = "flow.pace"
	bookID     = "book"
	registryID = "registry"
	settingsID = "settings"
)

// MoveState copies the old files of the pace into core.db, one time for each file: pace-state.json and
// pace/registry.json of the folder data, and pace.json of the folder config. A file that does not read is an empty
// state. It does not stop the start.
func MoveState(ctx context.Context, data, config string, db *store.DB) error {
	docs := db.Docs(stateKind)
	for _, old := range []struct{ folder, name, id string }{
		{data, "pace-state.json", bookID}, {data, "pace/registry.json", registryID}, {config, "pace.json", settingsID},
	} {
		err := docs.Copy(ctx, old.folder, old.name, func(string) string { return old.id })
		if _, unread := errors.AsType[*fs.PathError](err); unread {
			slog.WarnContext(ctx, "pace: cannot read the old file", "err", err)
		} else if err != nil {
			return err
		}
	}
	return nil
}
