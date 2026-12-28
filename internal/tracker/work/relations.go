package work

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	relationsAge   = 24 * time.Hour
	relationsFirst = 20               // the keys that Load reads at once
	relationsWait  = 20 * time.Second // Load waits this long for them
	relationsRetry = 10 * time.Minute // Run does not read a failed key again before this
	relationsRead  = time.Minute      // the most time of one read
	relationsKind  = "tracker.relations"
)

type relationRecord struct {
	Relations     []source.ItemRelation `json:"relations"`
	At            time.Time             `json:"at"`
	ItemUpdatedAt time.Time             `json:"itemUpdatedAt"`
	// Item is set when the tracker lists the relations of a project. Its relations with items of other accounts show
	// on those items too.
	Item *session.ItemRef `json:"item,omitempty"`
}

func (r relationRecord) stale(i source.Item, now time.Time) bool {
	return now.Sub(r.At) > relationsAge || i.UpdatedAt.After(r.ItemUpdatedAt)
}

// same ignores At. The age rule is for the items that are read one by one, and each of those reads writes its
// record. A project with a list of relations is listed again after each start.
func (r relationRecord) same(o relationRecord) bool {
	return slices.Equal(r.Relations, o.Relations) && r.ItemUpdatedAt.Equal(o.ItemUpdatedAt) &&
		(r.Item == nil) == (o.Item == nil) && (r.Item == nil || *r.Item == *o.Item)
}

// Relations keeps which item waits for which. Most trackers need one call for each item, so db keeps one document
// for each record. The documents are a cache: a lost one only costs a new read.
type Relations struct {
	b    *Board
	db   *corestore.DB
	wake chan struct{}
	disk sync.Mutex // one flush at a time, so that the last state of a record wins

	mu      sync.Mutex
	records map[string]relationRecord // by upper-case key
	failed  map[string]failedRead     // the last failed read of each key
	reading map[string]chan struct{}  // closed at the end of the read
	queue   []string                  // the keys that Run reads
	listed  map[string]time.Time      // by store key, the read of the project whose relations the tracker listed
	dirty   map[string]bool           // the keys whose document is old
}

// NewRelations loads the records of db.
func NewRelations(b *Board, db *corestore.DB) *Relations {
	r := &Relations{b: b, db: db, wake: make(chan struct{}, 1), records: map[string]relationRecord{},
		failed: map[string]failedRead{}, reading: map[string]chan struct{}{}, listed: map[string]time.Time{},
		dirty: map[string]bool{}}
	b.rel = r
	docs, err := db.Docs(relationsKind).All(context.WithoutCancel(b.o.Base))
	if err != nil {
		b.o.Log.Warn("work: relations", "err", err) //nolint:sloglint // the start has no caller context
	}
	for _, d := range docs {
		var rec relationRecord
		if json.Unmarshal(d.Body, &rec) == nil {
			r.records[d.ID] = rec
		}
	}
	return r
}

