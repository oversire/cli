package work

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// Vendors gives the adapter and the name of a vendor (vendors.Desk).
type Vendors interface {
	Provider(ctx context.Context, id vendors.AccountID) (vendors.Adapter, error)
	Name(vendor string) string
	// Emitted tells that the vendor writes the rows of the kind itself.
	Emitted(vendor, kind string) bool
}

// Docs gives the loaded projects and their activity (poll.Book).
type Docs interface {
	Snapshot(key string) (source.ProjectSnapshot, bool)
	ProjectRefs() ([]session.ProjectRef, error)
	Activity(prefix string, since time.Time) ([]source.ActivityEntry, error)
}

// Rows takes the event rows of the writes (session.Writer).
type Rows interface {
	Human() string // the name of the user
	Add(context.Context, event.Draft)
}

type noRows struct{}

func (noRows) Human() string                    { return "" }
func (noRows) Add(context.Context, event.Draft) {}

// Options are the parts of a Board. A nil Rows writes none. A nil Now or Log is the default.
type Options struct {
	Docs     Docs
	Vendors  Vendors
	Settings *settings.Book
	Store    *fleet.Records
	Refresh  func(context.Context, vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error)
	Rows     Rows
	Machine  func() string
	Home     func() bool // nil: this machine is home
	// Sessions gives the sessions that intake.list reads. Nil: none.
	Sessions func() []session.DaemonSession
	// Base is the context of a write that goes on when its caller leaves. Nil is the background context.
	Base context.Context //nolint:containedctx // the context of the process: each user of the board takes it from here
	Now  func() time.Time
	Log  *slog.Logger
	// Outbox keeps the changes that a linked tracker does not have. Nil: a write waits for its tracker.
	Outbox *Outbox
	// Notify tells the open pages to read again. Nil: none.
	Notify func()
	// StateChanges gives the time of the newest status change of each item. Nil: no done dates.
	StateChanges func(ctx context.Context, items []string) (map[string]time.Time, error)
}

// Options gives the parts of the board, with the defaults set.
func (b *Board) Options() Options { return b.o }

// Item is a loaded item with its project.
type Item struct {
	Project source.ProjectSnapshot
	Item    source.Item
}

func (i Item) Ref() session.ItemRef { return i.Item.Ref(i.Project.Summary.Ref) }

// Board finds a loaded project or item, and the service that owns it. All actions of the work use it.
type Board struct {
	o       Options
	changed chan struct{} // a signal for Relations.Run
	base    *Board        // set: this is the draft of a batch, see Board.draft
	rel     *Relations    // NewRelations sets it

	mu      sync.Mutex
	gen     int                               // the changes of all projects
	gens    map[string]int                    // the changes of one project, by store key
	cache   map[string]source.ProjectSnapshot // by store key, until the documents change
	numbers map[string]map[string]int         // intake numbers by store key, then by work item id: a number never changes
	unread  map[string][]unread               // by store key, the writes that the docs do not have yet
	loads   map[string]*load                  // by store key, the running reads of snapshot
	flights map[string]*flight                // by the once of Finish
	lists   map[string]any                    // the last labels and members that a linked tracker gave

	asking sync.Mutex // one read at a time of a linked item that a call asks for
}

func NewBoard(o Options) *Board {
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Log = cmp.Or(o.Log, slog.Default())
	if o.Rows == nil {
		o.Rows = noRows{}
	}
	if o.Base == nil {
		o.Base = context.Background()
	}
	return &Board{o: o, changed: make(chan struct{}, 1), cache: map[string]source.ProjectSnapshot{}, gens: map[string]int{}, numbers: map[string]map[string]int{},
		unread: map[string][]unread{}, loads: map[string]*load{}, flights: map[string]*flight{}, lists: map[string]any{}}
}

// Changed drops the cached projects of the store keys, or all with no key: there are new documents.
func (b *Board) Changed(keys ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(keys) == 0 {
		b.gen++
		clear(b.cache)
	}
	for _, key := range keys {
		b.gens[key]++
		delete(b.cache, key)
	}
	select {
	case b.changed <- struct{}{}:
	default:
	}
}

// load is a running read of a project. done closes when s and ok are set.
type load struct {
	gen  int
	done chan struct{}
	s    source.ProjectSnapshot
	ok   bool
}

