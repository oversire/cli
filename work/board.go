// Package work answers about the loaded work: projects, items, intake and activity (OVERSIRE-1259).
package work

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/capture"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// Vendors gives the adapter and the name of a vendor (vendors.Desk).
type Vendors interface {
	Provider(ctx context.Context, id wire.AccountID) (provider.Provider, error)
	Name(vendor string) string
	// Emitted tells that the vendor writes the rows of the kind itself.
	Emitted(vendor, kind string) bool
}

// Options are the parts of a Board. A nil Rows writes none. A nil Now or Log is the default.
type Options struct {
	Docs     *docs.Book
	Vendors  Vendors
	Settings *settings.Book
	Store    *store.OpLog
	Refresh  func(context.Context, wire.VendorRefresh) (wire.VendorRefreshAnswer, error)
	Rows     *capture.Writer
	Machine  func() string
	Home     func() bool // nil: this machine is home
	// Sessions gives the sessions that intake.list reads. Nil: none.
	Sessions func() []wire.DaemonSession
	// Base is the context of a write that goes on when its caller leaves. Nil is the background context.
	Base context.Context
	Now  func() time.Time
	Log  *slog.Logger
}

// Item is a loaded item with its project.
type Item struct {
	Project docs.ProjectSnapshot
	Item    provider.Item
}

func (i Item) Ref() wire.ItemRef { return i.Item.Ref(i.Project.Summary.Ref) }

// Board finds a loaded project or item, and the service that owns it. All actions of the work use it.
type Board struct {
	o       Options
	changed chan struct{} // a signal for Relations.Run
	base    *Board        // set: this is the draft of a batch, see Board.draft

	mu      sync.Mutex
	gen     int
	cache   map[string]docs.ProjectSnapshot // by store key, until the mirror changes
	numbers map[string]map[string]int       // intake numbers by store key, then by work item id: a number never changes
	unread  map[string][]unread             // by store key, the writes that the docs do not have yet
	flights map[string]*flight              // by the once of Finish
}

func NewBoard(o Options) *Board {
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Log = cmp.Or(o.Log, slog.Default())
	if o.Base == nil {
		o.Base = context.Background()
	}
	return &Board{o: o, changed: make(chan struct{}, 1), cache: map[string]docs.ProjectSnapshot{}, numbers: map[string]map[string]int{},
		unread: map[string][]unread{}, flights: map[string]*flight{}}
}

// Changed drops the cached projects: the mirror has new docs.
func (b *Board) Changed() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gen++
	clear(b.cache)
	select {
	case b.changed <- struct{}{}:
	default:
	}
}

// snapshot caches the docs of a project with the unread writes: a read of 2,000 items takes more than 50 ms.
func (b *Board) snapshot(key string) (docs.ProjectSnapshot, bool) {
	b.mu.Lock()
	s, ok := b.cache[key]
	gen := b.gen
	b.mu.Unlock()
	if ok {
		return s, true
	}
	read := b.o.Docs.Snapshot
	if b.base != nil {
		read = b.base.snapshot
	}
	if s, ok = read(key); ok {
		b.mu.Lock()
		defer b.mu.Unlock()
		s = b.withUnread(key, s)
		if gen == b.gen {
			b.cache[key] = s
		}
	}
	return s, ok
}

// withCategories adds the categories that the user set for the statuses of the project.
func withCategories(s docs.ProjectSnapshot, set settings.Settings) Snap {
	return Snap{ProjectSnapshot: s, categories: set.Project(s.Summary.Identifier).Categories}
}

// Finished tells that the item is closed, and all its sub-items at all levels are closed.
func (b *Board) Finished(i Item) bool {
	s := withCategories(i.Project, b.o.Settings.Now())
	return s.finished(i.Item, s.OpenBelow())
}

// Category gives the category of the status of an item, with the categories of the user.
func (b *Board) Category(i Item) provider.StatusCategory {
	return withCategories(i.Project, b.o.Settings.Now()).group(i.Item.StatusOptionID)
}

// Vision gives the north star of a project from the project memory, or "".
func (b *Board) Vision(p wire.ProjectRef) (string, error) {
	type entry struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	// The vision entry has a fixed id.
	v, ok, err := store.NewCollection[entry](b.o.Store, "memory", b.o.Machine).Get("vision-" + p.StoreKey())
	if err != nil || !ok || v.Kind != "vision" {
		return "", err
	}
	return v.Text, nil
}

// Areas gives the area tags of the items by their upper-case key.
func (b *Board) Areas() (map[string][]string, error) {
	type record struct {
		Item  wire.ItemRef `json:"item"`
		Areas []string     `json:"areas"`
	}
	all, err := store.NewCollection[record](b.o.Store, "item-areas", b.o.Machine).All()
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
			out = append(out, withCategories(s, set))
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
	find := func(match func(docs.ProjectSnapshot) bool, try func(wire.ProjectRef) bool) (Snap, bool) {
		for _, r := range refs {
			if !try(r) {
				continue
			}
			if s, ok := b.snapshot(r.StoreKey()); ok && match(s) {
				return withCategories(s, b.o.Settings.Now()), true
			}
		}
		return Snap{}, false
	}
	named := func(s docs.ProjectSnapshot) bool {
		return strings.EqualFold(s.Summary.Identifier, name) || strings.EqualFold(s.Summary.Ref.StoreKey(), name)
	}
	// The key of the ref finds most names with no read of the other projects.
	if s, ok := find(named, func(r wire.ProjectRef) bool { return strings.EqualFold(r.Key, name) }); ok {
		return s, nil
	}
	every := func(wire.ProjectRef) bool { return true }
	if s, ok := find(named, every); ok {
		return s, nil
	}
	if s, ok := find(func(s docs.ProjectSnapshot) bool { return strings.EqualFold(s.Summary.Title, name) }, every); ok {
		return s, nil
	}
	return Snap{}, action.NotAllowed("OverSire has no loaded project %s.", name)
}

