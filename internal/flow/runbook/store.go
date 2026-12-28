package runbook

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/internal/core/store"
)

// runsKind is the documents in core.db: one for each run, with the run id.
const runsKind = "flow.runbooks"

// MoveState copies each <data>/runbooks/<run>.json into core.db, one time. A file that does not read is not copied:
// the daemon did not load it before, and the start must go on.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	files, err := os.ReadDir(filepath.Join(data, "runbooks"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.WarnContext(ctx, "runbook load", "err", err)
	}
	docs := db.Docs(runsKind)
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		err := docs.Copy(ctx, data, "runbooks/"+f.Name(), nil)
		if _, unread := errors.AsType[*fs.PathError](err); unread {
			slog.WarnContext(ctx, "runbook load", "err", err)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// load reads each run. A bad document is in the error, and the other runs load.
func (e *Engine) load() error {
	docs, err := e.docs.All(context.Background())
	errs := []error{err}
	for _, d := range docs {
		r := &RunbookRun{}
		err := json.Unmarshal(d.Body, r)
		if err == nil && r.ID == "" {
			err = errors.New("no run id")
		}
		if err != nil {
			errs = append(errs, errors.New(d.ID+": "+err.Error()))
			continue
		}
		e.runs[r.ID] = r
	}
	return errors.Join(errs...)
}