// snapshot caches the docs of a project with the unread writes and the unsent changes: a read of 2,000 items takes more
// than 50 ms. The callers of one time share one read.
func (b *Board) snapshot(key string) (source.ProjectSnapshot, bool) {
	b.mu.Lock()
	if s, ok := b.cache[key]; ok {
		b.mu.Unlock()
		return s, true
	}
	if l := b.loads[key]; l != nil && l.gen == b.gen+b.gens[key] {
		b.mu.Unlock()
		<-l.done
		return l.s, l.ok
	}
	l := &load{gen: b.gen + b.gens[key], done: make(chan struct{})}
	b.loads[key] = l
	b.mu.Unlock()
	defer close(l.done)
	read := b.o.Docs.Snapshot
	if b.base != nil {
		read = b.base.snapshot
	}
	s, ok := read(key)
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok {
		s = b.withUnread(key, s)
		if b.base == nil { // the read of a draft has them already
			s = b.withUnsent(key, s)
		}
		if l.gen == b.gen+b.gens[key] {
			b.cache[key] = s
		}
	}
	if b.loads[key] == l {
		delete(b.loads, key)
	}
	l.s, l.ok = s, ok
	return s, ok
}

// limited gives ctx the wait of one command, for a read of a tracker that did not answer a write.
func (b *Board) limited(ctx context.Context, account vendors.AccountID) (context.Context, context.CancelFunc) {
	if b.o.Outbox.unanswered(account, b.o.Now()) {
		return context.WithTimeout(ctx, unsentWait)
	}
	return ctx, func() {}
}

// WithCategories adds the categories that the user set for the statuses of the project.
func WithCategories(s source.ProjectSnapshot, set settings.Settings) Snap {
	return Snap{ProjectSnapshot: s, categories: source.CategoriesOf(set.Project(s.Summary.Identifier).Categories)}
}

// Finished tells that the item is closed, and all its sub-items at all levels are closed.
func (b *Board) Finished(i Item) bool {
	s := WithCategories(i.Project, b.o.Settings.Now())
	return s.Finished(i.Item, s.OpenBelow())
}

// Named finds a status of the project of an item by id, by name or by category word.
func (b *Board) Named(i Item, word string) (source.StatusOption, bool) {
	return WithCategories(i.Project, b.o.Settings.Now()).named(word)
}

// Category gives the category of the status of an item, with the categories of the user.
func (b *Board) Category(i Item) source.StatusCategory {
	return WithCategories(i.Project, b.o.Settings.Now()).Group(i.Item.StatusOptionID)
}

// Vision gives the north star of a project from the project memory, or "".
func (b *Board) Vision(p session.ProjectRef) (string, error) {
	type entry struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	// The vision entry has a fixed id.
	v, ok, err := fleet.NewCollection[entry](b.o.Store, "memory", b.o.Machine).Get("vision-" + p.StoreKey())
	if err != nil || !ok || v.Kind != "vision" {
		return "", err
	}
	return v.Text, nil
}

// Areas gives the area tags of the items by their upper-case key.
func (b *Board) Areas() (map[string][]string, error) {
	type record struct {
		Item  session.ItemRef `json:"item"`
		Areas []string        `json:"areas"`
	}
	all, err := fleet.NewCollection[record](b.o.Store, "item-areas", b.o.Machine).All()
	out := map[string][]string{}
	for _, r := range all {
		out[strings.ToUpper(r.Item.Key)] = r.Areas
	}
	return out, err
}

// Projects gives the loaded projects by identifier.
func (b *Board) Projects() ([]Snap, error) {
	refs, err := b.o.Docs.ProjectRefs()
	if err != nil {
		return nil, err
	}
	set := b.o.Settings.Now()
	var out []Snap
	for _, r := range refs {
		if s, ok := b.snapshot(r.StoreKey()); ok {
			out = append(out, WithCategories(s, set))
		}
	}
	return out, nil
}

// Project finds a loaded project by identifier, name or store key, with no case.
func (b *Board) Project(name string) (Snap, error) {
	refs, err := b.o.Docs.ProjectRefs()
	if err != nil {
		return Snap{}, err
	}
	find := func(match func(source.ProjectSnapshot) bool, try func(session.ProjectRef) bool) (Snap, bool) {
		for _, r := range refs {
			if !try(r) {
				continue
			}
			if s, ok := b.snapshot(r.StoreKey()); ok && match(s) {
				return WithCategories(s, b.o.Settings.Now()), true
			}
		}
		return Snap{}, false
	}
	named := func(s source.ProjectSnapshot) bool {
		return strings.EqualFold(s.Summary.Identifier, name) || strings.EqualFold(s.Summary.Ref.StoreKey(), name)
	}
	// The key of the ref finds most names with no read of the other projects.
	if s, ok := find(named, func(r session.ProjectRef) bool { return strings.EqualFold(r.Key, name) }); ok {
		return s, nil
	}
	every := func(session.ProjectRef) bool { return true }
	if s, ok := find(named, every); ok {
		return s, nil
	}
	if s, ok := find(func(s source.ProjectSnapshot) bool { return strings.EqualFold(s.Summary.Title, name) }, every); ok {
		return s, nil
	}
	return Snap{}, app.NotAllowed("OverSire has no loaded project %s.", name)
}

