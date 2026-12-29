package poll

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
)

const (
	endedKeep    = 24 * time.Hour
	endedCap     = 20
	activityKeep = 14 * 24 * time.Hour
	// awayAfter is the age of the last read after which the changes are one line.
	awayAfter = 24 * time.Hour
	// batchDocs and batchBytes limit one transaction, so a large read does not hold the writer of the file.
	batchDocs  = 500
	batchBytes = 8 << 20
)

// The kinds of the documents. ci holds those that the CI index reads.
const (
	kindItem     = "tracker.item"
	kindProject  = "tracker.project"
	kindActivity = "tracker.activity"
	kindCatalog  = "code.catalog"
)

// ciKinds are the kinds of Unread, in the order of its first call. The later one wins: a jobs doc of attempt 2 also
// has the jobs of attempt 1, and the history knows the attempt of each job. The current runs are the newest.
func ciKinds() []string {
	return []string{ci.JobsKind, ci.HistoryKind, ci.ChecksKind, ci.PRsKind, ci.StateKind, ci.RunsKind}
}

// BookConfig is what a Book needs. A nil Changed, Now or Log does nothing or is the default.
// Changed must be safe for concurrent calls.
type BookConfig struct {
	DB *store.DB // telemetry.db: the poller can read all of it again
	// Changed tells that a write changed or dropped a doc, with the store keys of the projects of the docs.
	Changed func(projects []string)
	// Planned gives the plan now. A read of a project or a repo that is not in it writes no doc. nil: no check.
	Planned func() Plan
	Now     func() time.Time
	Log     *slog.Logger
}

// Book is the stored state of the poller. It implements Docs.
type Book struct {
	c BookConfig

	wmu sync.Mutex // one write at a time: the plan check and the order of unread go with the commit

	mu     sync.Mutex
	polled map[string]ci.Poll
	kept   map[keptKey]kept
	gens   map[string]int // the changes of the docs of a kind
	// unread holds the CI docs that changed after Unread, with the order of their last change. nil: no Unread yet.
	unread map[keptKey]int
	order  int
}

type keptKey struct{ kind, id string }

// kept is a decoded read, with the generation of its kind.
type kept struct {
	gen int
	v   any
}

// keep gives the value of read until a doc of the kind changes. The callers share the value: do not write into it.
func keep[T any](b *Book, kind, id string, read func() (T, error)) (T, error) {
	key := keptKey{kind, id}
	b.mu.Lock()
	gen := b.gens[kind] // before the read: a write during the read makes the value old
	k, ok := b.kept[key]
	b.mu.Unlock()
	if ok && k.gen == gen {
		return k.v.(T), nil
	}
	v, err := read()
	if err == nil {
		b.mu.Lock()
		b.kept[key] = kept{gen, v}
		b.mu.Unlock()
	}
	return v, err
}

var errNoDoc = errors.New("no doc")

// keepDoc is Read, kept.
func keepDoc[T any](b *Book, kind, id string) (T, bool) {
	v, err := keep(b, kind, id, func() (out T, err error) {
		if !b.Read(kind, id, &out) {
			err = errNoDoc
		}
		return out, err
	})
	return v, err == nil
}

var (
	_ Docs    = (*Book)(nil)
	_ ci.Docs = (*Book)(nil)
	_ ci.Feed = (*Book)(nil)
)

