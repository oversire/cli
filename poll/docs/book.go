package docs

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

	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	endedKeep    = 24 * time.Hour
	endedCap     = 20
	activityKeep = 14 * 24 * time.Hour
	// awayAfter is the age of the last read after which the changes are one line.
	awayAfter = 24 * time.Hour
)

// Config is what a Book needs. A nil Changed, Now or Log does nothing or is the default.
// Changed must be safe for concurrent calls.
type Config struct {
	Store   *mirror.Store
	Changed func() // the feed has new docs, or it is complete now
	Now     func() time.Time
	Log     *slog.Logger
}

// Book is the stored state of the poller in the mirror. It implements poll.Docs.
type Book struct {
	c Config

	mu     sync.Mutex
	polled map[string]ci.Poll
	kept   map[keptKey]kept
}

type keptKey struct {
	kind wire.MirrorKind
	id   string
}

// kept is a decoded read, with the generation of its kind.
type kept struct {
	gen int
	v   any
}

// keep gives the value of read until a doc of the kind changes. The callers share the value: do not write into it.
func keep[T any](b *Book, kind wire.MirrorKind, id string, read func() (T, error)) (T, error) {
	key, gen := keptKey{kind, id}, b.c.Store.Gen(kind)
	b.mu.Lock()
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
func keepDoc[T any](b *Book, kind wire.MirrorKind, id string) (T, bool) {
	v, err := keep(b, kind, id, func() (out T, err error) {
		if !b.Read(string(kind), id, &out) {
			err = errNoDoc
		}
		return out, err
	})
	return v, err == nil
}

var (
	_ poll.Docs = (*Book)(nil)
	_ ci.Docs   = (*Book)(nil)
)

func New(c Config) *Book {
	if c.Changed == nil {
		c.Changed = func() {}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	return &Book{c: c, polled: map[string]ci.Poll{}, kept: map[keptKey]kept{}}
}

// Read decodes the live doc kind/id into out.
func (b *Book) Read(kind, id string, out any) bool {
	d, ok := b.c.Store.Doc(wire.MirrorKind(kind), id)
	if !ok || d.Deleted {
		return false
	}
	if err := json.Unmarshal(d.Body, out); err != nil {
		b.c.Log.Warn("docs: bad body", "kind", kind, "id", id, "err", err)
		return false
	}
	return true
}

// Each calls f with the raw body of each live doc of a kind whose id starts with prefix. An error of f goes to the log.
func (b *Book) Each(kind, prefix string, f func(id string, body []byte) error) error {
	docs, err := b.c.Store.Docs(wire.MirrorKind(kind), prefix)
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

// each decodes the live docs of a kind whose id starts with prefix.
func each[T any](b *Book, kind wire.MirrorKind, prefix string, f func(id string, body T)) error {
	return b.Each(string(kind), prefix, func(id string, raw []byte) error {
		var body T
		err := json.Unmarshal(raw, &body)
		if err == nil {
			f(id, body)
		}
		return err
	})
}

// Project joins the project doc with its item docs.
func (b *Book) Project(p wire.ProjectRef) (poll.TrackerRead, bool) {
	s, ok := b.Snapshot(p.StoreKey())
	return s.TrackerRead, ok
}

// Snapshot gives the loaded project of a store key, with its items.
func (b *Book) Snapshot(key string) (ProjectSnapshot, bool) {
	var s ProjectSnapshot
	if !b.Read(string(wire.MirrorProject), key, &s) {
		return s, false
	}
	s.Items = []provider.Item{}
	if err := each(b, wire.MirrorItem, key+"/", func(_ string, i provider.Item) { s.Items = append(s.Items, i) }); err != nil {
		b.c.Log.Warn("docs: items", "project", key, "err", err)
		return s, false
	}
	return s, true
}

// ProjectRefs gives the refs of the loaded projects, sorted by identifier.
func (b *Book) ProjectRefs() ([]wire.ProjectRef, error) {
	refs, err := keep(b, wire.MirrorProject, "", func() ([]wire.ProjectRef, error) {
		var heads []provider.Project
		err := each(b, wire.MirrorProject, "", func(_ string, s ProjectSnapshot) { heads = append(heads, s.Summary) })
		slices.SortFunc(heads, func(x, y provider.Project) int {
			return cmp.Or(strings.Compare(x.Identifier, y.Identifier), strings.Compare(x.Ref.StoreKey(), y.Ref.StoreKey()))
		})
		out := make([]wire.ProjectRef, len(heads))
		for n, h := range heads {
			out[n] = h.Ref
		}
		return out, err
	})
	return slices.Clone(refs), err
}

// Activity gives the activity docs whose id starts with prefix and that are not older than since, newest first.
func (b *Book) Activity(prefix string, since time.Time) ([]provider.ActivityEntry, error) {
	all, err := keep(b, wire.MirrorActivity, prefix, func() (out []provider.ActivityEntry, err error) {
		err = each(b, wire.MirrorActivity, prefix, func(_ string, e provider.ActivityEntry) { out = append(out, e) })
		slices.SortStableFunc(out, func(x, y provider.ActivityEntry) int { return y.At.Compare(x.At) })
		return out, err
	})
	n := slices.IndexFunc(all, func(e provider.ActivityEntry) bool { return e.At.Before(since) })
	if n < 0 {
		n = len(all)
	}
	return slices.Clone(all[:n]), err
}

func (b *Book) Runs(repo string) ([]wire.CIRun, bool) {
	d, ok := keepDoc[wire.CIRunsDoc](b, wire.MirrorRuns, repo)
	return slices.Clone(d.Runs), ok
}

func (b *Book) Changes(repo string) ([]provider.ChangeRequest, bool) {
	d, ok := keepDoc[PRs](b, wire.MirrorPRs, repo)
	return slices.Clone(d.PRs), ok
}

// batch holds the docs of one write. The first error stays.
type batch struct {
	docs []wire.MirrorDoc
	err  error
}

func (w *batch) add(kind wire.MirrorKind, id string, body any) {
	d, err := Make(kind, id, body)
	if err != nil {
		w.err = errors.Join(w.err, err)
		return
	}
	w.docs = append(w.docs, d)
}

func (w *batch) drop(kind wire.MirrorKind, id string) {
	w.docs = append(w.docs, wire.MirrorDoc{Kind: kind, ID: id, V: version, At: time.Now().UTC(), Deleted: true})
}

// put writes docs in batches below the limits of the store. The cuts come from the end, so the last docs
// are in one batch when they fit.
func (b *Book) put(ctx context.Context, docs []wire.MirrorDoc) error {
	// One doc that is too large must not stop the others.
	docs = slices.DeleteFunc(docs, func(d wire.MirrorDoc) bool {
		if len(d.Body) <= mirror.MaxDocBytes {
			return false
		}
		b.c.Log.Warn("docs: a doc is too large", "kind", d.Kind, "id", d.ID, "bytes", len(d.Body))
		return true
	})
	cuts := []int{len(docs)}
	n, size := 0, 0
	for i := len(docs) - 1; i >= 0; i-- {
		if n == mirror.MaxDocs || size+len(docs[i].Body) > mirror.MaxBatchBytes {
			cuts, n, size = append(cuts, i+1), 0, 0
		}
		n, size = n+1, size+len(docs[i].Body)
	}
	slices.Reverse(cuts)
	from := 0
	for _, to := range cuts {
		if to == from {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := b.c.Store.PutDaemon(docs[from:to], false)
		if err != nil {
			return err
		}
		if res.Applied > 0 {
			b.c.Changed()
		}
		from = to
	}
	return nil
}

func (b *Book) write(ctx context.Context, w batch) error {
	if w.err != nil {
		return w.err
	}
	return b.put(ctx, w.docs)
}

// Write writes the docs of the CI keepers.
func (b *Book) Write(ctx context.Context, docs []ci.Doc) error {
	var w batch
	for _, d := range docs {
		if d.Body == nil {
			w.drop(wire.MirrorKind(d.Kind), d.ID)
		} else {
			w.add(wire.MirrorKind(d.Kind), d.ID, d.Body)
		}
	}
	return b.write(ctx, w)
}

// MarkReady says that the feed is complete. Clients keep a new feed aside until then.
func (b *Book) MarkReady() error {
	was := b.c.Store.Head().Ready
	_, err := b.c.Store.PutDaemon(nil, true)
	if err == nil && !was {
		b.c.Changed()
	}
	return err
}

// PutProject writes the item and the activity docs, then the tombstones and the project doc.
// It writes the project doc also with no change: FetchedAt is new.
func (b *Book) PutProject(ctx context.Context, r poll.TrackerRead, changes []poll.ItemDiff) error {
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
		w.add(wire.MirrorItem, key+"/"+i.ID, i)
	}
	items := slices.Clone(r.Items)
	for _, i := range old.Items {
		if !here[i.ID] {
			last.drop(wire.MirrorItem, key+"/"+i.ID)
			items = append(items, i)
		}
	}
	away := had && r.FetchedAt.Sub(old.FetchedAt) > awayAfter
	for _, e := range Activity(r.Summary, items, changes, r.FetchedAt, away) {
		w.add(wire.MirrorActivity, e.ID, e)
	}
	activity, err := b.c.Store.Docs(wire.MirrorActivity, key+"|")
	if err != nil {
		return err
	}
	now := b.c.Now()
	for _, d := range activity {
		// The id ends in the Unix seconds of the change.
		at, err := strconv.ParseInt(d.ID[strings.LastIndex(d.ID, "|")+1:], 10, 64)
		if err == nil && now.Sub(time.Unix(at, 0)) > activityKeep {
			last.drop(wire.MirrorActivity, d.ID)
		}
	}

	s := ProjectSnapshot{TrackerRead: r, Me: r.Me.Name, MeID: r.Me.ID}
	if s.Me == "" {
		s.Me, s.MeID = old.Me, old.MeID
	}
	s.Items, s.StatusOptions = []provider.Item{}, list(r.StatusOptions)
	s.Fields = []Field{{ID: "state", Name: "Status", Options: s.StatusOptions}}
	if r.HasPriority {
		options := slices.DeleteFunc(slices.Clone(provider.Priorities), func(o provider.StatusOption) bool { return o.ID == "none" })
		s.Fields = append(s.Fields, Field{ID: "priority", Name: "Priority", Options: options})
	}
	last.add(wire.MirrorProject, key, s)
	if err := errors.Join(w.err, last.err); err != nil {
		return err
	}
	return b.put(ctx, append(w.docs, last.docs...))
}

func (b *Book) PutRuns(ctx context.Context, repo string, runs []wire.CIRun) error {
	var w batch
	w.add(wire.MirrorRuns, repo, wire.CIRunsDoc{Runs: list(runs)})
	return b.write(ctx, w)
}

// PutSettings writes the settings doc of the daemon.
func (b *Book) PutSettings(ctx context.Context, body json.RawMessage) error {
	var w batch
	w.add(wire.MirrorSettings, homeID, body)
	return b.write(ctx, w)
}

// PutCatalog writes the catalog doc of the daemon.
func (b *Book) PutCatalog(ctx context.Context, body json.RawMessage) error {
	var w batch
	w.add(wire.MirrorCatalog, homeID, body)
	return b.write(ctx, w)
}

// PutChanges adds ended to the list of the doc and drops the entries older than 24 hours.
func (b *Book) PutChanges(ctx context.Context, repo string, open, ended []provider.ChangeRequest) error {
	var old PRs
	b.Read(string(wire.MirrorPRs), repo, &old)
	now := b.c.Now()
	seen := map[int]bool{}
	for _, c := range open {
		seen[c.Number] = true
	}
	var kept []provider.ChangeRequest
	for _, c := range append(slices.Clone(ended), old.Ended...) {
		// The last update of an ended pull request is its end.
		at, err := time.Parse(time.RFC3339, c.UpdatedAt)
		if seen[c.Number] || err != nil || now.Sub(at) > endedKeep {
			continue
		}
		seen[c.Number] = true
		kept = append(kept, c)
	}
	slices.SortStableFunc(kept, func(x, y provider.ChangeRequest) int { return strings.Compare(y.UpdatedAt, x.UpdatedAt) })
	var w batch
	w.add(wire.MirrorPRs, repo, PRs{PRs: list(open), Ended: kept[:min(len(kept), endedCap)]})
	return b.write(ctx, w)
}

// Polled keeps the time and the budget of a repo. The CI keepers make the ciState doc from them.
func (b *Book) Polled(repo string, at time.Time, budget *wire.CIBudget) {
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

// Keep drops the project, item, runs and prs docs of the projects and repos that left the plan.
// The caller gives a plan that it made from the settings and the catalog docs.
func (b *Book) Keep(ctx context.Context, p poll.Plan) error {
	projects, repos := map[string]bool{}, map[string]bool{}
	for _, pr := range p.Projects {
		projects[pr.Ref.StoreKey()] = true
	}
	for _, r := range p.Repos {
		repos[strings.ToLower(r.Path)] = true
	}
	var w batch
	for _, k := range []struct {
		kind wire.MirrorKind
		keep func(id string) bool
	}{
		{wire.MirrorItem, func(id string) bool { return projects[id[:max(0, strings.LastIndex(id, "/"))]] }},
		{wire.MirrorProject, func(id string) bool { return projects[id] }},
		{wire.MirrorRuns, func(id string) bool { return repos[strings.ToLower(id)] }},
		{wire.MirrorPRs, func(id string) bool { return repos[strings.ToLower(id)] }},
	} {
		docs, err := b.c.Store.Docs(k.kind, "")
		if err != nil {
			return err
		}
		for _, d := range docs {
			if !k.keep(d.ID) {
				w.drop(k.kind, d.ID)
			}
		}
	}
	return b.write(ctx, w)
}
