// Package binding makes the worktree bindings and keeps those of the home store in memory (OVERSIRE-587, 1264).
// The review engine and the runbooks read them to find the group of an item.
package binding

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
)

// pushedKind is the documents of the pushed bindings in core.db: one for each binding. The id is the item key.
const pushedKind = "code.bindings"

// MoveState copies <data>/worktree-bindings.json into core.db, one time.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	docs := db.Docs(pushedKind)
	err := db.CopyOnce(ctx, data, "worktree-bindings.json", func(tx *store.Tx, body []byte) error {
		var page WorktreeBindingsPage
		if err := json.Unmarshal(body, &page); err != nil {
			slog.WarnContext(ctx, "worktree bindings file", "err", err)
			return nil // a bad file has no binding
		}
		for _, b := range page.Bindings {
			if err := docs.PutTx(tx, strings.ToUpper(b.Key), b); err != nil {
				return err
			}
		}
		return nil
	})
	// A file that does not read has no binding too. It does not stop the start.
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		return nil
	}
	return err
}

// Records reads all records of one collection (fleet.Records).
type Records interface {
	Records(collection string) (map[string]json.RawMessage, error)
}

// Index holds the bindings by key. machine is the machine of this daemon.
// byKey comes from the home store. pushed comes from PUT /v1/worktree-bindings: the home sends it to each member.
// A binding of the home store wins.
type Index struct {
	log     *slog.Logger
	machine string

	saveMu sync.Mutex        // one save at a time; apart from mu, so a reader does not wait for the disk
	db     *store.DB         // keeps pushed; nil keeps it in memory
	saved  map[string]string // the documents of db: id → body

	mu     sync.RWMutex
	byKey  map[string]WorktreeBinding
	pushed map[string]WorktreeBinding
	sorted []WorktreeBinding         // both by key, nil after a change
	places map[place]WorktreeBinding // the own-mode bindings of sorted
}

// place is the folder of a binding on a machine in lower case. The folder has slashes on each system.
type place struct{ machine, dir string }

func NewIndex(machine string, log *slog.Logger) *Index {
	if log == nil {
		log = slog.Default()
	}
	return &Index{log: log, machine: machine, byKey: map[string]WorktreeBinding{}, pushed: map[string]WorktreeBinding{}}
}

// Keep loads the pushed bindings from db, and writes their changes there on each PUT. Call it before the first use.
func (x *Index) Keep(ctx context.Context, db *store.DB) {
	docs, err := db.Docs(pushedKind).All(ctx)
	if err != nil {
		x.log.WarnContext(ctx, "worktree bindings", "err", err)
	}
	pushed, saved := map[string]WorktreeBinding{}, map[string]string{}
	for _, d := range docs {
		saved[d.ID] = string(d.Body)
		if b, ok := x.decode(d.ID, d.Body); ok {
			pushed[b.Key] = b
		}
	}
	x.db, x.saved = db, saved
	x.mu.Lock()
	x.pushed, x.sorted = pushed, nil
	x.mu.Unlock()
}

// Put replaces the pushed bindings.
func (x *Index) Put(ctx context.Context, bs []WorktreeBinding) error {
	next := x.valid(bs)
	x.saveMu.Lock()
	defer x.saveMu.Unlock()
	x.mu.Lock()
	x.pushed, x.sorted = next, nil
	x.mu.Unlock()
	if x.db == nil {
		return nil
	}
	return x.save(ctx, next)
}

// save writes only the documents that next changes, also when the caller stops. The caller holds saveMu.
func (x *Index) save(ctx context.Context, next map[string]WorktreeBinding) error {
	bodies := make(map[string]string, len(next))
	var changed, gone []string
	for key, b := range next {
		body, err := json.Marshal(b)
		if err != nil {
			return err
		}
		bodies[key] = string(body)
		if x.saved[key] != bodies[key] {
			changed = append(changed, key)
		}
	}
	for id := range x.saved {
		if _, ok := bodies[id]; !ok {
			gone = append(gone, id)
		}
	}
	if len(changed)+len(gone) == 0 {
		return nil
	}
	docs := x.db.Docs(pushedKind)
	err := x.db.Tx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		for _, key := range changed {
			if err := docs.PutTx(tx, key, json.RawMessage(bodies[key])); err != nil {
				return err
			}
		}
		for _, id := range gone {
			if err := docs.DeleteTx(tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		x.saved = bodies
	}
	return err
}

func (x *Index) valid(bs []WorktreeBinding) map[string]WorktreeBinding {
	out := map[string]WorktreeBinding{}
	for _, b := range bs {
		raw, _ := json.Marshal(b)
		if d, ok := x.decode(b.Key, raw); ok {
			out[d.Key] = d
		}
	}
	return out
}

// Load replaces the index with the records of r.
func (x *Index) Load(r Records) error {
	recs, err := r.Records(CollectionWorktreeBindings)
	if err != nil {
		return err
	}
	next := map[string]WorktreeBinding{}
	for id, raw := range recs {
		if b, ok := x.decode(id, raw); ok {
			next[b.Key] = b
		}
	}
	x.mu.Lock()
	x.byKey, x.sorted = next, nil
	x.mu.Unlock()
	return nil
}

// Apply takes the accepted ops of the store. It skips the other collections.
func (x *Index) Apply(accepted []fleet.StoreOp) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, op := range accepted {
		if op.Collection != CollectionWorktreeBindings {
			continue
		}
		x.sorted = nil
		key := strings.ToUpper(op.ID)
		if op.Op == fleet.StoreDelete {
			delete(x.byKey, key)
			continue
		}
		if b, ok := x.decode(op.ID, op.Record); ok {
			x.byKey[b.Key] = b
		} else {
			delete(x.byKey, key)
		}
	}
}