// MoveState copies the records of the old <data>/relations.json to db, one time.
func MoveState(ctx context.Context, data string, db *corestore.DB) error {
	docs := db.Docs(relationsKind)
	return db.CopyOnce(ctx, data, "relations.json", func(tx *corestore.Tx, body []byte) error {
		var old map[string]relationRecord
		if json.Unmarshal(body, &old) != nil {
			return nil // a damaged file has no record
		}
		for key, rec := range old {
			// A record that is there is from a read after a failed copy. It stays.
			var has json.RawMessage
			found, err := docs.Get(ctx, key, &has)
			if err == nil && !found {
				err = docs.PutTx(tx, key, rec)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// Of gives the relations of an item, with the writes that its tracker does not have. loaded is false when no read did
// end yet. An old record counts as loaded.
func (r *Relations) Of(key string) (list []source.ItemRelation, loaded bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key = strings.ToUpper(key)
	rec, ok := r.records[key]
	list = append(slices.Clone(rec.Relations), r.reversed()[key]...)
	for _, c := range r.waiting() {
		sides(c.Op, func(of string, rel source.ItemRelation, remove bool) {
			if of == key {
				list = related(list, rel, remove)
			}
		})
	}
	return list, ok
}

// waiting gives the writes of relations that a tracker does not have, oldest first.
func (r *Relations) waiting() []change {
	return r.b.o.Outbox.changes(func(c *change) bool { return !c.Refused && c.Op.Relate != nil })
}

// sides calls edit for each side of each relation of a write: the item of the write, and the other item with the
// inverse kind. of is an upper-case key.
func sides(op source.Op, edit func(of string, rel source.ItemRelation, remove bool)) {
	for _, list := range []struct {
		relations []source.ItemRelation
		remove    bool
	}{{op.Relate.Add, false}, {op.Relate.Remove, true}} {
		for _, rel := range list.relations {
			edit(strings.ToUpper(op.Item.Key), rel, list.remove)
			edit(strings.ToUpper(rel.Item.Key), source.ItemRelation{Kind: rel.Kind.Inverse(), Item: op.Item}, list.remove)
		}
	}
}

// sameRelation tells that two relations of one item are the same.
func sameRelation(a, b source.ItemRelation) bool {
	return a.Kind == b.Kind && (a.Item.ID == b.Item.ID || a.Item.Key != "" && strings.EqualFold(a.Item.Key, b.Item.Key))
}

// related gives a new list with the relation added or removed.
func related(list []source.ItemRelation, rel source.ItemRelation, remove bool) []source.ItemRelation {
	out := slices.DeleteFunc(slices.Clone(list), func(x source.ItemRelation) bool { return sameRelation(x, rel) })
	if !remove {
		out = append(out, rel)
	}
	return out
}

// relationKeys gives the keys of the items of a write of relations.
func relationKeys(op source.Op) []string {
	keys := []string{op.Item.Key}
	sides(op, func(of string, _ source.ItemRelation, _ bool) { keys = append(keys, of) })
	return keys
}

// took puts a write that the tracker took late on the kept records. They are old then, so a new read comes.
func (r *Relations) took(op source.Op) {
	defer r.flush() // after the unlock
	r.mu.Lock()
	defer r.mu.Unlock()
	sides(op, func(of string, rel source.ItemRelation, remove bool) {
		if rec, ok := r.records[of]; ok {
			rec.Relations, rec.At = related(rec.Relations, rel, remove), time.Time{}
			r.records[of], r.dirty[of] = rec, true
		}
	})
}

// reversed gives the relations that a listed item has with an item of another account, seen from that item: its
// tracker does not know them. The caller holds the lock.
func (r *Relations) reversed() map[string][]source.ItemRelation {
	out := map[string][]source.ItemRelation{}
	for _, rec := range r.records {
		if rec.Item == nil {
			continue
		}
		for _, rel := range rec.Relations {
			if rel.Item.Project.Account != rec.Item.Project.Account {
				key := strings.ToUpper(rel.Item.Key)
				out[key] = append(out[key], source.ItemRelation{Kind: rel.Kind.Inverse(), Item: *rec.Item})
			}
		}
	}
	for _, list := range out {
		slices.SortFunc(list, func(a, b source.ItemRelation) int { return strings.Compare(a.Item.Key, b.Item.Key) })
	}
	return out
}

type failedRead struct {
	at  time.Time
	err error
}

// Failure gives the error of the last read of the key, or nil.
func (r *Relations) Failure(key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed[strings.ToUpper(key)].err
}

// all gives the relations of each loaded key.
func (r *Relations) all() map[string][]source.ItemRelation {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string][]source.ItemRelation, len(r.records))
	for k, rec := range r.records {
		out[k] = rec.Relations
	}
	for k, list := range r.reversed() {
		out[k] = append(slices.Clone(out[k]), list...)
	}
	for _, c := range r.waiting() {
		sides(c.Op, func(of string, rel source.ItemRelation, remove bool) { out[of] = related(out[of], rel, remove) })
	}
	return out
}

// list writes the records of all loaded items of a project with one call, when its tracker can list them. It gives
// false for a tracker that needs one call for each item. A project that did not change gets no call.
func (r *Relations) list(ctx context.Context, p source.ProjectSnapshot) bool {
	ref := p.Summary.Ref
	place := ref.StoreKey()
	r.mu.Lock()
	at, ok := r.listed[place]
	r.mu.Unlock()
	if ok && at.Equal(p.FetchedAt) {
		return true
	}
	t, err := r.b.Tracker(ctx, ref.Account)
	if err != nil {
		return false
	}
	lister, ok := t.(source.RelationLister)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, relationsRead)
	defer cancel()
	all, err := lister.ProjectRelations(ctx, ref)
	now := r.b.o.Now()
	defer r.flush() // after the unlock
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		for _, i := range p.Items {
			r.failed[strings.ToUpper(i.Key)] = failedRead{now, err}
		}
		r.b.o.Log.Debug("work: relations", "project", p.Summary.Identifier, "err", err) //nolint:sloglint // the line stays as it was
		return true
	}
	// An item that the board did not load also gets a record: its page shows its relations.
	items := map[string]source.Item{}
	for key := range all {
		items[strings.ToUpper(key)] = source.Item{Key: key}
	}
	for _, i := range p.Index {
		if key := strings.ToUpper(i.Key); items[key].Key != "" {
			items[key] = source.Item{ID: i.ID, Key: i.Key}
		}
	}
	for _, i := range p.Items {
		items[strings.ToUpper(i.Key)] = i
	}
	next := make(map[string]relationRecord, len(items))
	for key, i := range items {
		item := i.Ref(ref)
		delete(r.failed, key)
		next[key] = relationRecord{Relations: all[i.Key], At: now, ItemUpdatedAt: i.UpdatedAt, Item: &item}
	}
	r.replace(ref.ID, next)
	r.listed[place] = p.FetchedAt
	return true
}

// replace puts the listed records of a project in place of the old ones. The caller holds the lock.
func (r *Relations) replace(project string, next map[string]relationRecord) {
	for key, rec := range r.records {
		// An item that is gone takes its record with it.
		if _, ok := next[key]; !ok && rec.Item != nil && rec.Item.Project.ID == project {
			delete(r.records, key)
			r.dirty[key] = true
		}
	}
	for key, rec := range next {
		if old, ok := r.records[key]; !ok || !rec.same(old) {
			r.dirty[key] = true
		}
		r.records[key] = rec
	}
}

// Load reads the first keys with no record now and waits for them, at most 20 s. The other keys with no record or an
// old record go to the front of the queue of Run.
func (r *Relations) Load(ctx context.Context, keys []string) error {
	items, err := r.b.items()
	if err != nil {
		return err
	}
	listed := r.listProjects(ctx, keys, items)
	first := r.pick(keys, items, listed)
	select {
	case r.wake <- struct{}{}:
	default:
	}
	var wg sync.WaitGroup
	for _, k := range first {
		// A read that ends after the wait still fills the record.
		wg.Go(func() { r.read(vendors.WithUser(context.WithoutCancel(ctx)), k) })
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(relationsWait):
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// listProjects lists the relations of the projects of the keys, and of the built-in projects. It gives by store key
// the projects that need no read of each item.
func (r *Relations) listProjects(ctx context.Context, keys []string, items map[string]Item) map[string]bool {
	listed := map[string]bool{}
	list := func(p source.ProjectSnapshot) {
		if place := p.Summary.Ref.StoreKey(); !listed[place] {
			listed[place] = r.list(vendors.WithUser(ctx), p)
		}
	}
	for _, k := range keys {
		if i, known := items[strings.ToUpper(k)]; known {
			list(i.Project)
		}
	}
	// A linked item also shows the relations that built-in items have with it.
	for _, i := range items {
		if builtin(i.Project.Summary.Ref.Account) {
			list(i.Project)
		}
	}
	return listed
}

// pick gives the keys that Load reads now, and puts the other keys that need a read in front of the queue.
func (r *Relations) pick(keys []string, items map[string]Item, listed map[string]bool) []string {
	now := r.b.o.Now()
	var first, later []string
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	for _, k := range keys {
		k = strings.ToUpper(k)
		i, known := items[k]
		if !known || seen[k] || listed[i.Project.Summary.Ref.StoreKey()] {
			continue
		}
		seen[k] = true
		rec, ok := r.records[k]
		switch {
		case !ok && len(first) < relationsFirst:
			first = append(first, k)
		case !ok || rec.stale(i.Item, now):
			later = append(later, k)
		}
	}
	r.queue = append(later, slices.DeleteFunc(r.queue, func(k string) bool { return slices.Contains(later, k) })...)
	return first
}

// Progress counts the keys with a record, and those with no record whose last read failed.
func (r *Relations) Progress(keys []string) (loaded, total, failed int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	for _, k := range keys {
		k = strings.ToUpper(k)
		if seen[k] {
			continue
		}
		seen[k] = true
		total++
		if _, ok := r.records[k]; ok {
			loaded++
		} else if r.failed[k].err != nil {
			failed++
		}
	}
	return loaded, total, failed
}

// Forget drops the records of the keys, so that the next Load reads them again.
func (r *Relations) Forget(keys ...string) {
	defer r.flush() // after the unlock
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range keys {
		k = strings.ToUpper(k)
		if _, ok := r.records[k]; ok {
			delete(r.records, k)
			r.dirty[k] = true
		}
		delete(r.failed, k)
	}
	clear(r.listed)
}

// Run reads the queued keys, one at a time. At the start and after each change of the projects it queues the open
// items with no record or an old record. A daemon that is not home reads none.
func (r *Relations) Run(ctx context.Context) error {
	r.scan(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-r.b.changed:
			r.scan(ctx)
			continue
		default:
		}
		r.mu.Lock()
		key := ""
		if len(r.queue) > 0 {
			key, r.queue = r.queue[0], r.queue[1:]
		}
		r.mu.Unlock()
		if key != "" {
			read, cancel := context.WithTimeout(ctx, relationsRead)
			r.read(read, key)
			cancel()
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-r.b.changed:
			r.scan(ctx)
		case <-r.wake:
		}
	}
}

func (r *Relations) scan(ctx context.Context) {
	if r.b.o.Home != nil && !r.b.o.Home() {
		return
	}
	projects, err := r.b.Projects()
	if err != nil {
		r.b.o.Log.Warn("work: relations", "err", err) //nolint:sloglint // the line stays as it was
		return
	}
	projects = slices.DeleteFunc(projects, func(s Snap) bool { return r.list(ctx, s.ProjectSnapshot) })
	now := r.b.o.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	queued := map[string]bool{}
	for _, k := range r.queue {
		queued[k] = true
	}
	for _, s := range projects {
		below := s.OpenBelow()
		for _, i := range s.Items {
			k := strings.ToUpper(i.Key)
			rec, ok := r.records[k]
			if s.Finished(i, below) || queued[k] || (ok && !rec.stale(i, now)) || now.Sub(r.failed[k].at) < relationsRetry {
				continue
			}
			r.queue = append(r.queue, k)
		}
	}
}

// read reads the relations of one key. Two callers of one key share one read.
func (r *Relations) read(ctx context.Context, key string) {
	r.mu.Lock()
	if done, ok := r.reading[key]; ok {
		r.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	done := make(chan struct{})
	r.reading[key] = done
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, relationsRead)
	defer cancel()
	list, updated, err := r.fetch(ctx, key)
	defer r.flush() // after the unlock
	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(done)
	delete(r.reading, key)
	if err != nil {
		r.failed[key] = failedRead{r.b.o.Now(), err}
		r.b.o.Log.Debug("work: relations", "key", key, "err", err) //nolint:sloglint // the line stays as it was
		return
	}
	delete(r.failed, key)
	r.records[key] = relationRecord{Relations: list, At: r.b.o.Now(), ItemUpdatedAt: updated}
	r.dirty[key] = true
}

// fetch also gives the change time of the item at the start of the read.
func (r *Relations) fetch(ctx context.Context, key string) ([]source.ItemRelation, time.Time, error) {
	it, err := r.b.Item(key)
	if err != nil {
		return nil, time.Time{}, err
	}
	t, err := r.b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return nil, time.Time{}, err
	}
	rm, ok := t.(source.RelationManager)
	if !ok {
		return nil, it.Item.UpdatedAt, nil
	}
	list, err := rm.Relations(ctx, it.Ref())
	return slices.Clone(list), it.Item.UpdatedAt, err
}

// flush writes the documents of the dirty keys in one transaction. The caller does not hold mu, so that no reader
// waits for the disk. The keys of a failed write stay dirty.
func (r *Relations) flush() {
	r.disk.Lock()
	defer r.disk.Unlock()
	r.mu.Lock()
	changed := make(map[string]*relationRecord, len(r.dirty))
	for key := range r.dirty {
		changed[key] = nil
		if rec, ok := r.records[key]; ok {
			changed[key] = &rec
		}
	}
	clear(r.dirty)
	r.mu.Unlock()
	if len(changed) == 0 {
		return
	}
	docs := r.db.Docs(relationsKind)
	// The write does not end with the caller.
	err := r.db.Tx(context.WithoutCancel(r.b.o.Base), func(tx *corestore.Tx) (err error) {
		for key, rec := range changed {
			if rec == nil {
				err = docs.DeleteTx(tx, key)
			} else {
				err = docs.PutTx(tx, key, rec)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		for key := range changed {
			r.dirty[key] = true
		}
		r.b.o.Log.Warn("work: relations", "err", err) //nolint:sloglint // the write has no caller context
	}
}