// ProjectAt finds the project of a call: the named one, else the one whose workspace folder holds a dir.
func (b *Board) ProjectAt(project string, dirs []string) (source.ProjectSnapshot, error) {
	if project != "" {
		s, err := b.Project(project)
		return s.ProjectSnapshot, err
	}
	all, err := b.Projects()
	if err != nil {
		return source.ProjectSnapshot{}, err
	}
	list := make([]settings.Project, len(all))
	for i, s := range all {
		list[i] = s.Summary.Ref.SettingsProject(s.Summary.Identifier)
	}
	if p, ok := b.o.Settings.Now().Under(list, dirs); ok {
		return all[slices.Index(list, p)].ProjectSnapshot, nil
	}
	return source.ProjectSnapshot{}, app.NotAllowed("Give --project. No project has this folder as your workspace.")
}

// items gives the loaded items of all projects by upper-case key.
func (b *Board) items() (map[string]Item, error) {
	projects, err := b.Projects()
	if err != nil {
		return nil, err
	}
	out := map[string]Item{}
	for _, s := range projects {
		for _, i := range s.Items {
			out[strings.ToUpper(i.Key)] = Item{Project: s.ProjectSnapshot, Item: i}
		}
	}
	return out, nil
}

// Item finds an item by its key: a loaded one, else one of the built-in tracker, which comes from the ticket store.
// The parent, the siblings and the sub-items of a built-in item come with it. It makes no call to a vendor.
func (b *Board) Item(key string) (Item, error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if key == "" {
		return Item{}, app.NotAllowed("Give the key of an item, for example OVERSIRE-12.")
	}
	refs, err := b.o.Docs.ProjectRefs()
	if err != nil {
		return Item{}, err
	}
	// The project of the key goes first.
	prefix, _, _ := strings.Cut(key, "-")
	other := func(r session.ProjectRef) int {
		if strings.EqualFold(r.Key, prefix) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(refs, func(x, y session.ProjectRef) int { return cmp.Compare(other(x), other(y)) })
	for _, r := range refs {
		s, ok := b.snapshot(r.StoreKey())
		if !ok {
			continue
		}
		if n := slices.IndexFunc(s.Items, func(i source.Item) bool { return strings.EqualFold(i.Key, key) }); n >= 0 {
			return b.withFamily(s, s.Items[n]), nil
		}
	}
	if slices.ContainsFunc(refs, func(r session.ProjectRef) bool { return builtin(r.Account) }) {
		if it, ok := b.stored(key); ok {
			return it, nil
		}
	}
	return Item{}, app.NotAllowed("OverSire has no loaded item %s.", key)
}

// ticketStore is the built-in adapter, with the read that only it has.
type ticketStore interface {
	source.ItemKeyResolver
	// ItemsByID gives the items that are not deleted and not in triage, in one read.
	ItemsByID(ctx context.Context, ids []string) ([]source.Item, error)
}

func (b *Board) ticketStore() (ticketStore, error) {
	if b.base != nil { // the adapter of a draft only records writes
		b = b.base
	}
	return Adapter[ticketStore](b.o.Base, b, vendors.AccountID{Provider: vendors.BuiltinID, ID: vendors.BuiltinAccount})
}

// stored finds a built-in item that the board did not load: an old closed one, an archived one, or one by an old key.
func (b *Board) stored(key string) (Item, bool) {
	t, err := b.ticketStore()
	var ref session.ItemRef
	if err == nil {
		ref, err = t.ItemByKey(b.o.Base, key)
	}
	if err != nil {
		if !errors.Is(err, vendors.ErrNotFound) {
			b.o.Log.Warn("work: no read of an item", "item", key, "err", err)
		}
		return Item{}, false
	}
	s, ok := b.snapshot(ref.Project.StoreKey())
	if !ok {
		return Item{}, false
	}
	s = b.filled(s, []string{ref.ID})
	item, ok := Snap{ProjectSnapshot: s}.item(ref.ID)
	if !ok {
		return Item{}, false
	}
	return b.withFamily(s, item), true
}

// withFamily gives the item with its project, which has the parent, the siblings and the sub-items of a built-in item.
func (b *Board) withFamily(s source.ProjectSnapshot, item source.Item) Item {
	ids := []string{item.ParentID}
	if builtin(s.Summary.Ref.Account) {
		for _, i := range s.Index {
			if i.ParentID == item.ID || item.ParentID != "" && i.ParentID == item.ParentID {
				ids = append(ids, i.ID)
			}
		}
	}
	return Item{Project: b.filled(s, ids), Item: item}
}

// filled adds to a built-in project the items of the ids that it did not load, in one read of the ticket store. A
// linked project stays as it is: each item would cost a call.
func (b *Board) filled(s source.ProjectSnapshot, ids []string) source.ProjectSnapshot {
	if !builtin(s.Summary.Ref.Account) {
		return s
	}
	have := map[string]bool{"": true}
	for _, i := range s.Items {
		have[i.ID] = true
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return have[id] })
	if len(ids) == 0 {
		return s
	}
	t, err := b.ticketStore()
	var items []source.Item
	if err == nil {
		items, err = t.ItemsByID(b.o.Base, ids)
	}
	if err != nil {
		b.o.Log.Warn("work: no read of items", "project", s.Summary.Identifier, "err", err)
		return s
	}
	s.Items = append(slices.Clip(s.Items), items...)
	if b.base != nil { // a later write of the batch changes them in the draft
		b.mu.Lock()
		defer b.mu.Unlock()
		b.cache[s.Summary.Ref.StoreKey()] = s
	}
	return s
}

