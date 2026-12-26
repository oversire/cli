// Package catalog keeps the projects and repos that the connected services list (OVERSIRE-1253).
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const maxAge = 24 * time.Hour

var errNoLogin = errors.New("The home has no GitHub login.") //nolint:staticcheck // a person reads the text

// Vendors gives the connected accounts (vendors.Desk).
type Vendors interface {
	Accounts() []vendors.AccountID
	Layer(id vendors.AccountID) vendors.Layer
	Provider(ctx context.Context, id vendors.AccountID) (vendors.Adapter, error)
}

type Options struct {
	Path     string
	Vendors  Vendors
	Settings *settings.Book
	// Capabilities gives the capabilities of an adapter. Those of a CI are in a module that code cannot import.
	Capabilities func(vendors.Adapter) []vendors.Capability
	Put          func(ctx context.Context, body json.RawMessage) error
	Now          func() time.Time
	Log          *slog.Logger
}

// A failed read keeps the list of the last good one.
type workspace struct {
	Projects  []source.Project `json:"projects"`
	FetchedAt time.Time        `json:"fetchedAt,omitzero"`
	Error     string           `json:"error,omitempty"`
}

type owner struct {
	Login     string    `json:"login"`
	Repos     []string  `json:"repos"`
	FetchedAt time.Time `json:"fetchedAt,omitzero"`
	Error     string    `json:"error,omitempty"`
}

type cache struct {
	Workspaces map[string]workspace `json:"workspaces"` // by provider:account
	User       string               `json:"user,omitempty"`
	Owners     []owner              `json:"owners"`
	OwnersAt   time.Time            `json:"ownersAt,omitzero"`
}

// doc is the body of the catalog doc: ClientCatalog of the app.
type doc struct {
	Projects     []docProject                           `json:"projects"`
	Capabilities map[vendors.Layer][]vendors.Capability `json:"capabilities"`
	Trackers     []string                               `json:"trackers"`
	Workspaces   []docWorkspace                         `json:"workspaces"`
	Repos        struct {
		User   string  `json:"user,omitempty"`
		Owners []owner `json:"owners"`
	} `json:"repos"`
}

type docProject struct {
	Summary      source.Project       `json:"summary"`
	Capabilities []vendors.Capability `json:"capabilities"`
	IntakeURL    string               `json:"intakeURL,omitempty"`
}

type docWorkspace struct {
	ID string `json:"id"`
	workspace
}

type Book struct {
	o    Options
	kick chan struct{}

	mu     sync.Mutex
	cache  cache
	stale  map[string]bool // lists to read again: provider:account, or "" for the owners
	looked map[string]bool
}

// New reads the cache file. The cache can be lost: the next read fills it.
func New(o Options) *Book {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	b := &Book{o: o, kick: make(chan struct{}, 1), stale: map[string]bool{}, looked: map[string]bool{}}
	raw, err := os.ReadFile(o.Path)
	if err == nil {
		err = json.Unmarshal(raw, &b.cache)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.Log.Warn("catalog: read the cache", "err", err)
		b.cache = cache{}
	}
	if b.cache.Workspaces == nil {
		b.cache.Workspaces = map[string]workspace{}
	}
	return b
}

// Import takes the lists of a catalog doc, while the cache has no list.
func (b *Book) Import(body json.RawMessage) {
	var d doc
	if err := json.Unmarshal(body, &d); err != nil {
		b.o.Log.Warn("catalog: import the doc", "err", err)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.cache.Workspaces) > 0 || len(b.cache.Owners) > 0 {
		return
	}
	for _, w := range d.Workspaces {
		for _, p := range w.Projects {
			k := key(p.Ref.Account)
			list := b.cache.Workspaces[k]
			list.Projects, list.FetchedAt = append(list.Projects, p), w.FetchedAt
			b.cache.Workspaces[k] = list
		}
	}
	b.cache.User, b.cache.Owners = d.Repos.User, d.Repos.Owners
	for _, o := range d.Repos.Owners {
		if o.FetchedAt.After(b.cache.OwnersAt) {
			b.cache.OwnersAt = o.FetchedAt
		}
	}
}

