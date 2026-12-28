package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/core/store"
)

// memoryKind is the documents in core.db: one for each job. The id is the job name.
const memoryKind = "flow.jobs"

// Memory keeps what each job did, one document for each job.
type Memory struct {
	mu   sync.Mutex // for a document of two jobs
	db   *store.DB
	docs *store.Docs
}

// NewMemory keeps the memory in db.
func NewMemory(db *store.DB) *Memory { return &Memory{db: db, docs: db.Docs(memoryKind)} }

// MoveState copies each memory of <data>/automation into core.db, one time. A job must not start with an empty
// memory. Thus a file that does not read gives a document that does not decode, and its job stops. The next start
// tries the copy again.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	files, err := os.ReadDir(filepath.Join(data, "automation"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("automations: read the old memory: %w", err)
	}
	docs := db.Docs(memoryKind)
	for _, f := range files {
		job, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok {
			continue
		}
		set := func(tx *store.Tx, body []byte) error {
			_, err := docs.SetTx(tx, job, body)
			return err
		}
		err := db.CopyOnce(ctx, data, "automation/"+f.Name(), set)
		if unread, ok := errors.AsType[*fs.PathError](err); ok {
			slog.WarnContext(ctx, "automations: copy of a memory", "err", err)
			err = db.Tx(ctx, func(tx *store.Tx) error { return set(tx, []byte(unread.Error())) })
		}
		if err != nil {
			return err
		}
	}
	// No program reads adopted.json. Its mark alone lets it go to <data>/old.
	err = db.CopyOnce(ctx, data, "adopted.json", func(*store.Tx, []byte) error { return nil })
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		return nil
	}
	return err
}

// Load reads the memory of a job into v. With no memory, v stays. A memory that does not read is an error: the job
// must not start with an empty memory.
func (m *Memory) Load(name string, v any) error {
	if _, err := m.docs.Get(context.Background(), name, v); err != nil {
		return fmt.Errorf("The memory of the job %s does not read: %w", name, err) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// Save writes the memory of a job. A memory with no change makes no write.
func (m *Memory) Save(name string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return m.set(name, body)
}

// All gives the memory of each job, by job name, for the daemon of a new home.
func (m *Memory) All() (map[string]json.RawMessage, error) {
	docs, err := m.docs.All(context.Background())
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, d := range docs {
		if !json.Valid(d.Body) {
			return nil, fmt.Errorf("The memory of the job %s is not valid.", d.ID) //nolint:staticcheck // a person reads the text
		}
		out[d.ID] = d.Body
	}
	return out, nil
}

// Put writes the memory of a job as the old home sent it. A name with a path is refused.
func (m *Memory) Put(name string, data []byte) error {
	if name != filepath.Base(name) {
		return fmt.Errorf("automations: the old home sent the bad name %q", name)
	}
	return m.set(name, data)
}

// set has no context of a caller: a mark must be on the disk also when the job stops.
func (m *Memory) set(name string, body []byte) error {
	return m.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := m.docs.SetTx(tx, name, body)
		return err
	})
}