// ProjectAt finds the project of a call: the named one, else the one whose workspace folder holds a dir.
func (b *Board) ProjectAt(project string, dirs []string) (docs.ProjectSnapshot, error) {
	if project != "" {
		s, err := b.Project(project)
		return s.ProjectSnapshot, err
	}
	all, err := b.Projects()
	if err != nil {
		return docs.ProjectSnapshot{}, err
	}
	list := make([]provider.Project, len(all))
	for i, s := range all {
		list[i] = s.Summary
	}
	if p, ok := b.o.Settings.Now().Under(list, dirs); ok {
		return all[slices.IndexFunc(list, func(x provider.Project) bool { return x.Ref == p.Ref })].ProjectSnapshot, nil
	}
	return docs.ProjectSnapshot{}, action.NotAllowed("Give --project. No project has this folder as your workspace.")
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

// Item finds a loaded item by its key.
func (b *Board) Item(key string) (Item, error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if key == "" {
		return Item{}, action.NotAllowed("Give the key of an item, for example OVERSIRE-12.")
	}
	refs, err := b.o.Docs.ProjectRefs()
	if err != nil {
		return Item{}, err
	}
	// The project of the key goes first.
	prefix, _, _ := strings.Cut(key, "-")
	other := func(r wire.ProjectRef) int {
		if strings.EqualFold(r.Key, prefix) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(refs, func(x, y wire.ProjectRef) int { return cmp.Compare(other(x), other(y)) })
	for _, r := range refs {
		s, ok := b.snapshot(r.StoreKey())
		if !ok {
			continue
		}
		if n := slices.IndexFunc(s.Items, func(i provider.Item) bool { return strings.EqualFold(i.Key, key) }); n >= 0 {
			return Item{Project: s, Item: s.Items[n]}, nil
		}
	}
	return Item{}, action.NotAllowed("OverSire has no loaded item %s.", key)
}

// repos gives the tracked repos by name, with no case.
func (b *Board) repos() []string {
	c, _ := b.o.Docs.Catalog()
	var out []string
	for _, r := range docs.PlanOf(b.o.Settings.Now(), c, nil, func(string) bool { return false }).Repos {
		out = append(out, r.Path)
	}
	slices.SortFunc(out, func(x, y string) int { return strings.Compare(strings.ToLower(x), strings.ToLower(y)) })
	return out
}

func adapter[T any](ctx context.Context, b *Board, account wire.AccountID) (T, error) {
	var none T
	p, err := b.o.Vendors.Provider(ctx, account)
	if err != nil {
		return none, err
	}
	t, ok := p.(T)
	if !ok {
		return none, fmt.Errorf("The account of %s has the wrong kind.", b.o.Vendors.Name(account.Provider))
	}
	return t, nil
}

// open decodes the args into in and finds the item of the key.
func (b *Board) open(c action.Call, in any, key *string) (Item, Snap, error) {
	if err := c.Decode(in); err != nil {
		return Item{}, Snap{}, err
	}
	it, err := b.Item(*key)
	if err != nil {
		return Item{}, Snap{}, err
	}
	return it, withCategories(it.Project, b.o.Settings.Now()), nil
}

// Tracker gives the tracker adapter of an account.
func (b *Board) Tracker(ctx context.Context, account wire.AccountID) (provider.Tracker, error) {
	return adapter[provider.Tracker](ctx, b, account)
}

// Host gives the code host adapter of an account.
func (b *Board) Host(ctx context.Context, account wire.AccountID) (provider.CodeHost, error) {
	return adapter[provider.CodeHost](ctx, b, account)
}

// CI gives the CI adapter of an account.
func (b *Board) CI(ctx context.Context, account wire.AccountID) (provider.CIProvider, error) {
	return adapter[provider.CIProvider](ctx, b, account)
}

// Need gives a capability interface of an adapter. what names the feature in the refusal, for example "links".
func Need[T any](b *Board, p provider.Provider, what string) (T, error) {
	t, ok := p.(T)
	if !ok {
		return t, action.NotAllowed("%s has no %s.", b.o.Vendors.Name(p.ID()), what)
	}
	return t, nil
}

// emitted tells that the tracker of the project of the row writes this row itself.
func (b *Board) emitted(row *wire.EventDraft) bool {
	if row.Project == "" {
		return false
	}
	p, err := b.Project(row.Project)
	return err == nil && b.o.Vendors.Emitted(p.Summary.Ref.Account.Provider, row.Kind)
}

// caller puts who into ctx for a write with no action call: the automations and the groom pass.
func (b *Board) caller(ctx context.Context, who server.Who) context.Context {
	return action.WithCaller(ctx, who, b.o.Rows.Human())
}

// Wrote records a write to a vendor: it adds the row, then reads the changed places again. A nil row writes none. A
// refresh with no project and no repo does no read. With Wait 0 the read starts and Wrote does not wait for it.
// A row with no id gets one: verb makes it unique with the time. A row that the tracker writes itself is not added.
// A draft records nothing. In a batch at a linked tracker, the rows name the batch and the read comes at its end.
func (b *Board) Wrote(ctx context.Context, who server.Who, verb string, row *wire.EventDraft, r wire.VendorRefresh) {
	if b.base != nil {
		return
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
		b.o.Rows.Add(ctx, "", d)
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
		b.o.Log.Warn("work: no read after a write", "verb", verb, "err", err)
	}
}