func key(id vendors.AccountID) string { return id.Provider + ":" + id.ID }

// Run reads each list that is older than one day, and again after a change of the accounts. At the start it also reads
// the list of the built-in account. It writes the doc at the start and after each pass.
func (b *Book) Run(ctx context.Context) error {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	// The tickets of OverSire are local, and a restore changes them while the daemon is off.
	builtin := b.trackers(vendors.BuiltinAccount)
	b.mu.Lock()
	for _, id := range builtin {
		b.stale[key(id)] = true
	}
	b.mu.Unlock()
	b.Publish(ctx)
	for {
		b.readStale(ctx)
		b.Publish(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.kick:
		case <-tick.C:
		}
	}
}

// AccountsChanged reads the lists of these accounts again in Run.
func (b *Book) AccountsChanged(ids []vendors.AccountID) {
	b.mu.Lock()
	for _, id := range ids {
		if b.o.Vendors.Layer(id) == vendors.LayerCodeHost {
			b.stale[""] = true
		}
		b.stale[key(id)] = true
	}
	b.mu.Unlock()
	select {
	case b.kick <- struct{}{}:
	default:
	}
}

// Publish writes the doc.
func (b *Book) Publish(ctx context.Context) {
	if err := b.o.Put(ctx, b.Doc()); err != nil && ctx.Err() == nil {
		b.o.Log.Warn("catalog: write the doc", "err", err) //nolint:sloglint // the line stays as it was
	}
}

// Refresh reads the projects of a tracker account again, or each list with "".
func (b *Book) Refresh(ctx context.Context, account string) error {
	err := b.readProjects(ctx, b.trackers(account))
	if account == "" {
		if e := b.readRepos(ctx, ""); err == nil {
			err = e
		}
	}
	return err
}

// LookUp reads all trackers one time for a project key that nobody tracks. It gives false for a key that it looked up
// before.
func (b *Book) LookUp(ctx context.Context, project string) bool {
	project = strings.ToUpper(project)
	b.mu.Lock()
	seen := b.looked[project]
	b.looked[project] = true
	b.mu.Unlock()
	if seen {
		return false
	}
	if err := b.readProjects(ctx, b.trackers("")); err != nil {
		b.o.Log.Warn("catalog: look up a project", "key", project, "err", err) //nolint:sloglint // the line stays as it was
	}
	b.Publish(ctx)
	return true
}

// Complete tells that each tracker account and each organization of the settings has a list.
func (b *Book) Complete() bool {
	orgs := b.o.Settings.Now().Repos.Orgs
	trackers := b.trackers("")
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range trackers {
		if b.cache.Workspaces[key(id)].FetchedAt.IsZero() {
			return false
		}
	}
	for _, o := range orgs {
		if i := b.owner(o); i < 0 || b.cache.Owners[i].FetchedAt.IsZero() {
			return false
		}
	}
	return true
}

// trackers gives the tracker accounts, or those with the id account.
func (b *Book) trackers(account string) []vendors.AccountID {
	return slices.DeleteFunc(b.o.Vendors.Accounts(), func(id vendors.AccountID) bool {
		return b.o.Vendors.Layer(id) != vendors.LayerTracker || account != "" && id.ID != account
	})
}

// owner gives the index of an owner, or -1. The caller holds mu.
func (b *Book) owner(login string) int {
	return slices.IndexFunc(b.cache.Owners, func(o owner) bool { return strings.EqualFold(o.Login, login) })
}