func (x *Index) decode(id string, raw json.RawMessage) (WorktreeBinding, bool) {
	var b WorktreeBinding
	if err := json.Unmarshal(raw, &b); err != nil || !b.Valid() {
		x.log.Warn("worktree binding skipped", "id", id, "err", err)
		return b, false
	}
	b.Key, b.Parent = strings.ToUpper(b.Key), strings.ToUpper(b.Parent)
	return b, true
}

// Get gives the binding of key, on any machine.
func (x *Index) Get(key string) (WorktreeBinding, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	key = strings.ToUpper(key)
	if b, ok := x.byKey[key]; ok {
		return b, true
	}
	b, ok := x.pushed[key]
	return b, ok
}

// Children gives the bindings whose parent is parent, on all machines, sorted by key.
func (x *Index) Children(parent string) []WorktreeBinding {
	return x.filter(func(b WorktreeBinding) bool { return b.Parent != "" && b.Parent == strings.ToUpper(parent) })
}

// Mine gives the bindings of this machine, sorted by key.
func (x *Index) Mine() []WorktreeBinding { return x.filter(x.mine) }

// All gives all bindings, sorted by key.
func (x *Index) All() []WorktreeBinding {
	return x.filter(func(WorktreeBinding) bool { return true })
}

// Page is the page of all bindings, for the sender of the home.
func (x *Index) Page() any { return WorktreeBindingsPage{Bindings: x.All()} }

// At is On for this machine.
func (x *Index) At(dir string) (WorktreeBinding, bool) { return x.On(x.machine, dir) }

// On gives the own-mode binding of the machine whose folder is dir or holds it. The longest folder wins.
func (x *Index) On(machine, dir string) (WorktreeBinding, bool) {
	_, places := x.list()
	at := place{strings.ToLower(machine), filepath.ToSlash(filepath.Clean(dir))}
	for {
		if b, ok := places[at]; ok {
			return b, true
		}
		i := strings.LastIndexByte(at.dir, '/')
		if i <= 0 {
			return WorktreeBinding{}, false
		}
		at.dir = at.dir[:i]
	}
}

// GroupPath gives the group of the binding of key on this machine, or "" when there is none.
func (x *Index) GroupPath(key string) string {
	if b, ok := x.Get(key); ok && x.mine(b) {
		return b.Group
	}
	return ""
}

func (x *Index) mine(b WorktreeBinding) bool { return strings.EqualFold(b.Machine, x.machine) }

func (x *Index) filter(keep func(WorktreeBinding) bool) []WorktreeBinding {
	out := []WorktreeBinding{}
	all, _ := x.list()
	for _, b := range all {
		if keep(b) {
			out = append(out, b)
		}
	}
	return out
}

// list gives the kept list and its places. A change makes new ones, so a reader needs no lock.
func (x *Index) list() ([]WorktreeBinding, map[place]WorktreeBinding) {
	x.mu.RLock()
	kept, places := x.sorted, x.places
	x.mu.RUnlock()
	if kept != nil {
		return kept, places
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.sorted == nil {
		all := maps.Clone(x.pushed)
		maps.Copy(all, x.byKey)
		x.sorted, x.places = sortByKey(slices.AppendSeq([]WorktreeBinding{}, maps.Values(all))), map[place]WorktreeBinding{}
		for _, b := range x.sorted {
			at := place{strings.ToLower(b.Machine), filepath.ToSlash(b.Dir())}
			if _, ok := x.places[at]; !ok && b.Mode != WorktreeParent {
				x.places[at] = b
			}
		}
	}
	return x.sorted, x.places
}

func sortByKey(bs []WorktreeBinding) []WorktreeBinding {
	slices.SortFunc(bs, func(a, b WorktreeBinding) int { return strings.Compare(a.Key, b.Key) })
	return bs
}