// Ask is Item for a call of a person or an agent with one key: it also reads an item of a linked tracker that is not
// loaded, and keeps it in view until the next read of its project.
func (b *Board) Ask(ctx context.Context, key string) (Item, error) {
	it, missed := b.Item(key)
	if missed == nil || b.base != nil || !app.Refused(missed) {
		return it, missed
	}
	found, ok, err := b.find(ctx, key)
	if err != nil {
		return Item{}, err
	}
	if ok {
		if it, err := b.Item(found.Item.Key); err == nil {
			return it, nil
		}
	}
	return Item{}, missed
}

// find is ask for a call that needs only the ref. With ok false the tracker has no item of the key, and it holds only
// the project and the key.
func (b *Board) find(ctx context.Context, key string) (it Item, ok bool, err error) {
	it, missed := b.Item(key)
	if missed == nil {
		return it, true, nil
	}
	key = strings.ToUpper(strings.TrimSpace(key))
	prefix, _, _ := strings.Cut(key, "-")
	s, err := b.Project(prefix)
	if err != nil {
		return Item{}, false, missed
	}
	project := s.Summary.Ref
	t, err := b.Tracker(ctx, project.Account)
	if err != nil {
		return Item{}, false, err
	}
	resolver, can := t.(source.ItemKeyResolver)
	if !can {
		return Item{}, false, missed
	}
	linked := !builtin(project.Account)
	var ref session.ItemRef
	if linked {
		b.asking.Lock() // the calls of one page do one read
		defer b.asking.Unlock()
		if it, err := b.Item(key); err == nil {
			return it, true, nil
		}
		// The index has the id with no call.
		if n := slices.IndexFunc(s.Index, func(i source.ItemStub) bool { return strings.EqualFold(i.Key, key) }); n >= 0 {
			ref = session.ItemRef{Project: project, ID: s.Index[n].ID, Key: s.Index[n].Key}
		}
	}
	it = Item{Project: s.ProjectSnapshot, Item: source.Item{Key: key}}
	if ref.ID == "" {
		ref, err = resolver.ItemByKey(ctx, key)
		if errors.Is(err, vendors.ErrNotFound) {
			return it, false, nil
		}
		if err != nil {
			return it, false, err
		}
	}
	it.Item.ID, it.Item.Key, it.Item.URL = ref.ID, ref.Key, ref.URL
	if !linked {
		return it, true, nil
	}
	full, err := t.Item(vendors.WithUser(ctx), ref)
	if errors.Is(err, vendors.ErrNotFound) {
		return it, false, nil
	}
	if err != nil {
		return it, false, err
	}
	b.showAsked(project, full)
	it.Item = full
	return it, true, nil
}

