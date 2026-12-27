package vendors

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/oversire/cli/internal/core/store"
)

// Cursors keeps the cursor of each feed. The key is <provider>/<repo>, or <provider>/<account> for a tracker.
type Cursors struct {
	db   *store.DB
	docs *store.Docs
	mu   sync.Mutex
	m    map[string]Cursor
}

// OpenCursors reads the book of core.db. A cursor that does not read is not in the book.
func OpenCursors(ctx context.Context, db *store.DB) *Cursors {
	c := &Cursors{db: db, docs: db.Docs(cursorsKind), m: map[string]Cursor{}}
	list, _ := c.docs.All(ctx) // no book: each feed reads from the start
	for _, d := range list {
		var cur Cursor
		if json.Unmarshal(d.Body, &cur) == nil {
			c.m[d.ID] = cur
		}
	}
	return c
}

func (c *Cursors) Get(key string) Cursor {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[key]
}

func (c *Cursors) Set(ctx context.Context, key string, cur Cursor) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.m[key]; ok && old == cur {
		return nil
	}
	// The data of the read is written, so a stop must not lose the cursor.
	if err := c.docs.Put(context.WithoutCancel(ctx), key, cur); err != nil {
		return err
	}
	c.m[key] = cur
	return nil
}

// Keep drops the cursors of the feeds that are not in keys.
func (c *Cursors) Keep(keys []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var gone []string
	for k := range c.m {
		if !slices.Contains(keys, k) {
			gone = append(gone, k)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	err := c.db.Tx(context.Background(), func(tx *store.Tx) error {
		for _, k := range gone {
			if err := c.docs.DeleteTx(tx, k); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, k := range gone {
		delete(c.m, k)
	}
	return nil
}