func (b *Book) readStale(ctx context.Context) {
	all := b.o.Vendors.Accounts()
	trackers := b.trackers("")
	old := b.o.Now().Add(-maxAge)
	b.mu.Lock()
	// The lists of a removed account go.
	maps.DeleteFunc(b.cache.Workspaces, func(k string, _ workspace) bool {
		return !slices.ContainsFunc(all, func(id vendors.AccountID) bool { return key(id) == k })
	})
	owners := b.stale[""] || b.cache.OwnersAt.Before(old)
	trackers = slices.DeleteFunc(trackers, func(id vendors.AccountID) bool {
		return !b.stale[key(id)] && !b.cache.Workspaces[key(id)].FetchedAt.Before(old)
	})
	clear(b.stale)
	b.mu.Unlock()
	if err := b.readProjects(ctx, trackers); err != nil && ctx.Err() == nil {
		b.o.Log.Warn("catalog: read the projects", "err", err) //nolint:sloglint // the line stays as it was
	}
	if owners {
		if err := b.readRepos(ctx, ""); err != nil && ctx.Err() == nil {
			b.o.Log.Warn("catalog: read the repos", "err", err) //nolint:sloglint // the line stays as it was
		}
	}
}

// readProjects reads each account and gives the first error.
func (b *Book) readProjects(ctx context.Context, ids []vendors.AccountID) error {
	var first error
	for _, id := range ids {
		var list []source.Project
		p, err := b.o.Vendors.Provider(ctx, id)
		if err == nil {
			list, err = p.(source.Tracker).Projects(ctx)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.mu.Lock()
		w := b.cache.Workspaces[key(id)]
		if err == nil {
			w = workspace{Projects: list, FetchedAt: b.o.Now().UTC()}
		} else {
			w.Error = err.Error()
		}
		b.cache.Workspaces[key(id)] = w
		b.save()
		b.mu.Unlock()
		if first == nil {
			first = err
		}
	}
	return first
}

// readRepos reads the repos of one owner. With "", it reads the owners of the login and then the repos of each.
func (b *Book) readRepos(ctx context.Context, login string) error {
	var host vendors.AccountID
	for _, id := range b.o.Vendors.Accounts() {
		if b.o.Vendors.Layer(id) == vendors.LayerCodeHost {
			host = id
			break
		}
	}
	if host.Provider == "" {
		return errNoLogin
	}
	logins := []string{login}
	if login == "" {
		var err error
		if logins, err = b.readOwners(ctx, host); err != nil {
			return err
		}
	}
	var first error
	for _, l := range logins {
		var repos []code.Repo
		p, err := b.o.Vendors.Provider(ctx, vendors.AccountID{Provider: host.Provider, ID: l})
		if err == nil {
			repos, err = p.(code.CodeHost).Repos(ctx)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.mu.Lock()
		if i := b.owner(l); i >= 0 {
			o := &b.cache.Owners[i]
			if err == nil {
				names := make([]string, len(repos))
				for j, r := range repos {
					names[j] = r.Ref.Path
				}
				o.Repos, o.FetchedAt, o.Error = names, b.o.Now().UTC(), ""
			} else {
				o.Error = err.Error()
			}
			b.save()
		}
		b.mu.Unlock()
		if first == nil {
			first = err
		}
	}
	return first
}

// readOwners reads the owners of the login into the cache and gives their logins.
func (b *Book) readOwners(ctx context.Context, host vendors.AccountID) ([]string, error) {
	var user string
	var orgs []string
	p, err := b.o.Vendors.Provider(ctx, host)
	if err == nil {
		l, ok := p.(code.OwnerLister)
		if !ok {
			return nil, errNoLogin
		}
		user, orgs, err = l.Owners(ctx)
	}
	if err != nil {
		return nil, err
	}
	slices.SortFunc(orgs, fold)
	logins := append([]string{user}, orgs...)
	b.mu.Lock()
	defer b.mu.Unlock()
	owners := make([]owner, len(logins))
	for i, l := range logins {
		owners[i] = owner{Login: l, Repos: []string{}}
		if j := b.owner(l); j >= 0 {
			owners[i] = b.cache.Owners[j]
		}
	}
	b.cache.User, b.cache.Owners, b.cache.OwnersAt = user, owners, b.o.Now().UTC()
	b.save()
	return logins, nil
}

func fold(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) }

// save writes the cache file. The caller holds mu.
func (b *Book) save() {
	if err := config.WriteJSON(b.o.Path, b.cache); err != nil {
		b.o.Log.Warn("catalog: write the cache", "err", err)
	}
}

// tracked gives the tracked projects with the rules of ProjectCatalog.resolve of the app: the picks first, one project
// for each key, no closed project. The caller holds mu.
func (b *Book) tracked(s settings.ProjectsSettings, trackers []vendors.AccountID) []source.Project {
	var out []source.Project
	for _, w := range b.workspaces(trackers) {
		all := slices.Contains(s.AllOf, w.ID)
		for _, p := range w.Projects {
			if all || slices.Contains(s.Picked, p.Ref.StoreKey()) {
				out = append(out, p)
			}
		}
	}
	rank := func(p source.Project) int {
		if i := slices.Index(s.Picked, p.Ref.StoreKey()); i >= 0 {
			return i
		}
		return math.MaxInt
	}
	slices.SortStableFunc(out, func(x, y source.Project) int { return rank(x) - rank(y) })
	seen := map[string]bool{}
	return slices.DeleteFunc(out, func(p source.Project) bool {
		k := strings.ToUpper(p.Identifier)
		dup := seen[k]
		seen[k] = true
		return dup
	})
}

// Tracked gives the tracked projects.
func (b *Book) Tracked() []source.Project {
	s, trackers := b.o.Settings.Now().Projects, b.trackers("")
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tracked(s, trackers)
}

// workspaces gives one entry for each tracker account id, with the open projects. The caller holds mu.
func (b *Book) workspaces(trackers []vendors.AccountID) []docWorkspace {
	out := []docWorkspace{}
	for _, id := range trackers {
		i := slices.IndexFunc(out, func(w docWorkspace) bool { return w.ID == id.ID })
		if i < 0 {
			i, out = len(out), append(out, docWorkspace{ID: id.ID, workspace: workspace{Projects: []source.Project{}}})
		}
		w, list := &out[i], b.cache.Workspaces[key(id)]
		for _, p := range list.Projects {
			if !p.Closed {
				w.Projects = append(w.Projects, p)
			}
		}
		if w.FetchedAt.IsZero() {
			w.FetchedAt = list.FetchedAt
		}
		if w.Error == "" {
			w.Error = list.Error
		}
	}
	return out
}

// Doc gives the body of the catalog doc.
func (b *Book) Doc() json.RawMessage {
	s := b.o.Settings.Now().Projects
	d := doc{Projects: []docProject{}, Trackers: []string{}, Capabilities: map[vendors.Layer][]vendors.Capability{
		vendors.LayerTracker: {}, vendors.LayerCodeHost: {}, vendors.LayerCI: {}}}
	trackers := b.trackers("")
	providers := map[vendors.AccountID]vendors.Adapter{}
	for _, id := range b.o.Vendors.Accounts() {
		// An account with no token has no capability.
		if p, err := b.o.Vendors.Provider(context.Background(), id); err == nil {
			providers[id] = p
			layer := b.o.Vendors.Layer(id)
			d.Capabilities[layer] = append(d.Capabilities[layer], b.o.Capabilities(p)...)
		}
	}
	for layer, caps := range d.Capabilities {
		slices.Sort(caps)
		d.Capabilities[layer] = slices.Compact(caps)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	d.Workspaces = b.workspaces(trackers)
	for _, w := range d.Workspaces {
		d.Trackers = append(d.Trackers, w.ID)
	}
	for _, p := range b.tracked(s, trackers) {
		entry := docProject{Summary: p, Capabilities: []vendors.Capability{}}
		if t, ok := providers[p.Ref.Account]; ok {
			entry.Capabilities = append(entry.Capabilities, b.o.Capabilities(t)...)
			if i, ok := t.(source.IntakeTriager); ok {
				entry.IntakeURL = i.IntakeURL(p.Ref)
			}
		}
		d.Projects = append(d.Projects, entry)
	}
	d.Repos.User, d.Repos.Owners = b.cache.User, append([]owner{}, b.cache.Owners...)
	body, _ := json.Marshal(d) // the types of the doc always encode
	return body
}