// deleted gives the deleted item of a key that can come back.
func (b *Board) deleted(ctx context.Context, key string) (Item, bool) {
	it, found, err := b.find(ctx, key)
	if err != nil || found {
		return Item{}, false
	}
	t, err := b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return Item{}, false
	}
	remover, ok := t.(source.ItemRemover)
	if !ok {
		return Item{}, false
	}
	it.Item, err = remover.DeletedItem(ctx, it.Ref())
	return it, err == nil
}

// Adapter gives the adapter of an account as a T.
func Adapter[T any](ctx context.Context, b *Board, account vendors.AccountID) (T, error) {
	var none T
	p, err := b.o.Vendors.Provider(ctx, account)
	if err != nil {
		return none, err
	}
	t, ok := p.(T)
	if !ok {
		return none, fmt.Errorf("The account of %s has the wrong kind.", b.o.Vendors.Name(account.Provider)) //nolint:staticcheck // a person reads the text
	}
	return t, nil
}

// open decodes the args into in and finds the item of the key.
func (b *Board) open(ctx context.Context, c app.Call, in any, key *string) (Item, Snap, error) {
	if err := c.Decode(in); err != nil {
		return Item{}, Snap{}, err
	}
	it, err := b.Ask(ctx, *key)
	if err != nil {
		return Item{}, Snap{}, err
	}
	return it, WithCategories(it.Project, b.o.Settings.Now()), nil
}

// Tracker gives the tracker adapter of an account.
func (b *Board) Tracker(ctx context.Context, account vendors.AccountID) (source.Tracker, error) {
	return Adapter[source.Tracker](ctx, b, account)
}

// Need gives a capability interface of an adapter. what names the feature in the refusal, for example "links".
func Need[T any](b *Board, p vendors.Adapter, what string) (T, error) {
	t, ok := p.(T)
	if !ok {
		return t, app.NotAllowed("%s has no %s.", b.o.Vendors.Name(p.ID()), what)
	}
	return t, nil
}

// emitted tells that the tracker of the project of the row writes this row itself.
func (b *Board) emitted(row *event.Draft) bool {
	if row.Project == "" {
		return false
	}
	p, err := b.Project(row.Project)
	return err == nil && b.o.Vendors.Emitted(p.Summary.Ref.Account.Provider, row.Kind)
}

// caller puts who into ctx for a write with no action call: the automations and the groom pass.
func (b *Board) caller(ctx context.Context, who event.Actor) context.Context {
	return source.WithCaller(ctx, who, b.o.Rows.Human())
}

// Wrote records a write to a vendor: it adds the row, then reads the changed places again. A nil row writes none. A
// refresh with no project and no repo does no read. With Wait 0 the read starts and Wrote does not wait for it.
// A row with no id gets one: verb makes it unique with the time. A row that the tracker writes itself is not added.
// A draft records nothing. In a batch at a linked tracker, the rows name the batch and the read comes at its end.
// A command with a change that is not at its tracker starts no read.
func (b *Board) Wrote(ctx context.Context, who event.Actor, verb string, row *event.Draft, r vendors.VendorRefresh) {
	if b.base != nil {
		return
	}
	if held(ctx) {
		r = vendors.VendorRefresh{}
	}
	run, _ := ctx.Value(linkedKey{}).(*linkedRun)
	if row != nil && !b.emitted(row) {
		d, at := *row, b.o.Now()
		d.At, d.Machine = at, b.o.Machine()
		d.ActorType, d.Actor, d.Via = who.Type, who.Name, who.Via // the writer names a person
		d.ID = cmp.Or(d.ID, fmt.Sprintf("app:%s:%s:%s:%d", d.Machine, cmp.Or(d.Item, "-"), verb, at.UnixMilli()))
		if run != nil { // two calls of one batch can come in the same millisecond
			d.Corr, d.ID = run.id, d.ID+":"+strconv.Itoa(run.call)
		}
		b.o.Rows.Add(ctx, d)
	}
	if run != nil {
		run.later(r.Projects)
		if len(r.Marks) == 0 {
			return
		}
		r.Hint = true // the read keeps the marks
	}
	if len(r.Projects) == 0 && len(r.Repos) == 0 {
		return
	}
	if _, err := b.o.Refresh(ctx, r); err != nil {
		b.o.Log.Warn("work: no read after a write", "verb", verb, "err", err) //nolint:sloglint // the line stays as it was
	}
}
