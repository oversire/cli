package conduct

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

// runsKind is the documents in core.db: one for each run. The id is the run.
const runsKind = "flow.conduct"

// Store keeps one document for each run.
type Store struct {
	db    *store.DB
	docs  *store.Docs
	files string // <data>/conduct-files: a folder for the spec, report and shot files of each run
}

func NewStore(db *store.DB, files string) *Store {
	return &Store{db: db, docs: db.Docs(runsKind), files: files}
}

// MoveState copies each run of <data>/conduct into core.db, one time. A file that does not read is not copied: the
// engine did not load it before, and the start must go on. The next start tries again.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	files, err := os.ReadDir(filepath.Join(data, "conduct"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.WarnContext(ctx, "conduct load", "err", err)
	}
	docs := db.Docs(runsKind)
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		err := docs.Copy(ctx, data, "conduct/"+f.Name(), nil)
		if _, unread := errors.AsType[*fs.PathError](err); unread {
			slog.WarnContext(ctx, "conduct load", "err", err)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// Save writes the run. A run with no change makes no write. It has no context of a caller: the change is in memory,
// so the write must end also when a request stops.
func (s *Store) Save(r ConductRun) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := s.docs.SetTx(tx, r.ID, body)
		return err
	})
}

// Load reads each run. A bad document is in the error, and the other runs load.
func (s *Store) Load() ([]ConductRun, error) {
	docs, err := s.docs.All(context.Background())
	if err != nil {
		return nil, err
	}
	var out []ConductRun
	var errs []error
	for _, d := range docs {
		var r ConductRun
		err := json.Unmarshal(d.Body, &r)
		if err == nil && r.ID == "" {
			err = errors.New("no run id")
		}
		if err != nil {
			errs = append(errs, errors.New(d.ID+": "+err.Error()))
			continue
		}
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}