func NewBook(c BookConfig) *Book {
	if c.Changed == nil {
		c.Changed = func([]string) {}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	return &Book{c: c, polled: map[string]ci.Poll{}, kept: map[keptKey]kept{}, gens: map[string]int{}}
}

// Read decodes the doc kind/id into out.
func (b *Book) Read(kind, id string, out any) bool {
	found, err := b.c.DB.Docs(kind).Get(context.Background(), id, out)
	if err != nil {
		b.c.Log.Warn("docs: bad body", "kind", kind, "id", id, "err", err)
	}
	return found
}

// Each calls f with the raw body of each doc of a kind whose id starts with prefix. An error of f goes to the log.
func (b *Book) Each(kind, prefix string, f func(id string, body []byte) error) error {
	docs, err := b.c.DB.Docs(kind).Prefix(context.Background(), prefix)
	if err != nil {
		return err
	}
	for _, d := range docs {
		if err := f(d.ID, d.Body); err != nil {
			b.c.Log.Warn("docs: bad body", "kind", kind, "id", d.ID, "err", err)
		}
	}
	return nil
}

// each decodes the docs of a kind whose id starts with prefix.
func each[T any](b *Book, kind, prefix string, f func(id string, body T)) error {
	return b.Each(kind, prefix, func(id string, raw []byte) error {
		var body T
		err := json.Unmarshal(raw, &body)
		if err == nil {
			f(id, body)
		}
		return err
	})
}

// Project joins the project doc with its item docs.
func (b *Book) Project(p session.ProjectRef) (source.TrackerRead, bool) {
	s, ok := b.Snapshot(p.StoreKey())
	return s.TrackerRead, ok
}

// Snapshot gives the loaded project of a store key, with its items.
func (b *Book) Snapshot(key string) (source.ProjectSnapshot, bool) {
	var s source.ProjectSnapshot
	if !b.Read(kindProject, key, &s) {
		return s, false
	}
	s.Items = []source.Item{}
	if err := each(b, kindItem, key+"/", func(_ string, i source.Item) { s.Items = append(s.Items, i) }); err != nil {
		b.c.Log.Warn("docs: items", "project", key, "err", err)
		return s, false
	}
	return s, true
}

// ProjectRefs gives the refs of the loaded projects, sorted by identifier.
func (b *Book) ProjectRefs() ([]session.ProjectRef, error) {
	refs, err := keep(b, kindProject, "", func() ([]session.ProjectRef, error) {
		var heads []source.Project
		err := each(b, kindProject, "", func(_ string, s source.ProjectSnapshot) { heads = append(heads, s.Summary) })
		slices.SortFunc(heads, func(x, y source.Project) int {
			return cmp.Or(strings.Compare(x.Identifier, y.Identifier), strings.Compare(x.Ref.StoreKey(), y.Ref.StoreKey()))
		})
		out := make([]session.ProjectRef, len(heads))
		for n, h := range heads {
			out[n] = h.Ref
		}
		return out, err
	})
	return slices.Clone(refs), err
}

// Activity gives the activity docs whose id starts with prefix and that are not older than since, newest first.
func (b *Book) Activity(prefix string, since time.Time) ([]source.ActivityEntry, error) {
	all, err := keep(b, kindActivity, prefix, func() (out []source.ActivityEntry, err error) {
		err = each(b, kindActivity, prefix, func(_ string, e source.ActivityEntry) { out = append(out, e) })
		slices.SortStableFunc(out, func(x, y source.ActivityEntry) int { return y.At.Compare(x.At) })
		return out, err
	})
	n := slices.IndexFunc(all, func(e source.ActivityEntry) bool { return e.At.Before(since) })
	if n < 0 {
		n = len(all)
	}
	return slices.Clone(all[:n]), err
}

func (b *Book) Runs(repo string) ([]checks.CIRun, bool) {
	d, ok := keepDoc[checks.CIRunsDoc](b, ci.RunsKind, repo)
	return slices.Clone(d.Runs), ok
}

func (b *Book) Changes(repo string) ([]code.ChangeRequest, bool) {
	d, ok := keepDoc[PRs](b, ci.PRsKind, repo)
	return slices.Clone(d.PRs), ok
}

// EndedChanges gives the pull requests of repo that merged or closed lately: see PRs.Ended.
func (b *Book) EndedChanges(repo string) []code.ChangeRequest {
	d, _ := keepDoc[PRs](b, ci.PRsKind, repo)
	return slices.Clone(d.Ended)
}

// doc is one change of a write. A nil body drops the doc.
type doc struct {
	kind, id string
	body     json.RawMessage
}

// batch holds the docs of one write. The first error stays.
type batch struct {
	docs []doc
	err  error
}

func (w *batch) add(kind, id string, body any) {
	b, err := encode(body)
	if err != nil {
		w.err = errors.Join(w.err, err)
		return
	}
	w.docs = append(w.docs, doc{kind, id, b})
}

func (w *batch) drop(kind, id string) { w.docs = append(w.docs, doc{kind: kind, id: id}) }

// put writes docs in batches. The cuts come from the end, so the last docs are in one batch when they fit.
// planned tells if the plan has the source of the docs; nil: the write does not depend on the plan.
func (b *Book) put(ctx context.Context, docs []doc, planned func(Plan) bool) error {
	cuts := []int{len(docs)}
	n, size := 0, 0
	for i := len(docs) - 1; i >= 0; i-- {
		if n == batchDocs || size+len(docs[i].body) > batchBytes {
			cuts, n, size = append(cuts, i+1), 0, 0
		}
		n, size = n+1, size+len(docs[i].body)
	}
	slices.Reverse(cuts)
	from := 0
	for _, to := range cuts {
		if to == from {
			continue
		}
		changed, err := b.commit(ctx, docs[from:to], planned)
		if err != nil {
			return err
		}
		b.tell(changed)
		from = to
	}
	return nil
}

// commit writes one batch in one transaction. A doc with the same body does not change.
func (b *Book) commit(ctx context.Context, docs []doc, planned func(Plan) bool) ([]keptKey, error) {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	// Here, not before: Keep drops the docs of a source that left the plan, and they do not come back after it.
	if planned != nil && b.c.Planned != nil && !planned(b.c.Planned()) {
		return nil, nil
	}
	return b.apply(ctx, docs)
}

// tell calls Changed for the changed docs.
func (b *Book) tell(changed []keptKey) {
	if len(changed) == 0 {
		return
	}
	var projects []string
	for _, k := range changed {
		switch k.kind {
		case kindProject:
			projects = append(projects, k.id)
		case kindItem:
			projects = append(projects, projectOf(k.id))
		}
	}
	slices.Sort(projects)
	b.c.Changed(slices.Compact(projects))
}

// projectOf gives the store key of the project of an item doc.
func projectOf(itemID string) string { return itemID[:max(0, strings.LastIndex(itemID, "/"))] }

// apply is commit for a caller that holds wmu. It gives the docs that changed.
func (b *Book) apply(ctx context.Context, docs []doc) ([]keptKey, error) {
	var changed []keptKey
	err := b.c.DB.Tx(ctx, func(tx *store.Tx) error {
		for _, d := range docs {
			ok, err := b.c.DB.Docs(d.kind).SetTx(tx, d.id, d.body)
			if err != nil {
				return err
			}
			if ok {
				changed = append(changed, keptKey{d.kind, d.id})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, k := range changed {
		b.gens[k.kind]++
		if b.unread != nil && slices.Contains(ciKinds(), k.kind) {
			b.order++
			b.unread[k] = b.order
		}
	}
	return changed, nil
}

func (b *Book) write(ctx context.Context, w batch, planned func(Plan) bool) error {
	if w.err != nil {
		return w.err
	}
	return b.put(ctx, w.docs, planned)
}

// Unread gives all CI docs at the first call. Each later call gives the ones that changed or were dropped after the
// call before, in the order of their last change. One reader calls it (ci.Feed).
func (b *Book) Unread() (out []checks.FeedDoc, err error) {
	b.mu.Lock()
	changed := b.unread
	b.unread = map[keptKey]int{}
	b.mu.Unlock()
	defer func() {
		if err == nil {
			return
		}
		// The next call gives them again.
		b.mu.Lock()
		defer b.mu.Unlock()
		if changed == nil {
			b.unread = nil
			return
		}
		for k, n := range changed {
			if _, ok := b.unread[k]; !ok {
				b.unread[k] = n
			}
		}
	}()
	ctx := context.Background()
	if changed == nil {
		for _, kind := range ciKinds() {
			list, err := b.c.DB.Docs(kind).All(ctx)
			if err != nil {
				return nil, err
			}
			for _, d := range list {
				out = append(out, checks.FeedDoc{Kind: kind, ID: d.ID, Body: d.Body})
			}
		}
		return out, nil
	}
	for _, k := range slices.SortedFunc(maps.Keys(changed), func(x, y keptKey) int { return cmp.Compare(changed[x], changed[y]) }) {
		var body json.RawMessage // stays nil for a dropped doc
		if _, err := b.c.DB.Docs(k.kind).Get(ctx, k.id, &body); err != nil {
			return nil, err
		}
		out = append(out, checks.FeedDoc{Kind: k.kind, ID: k.id, Body: body})
	}
	return out, nil
}

// Write writes the docs of the CI keepers.
func (b *Book) Write(ctx context.Context, docs []ci.Doc) error {
	var w batch
	for _, d := range docs {
		if d.Body == nil {
			w.drop(d.Kind, d.ID)
		} else {
			w.add(d.Kind, d.ID, d.Body)
		}
	}
	return b.write(ctx, w, nil)
}

// PutProject writes the item and the activity docs, then the tombstones and the project doc.
// It writes the project doc also with no change: FetchedAt is new.
func (b *Book) PutProject(ctx context.Context, r source.TrackerRead, changes []source.ItemDiff) error {
	key := r.Summary.Ref.StoreKey()
	old, had := b.Snapshot(key)

	var w, last batch
	here := map[string]bool{}
	for _, i := range r.Items {
		here[i.ID] = true
		i.Assignees, i.Labels = list(i.Assignees), list(i.Labels)
		if i.Fields == nil {
			i.Fields = map[string]string{}
		}
		w.add(kindItem, key+"/"+i.ID, i)
	}
	items := slices.Clone(r.Items)
	for _, i := range old.Items {
		if !here[i.ID] {
			last.drop(kindItem, key+"/"+i.ID)
			items = append(items, i)
		}
	}
	away := had && r.FetchedAt.Sub(old.FetchedAt) > awayAfter
	for _, e := range Activity(r.Summary, items, changes, r.FetchedAt, away) {
		w.add(kindActivity, e.ID, e)
	}
	activity, err := b.c.DB.Docs(kindActivity).Prefix(ctx, key+"|")
	if err != nil {
		return err
	}
	now := b.c.Now()
	for _, d := range activity {
		// The id ends in the Unix seconds of the change.
		at, err := strconv.ParseInt(d.ID[strings.LastIndex(d.ID, "|")+1:], 10, 64)
		if err == nil && now.Sub(time.Unix(at, 0)) > activityKeep {
			last.drop(kindActivity, d.ID)
		}
	}

	s := source.ProjectSnapshot{TrackerRead: r, Me: r.Me.Name, MeID: r.Me.ID}
	if s.Me == "" {
		s.Me, s.MeID = old.Me, old.MeID
	}
	s.Items, s.StatusOptions = []source.Item{}, list(r.StatusOptions)
	s.Fields = []source.Field{{ID: "state", Name: "Status", Options: s.StatusOptions}}
	if r.HasPriority {
		options := slices.DeleteFunc(slices.Clone(source.Priorities), func(o source.StatusOption) bool { return o.ID == "none" })
		s.Fields = append(s.Fields, source.Field{ID: "priority", Name: "Priority", Options: options})
	}
	last.add(kindProject, key, s)
	if err := errors.Join(w.err, last.err); err != nil {
		return err
	}
	return b.put(ctx, append(w.docs, last.docs...), func(p Plan) bool { return hasProject(p, key) })
}

func (b *Book) PutRuns(ctx context.Context, repo string, runs []checks.CIRun) error {
	var w batch
	w.add(ci.RunsKind, repo, checks.CIRunsDoc{Runs: list(runs)})
	return b.write(ctx, w, func(p Plan) bool { return hasRepo(p, repo) })
}

// PutCatalog writes the catalog doc of the daemon.
func (b *Book) PutCatalog(ctx context.Context, body json.RawMessage) error {
	var w batch
	w.add(kindCatalog, homeID, body)
	return b.write(ctx, w, nil)
}

// PutChanges adds ended to the list of the doc and drops the entries older than 24 hours.
func (b *Book) PutChanges(ctx context.Context, repo string, open, ended []code.ChangeRequest) error {
	var old PRs
	b.Read(ci.PRsKind, repo, &old)
	now := b.c.Now()
	seen := map[int]bool{}
	for _, c := range open {
		seen[c.Number] = true
	}
	var kept []code.ChangeRequest
	for _, c := range append(slices.Clone(ended), old.Ended...) {
		// The last update of an ended pull request is its end.
		at, err := time.Parse(time.RFC3339, c.UpdatedAt)
		if seen[c.Number] || err != nil || now.Sub(at) > endedKeep {
			continue
		}
		seen[c.Number] = true
		kept = append(kept, c)
	}
	slices.SortStableFunc(kept, func(x, y code.ChangeRequest) int { return strings.Compare(y.UpdatedAt, x.UpdatedAt) })
	var w batch
	w.add(ci.PRsKind, repo, PRs{PRs: list(open), Ended: kept[:min(len(kept), endedCap)]})
	return b.write(ctx, w, func(p Plan) bool { return hasRepo(p, repo) })
}

// Polled keeps the time and the budget of a repo. The CI keepers make the checks.state doc from them.
func (b *Book) Polled(repo string, at time.Time, budget *checks.CIBudget) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.polled[repo] = ci.Poll{At: at, Budget: budget}
}

// Polls gives the last poll of each repo.
func (b *Book) Polls() map[string]ci.Poll {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.polled)
}

func hasProject(p Plan, key string) bool {
	return slices.ContainsFunc(p.Projects, func(x Project) bool { return x.Ref.StoreKey() == key })
}

func hasRepo(p Plan, repo string) bool {
	return slices.ContainsFunc(p.Repos, func(x Repo) bool { return strings.EqualFold(x.Path, repo) })
}

// drop drops the docs of a kind that gone picks, in one transaction. No write comes between the list and the drop.
func (b *Book) drop(ctx context.Context, kinds []string, gone func(kind, id string) bool) ([]keptKey, error) {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	var w batch
	for _, kind := range kinds {
		list, err := b.c.DB.Docs(kind).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, d := range list {
			if gone(kind, d.ID) {
				w.drop(kind, d.ID)
			}
		}
	}
	return b.apply(ctx, w.docs)
}

// Keep drops the project, item, runs and prs docs of the projects and repos that left the plan.
// The caller gives a plan that it made from the settings and the catalog doc.
func (b *Book) Keep(ctx context.Context, p Plan) error {
	changed, err := b.drop(ctx, []string{kindItem, kindProject, ci.RunsKind, ci.PRsKind}, func(kind, id string) bool {
		switch kind {
		case kindItem:
			return !hasProject(p, projectOf(id))
		case kindProject:
			return !hasProject(p, id)
		}
		return !hasRepo(p, id)
	})
	b.tell(changed)
	return err
}

// TakeHome drops all docs: a new home reads the vendors itself (fleet.HomeTaker).
func (b *Book) TakeHome(ctx context.Context, _, _ string) (int, bool, error) {
	kinds := append([]string{kindItem, kindProject, kindActivity, kindCatalog}, ciKinds()...)
	_, err := b.drop(ctx, kinds, func(string, string) bool { return true })
	return 0, false, err
}
