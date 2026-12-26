// Package poll reads the vendors for the home daemon and writes one event row for each difference (OVERSIRE-1175).
package poll

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	engine "github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// Cursors keeps the cursor of each feed.
type Cursors = engine.Cursors

// The read of a project. internal/tracker/source holds it.
type (
	TrackerRead = source.TrackerRead
	ItemDiff    = source.ItemDiff
	Categories  = source.Categories
)

// The link rules are in internal/code.
type (
	LinkRules = settings.LinkRules
	Links     = code.Links
	Worktree  = code.Worktree
)

var CategoriesOf = source.CategoriesOf

var OpenCursors = engine.OpenCursors

var errNotRunning = engine.ErrNotRunning

// Plan is what the poller reads.
type Plan struct {
	Projects     []Project
	Repos        []Repo
	TrackerEvery time.Duration // 2 to 30 minutes
	ItemLimit    int
	RunLimit     int
	Links        Links
}

type Project struct {
	provider.Project
	Categories Categories // from the settings of the user
}

type Repo struct {
	Path   string
	Hooked bool // the cloud reports its changes
}

// Docs is the stored state.
type Docs interface {
	Project(p wire.ProjectRef) (TrackerRead, bool)
	Runs(repo string) ([]wire.CIRun, bool)
	Changes(repo string) ([]provider.ChangeRequest, bool)
	// PutProject is called after each good read, also with no change: FetchedAt is new.
	PutProject(ctx context.Context, r TrackerRead, changes []ItemDiff) error
	PutRuns(ctx context.Context, repo string, runs []wire.CIRun) error
	// PutChanges: ended holds the pull requests that left the open list with this read, with their end state.
	PutChanges(ctx context.Context, repo string, open, ended []provider.ChangeRequest) error
	Polled(repo string, at time.Time, budget *wire.CIBudget)
}

// Rows takes the event rows. *events.Store is one.
type Rows interface {
	Append(ctx context.Context, drafts []wire.EventDraft) ([]wire.Event, error)
	SetLinks(ctx context.Context, links []wire.ItemLink) (int, error)
}

// Logins gives the logins that the plan reads with, in the order of their names.
func (p Plan) Logins(records []engine.Record) []wire.AccountID {
	logins := map[string]wire.AccountID{}
	for _, pr := range p.Projects {
		logins[pr.Ref.Account.Provider+":"+pr.Ref.Account.ID] = pr.Ref.Account
	}
	// gh has one login for all GitHub accounts.
	if len(p.Repos) > 0 {
		owner, _, _ := strings.Cut(p.Repos[0].Path, "/")
		id := wire.AccountID{Provider: "github", ID: owner}
		if i := slices.IndexFunc(records, func(r engine.Record) bool { return repoFeed(r.Account.Provider) }); i >= 0 {
			id = records[i].Account
		}
		logins["github"] = id
	}
	var out []wire.AccountID
	for _, key := range slices.Sorted(maps.Keys(logins)) {
		out = append(out, logins[key])
	}
	return out
}

// Desk gives the adapter of a tracker account. *engine.Desk is one.
type Desk interface {
	Provider(ctx context.Context, id wire.AccountID) (provider.Provider, error)
}

type Config struct {
	Registry *provider.Registry
	Env      provider.Env
	Accounts func() []engine.Record
	Desk     Desk
	Plan     func() Plan
	Docs     Docs
	Rows     Rows
	Cursors  *Cursors
	Machine  func() string
	Online   func() bool // nil: always
	// Observe gets the lists of a repo after each good PutRuns or PutChanges. It returns at once. nil: no call.
	Observe func(repo string, runs []wire.CIRun, open []provider.ChangeRequest)
	// Ended gets the pull requests that left the open list, after each good PutChanges. It returns at once. nil: no call.
	Ended func(repo string, ended []provider.ChangeRequest)
	// Tried is called in each Run when each feed of the plan was tried. After an error it is called again after the next read.
	Tried func() error
	Sleep func(context.Context, time.Duration) error // nil: a timer
}

type feedKind int

const (
	ciFeed      feedKind = iota // the runs of one repo
	hostFeed                    // the pull requests of one repo
	projectFeed                 // one project of a tracker
	changeFeed                  // the changes of one tracker account with a live feed
	watchFeed                   // one watched commit
)

// String names the kind in the log.
func (k feedKind) String() string { return [...]string{"ci", "host", "project", "poll", "watch"}[k] }

// feed is the data of one thing that the engine reads again and again.
type feed struct {
	kind    feedKind
	account wire.AccountID
	repo    string
	project Project
	watch   wire.CIWatch
	adapter provider.Provider // of a repo: as long as the feed. Else: of the last read.
	me      wire.PersonRef    // the user of adapter

	// for the next read
	direct bool     // read the lists with no Poll
	extra  []string // run ids that the list can miss

	busy      bool
	cursor    provider.Cursor // of a watch
	changedAt time.Time       // of the last Changes call
}

func keyOfProject(p wire.ProjectRef) string {
	return "project:" + p.Account.Provider + ":" + p.StoreKey()
}

func keyOfChanges(id wire.AccountID) string { return "poll:" + id.Provider + ":" + id.ID }

// gateOf gives the budget that the account shares with others, or "".
func gateOf(id wire.AccountID) string {
	if repoFeed(id.Provider) {
		return "github.com"
	}
	return ""
}

type keptMark struct {
	mark     wire.VendorMark
	at       time.Time
	projects map[string]bool // store keys with no good read since the mark came
	places   []string        // the store keys, or the repos of a run mark
}

// Poller reads the vendors of a plan and writes the event rows. It is the source of the engine, which has the time
// rules.
type Poller struct {
	c      Config
	engine *engine.Poller

	mu      sync.Mutex // never held in a call of the engine: the engine calls Feeds under its own lock
	plan    Plan
	feeds   map[string]*feed
	marks   []*keptMark
	watches []wire.CIWatch
}

var _ engine.Source = (*Poller)(nil)

func New(c Config) *Poller {
	if c.Env.Now == nil {
		c.Env.Now = time.Now
	}
	p := &Poller{c: c, feeds: map[string]*feed{}}
	p.engine = engine.NewPoller(engine.PollerOptions{Sources: []engine.Source{p}, Desk: c.Desk, Gates: c.Env.Gates,
		Cursors: c.Cursors, Online: c.Online, Tried: c.Tried, Now: c.Env.Now, Log: c.Env.Log, Sleep: c.Sleep})
	return p
}

// now is the wall clock: after a sleep of the machine each old feed is due.
func (p *Poller) now() time.Time { return p.c.Env.Now().Round(0) }

// Run polls until ctx ends. A read that ctx cuts writes nothing.
func (p *Poller) Run(ctx context.Context) error {
	p.mu.Lock()
	p.feeds = map[string]*feed{}
	p.mu.Unlock()
	return p.engine.Run(ctx)
}

// listing builds the feeds of one Feeds call.
type listing struct {
	old, next map[string]*feed
	out       []engine.Feed
}

func (l *listing) add(key string, f *feed, e engine.Feed) {
	l.next[key] = f
	e.Key, e.Account, e.Job, e.Gate = key, f.account, f.kind.String(), gateOf(f.account)
	l.out = append(l.out, e)
}

// Feeds gives the reads of the plan: two for each repo, one for each project, the change feed of each tracker account
// and one for each watched commit. It drops the adapters of remade.
func (p *Poller) Feeds(remade []wire.AccountID) []engine.Feed {
	plan := p.c.Plan()
	records := p.c.Accounts()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.plan = plan
	for _, f := range p.feeds {
		if slices.Contains(remade, f.account) {
			f.adapter, f.me = nil, wire.PersonRef{}
		}
	}
	l := &listing{old: p.feeds, next: map[string]*feed{}}
	for _, r := range plan.Repos {
		p.addRepo(l, ciFeed, provider.LayerCI, r.Path, records)
		p.addRepo(l, hostFeed, provider.LayerCodeHost, r.Path, records)
	}
	for _, pr := range plan.Projects {
		p.addProject(l, pr)
	}
	for _, w := range p.watches {
		p.addWatch(l, w)
	}
	p.feeds = l.next
	return l.out
}

func (p *Poller) addRepo(l *listing, kind feedKind, layer provider.Layer, repo string, records []engine.Record) {
	ds := p.c.Registry.Descriptors(layer)
	if len(ds) == 0 {
		return
	}
	key := string(layer) + ":" + repo
	f := l.old[key]
	fresh := f == nil
	// An account changed: the feed stays, with a new adapter.
	if fresh || f.adapter == nil {
		id, adapter, err := p.open(ds[0], repo, records)
		if err != nil {
			l.out = append(l.out, engine.Feed{Key: key, Account: id, Place: repo, Err: err})
			return
		}
		if fresh {
			f = &feed{kind: kind, repo: repo}
		}
		f.account, f.adapter = id, adapter
	}
	e := engine.Feed{Place: f.repo, Cursor: f.account.Provider + "/" + f.repo, Policy: f.adapter.PollPolicy(), Doc: true, Stagger: true}
	if fresh && kind == ciFeed {
		_, e.Have = p.c.Docs.Runs(f.repo)
	} else if fresh {
		_, e.Have = p.c.Docs.Changes(f.repo)
	}
	l.add(key, f, e)
}

// open makes the adapter of a repo, with the values of the account of its owner.
func (p *Poller) open(d provider.Descriptor, repo string, records []engine.Record) (wire.AccountID, provider.Provider, error) {
	owner, _, _ := strings.Cut(repo, "/")
	values, name := map[string]string{"owner": owner}, owner
	for _, r := range records {
		if r.Account.Provider == d.ID && strings.EqualFold(r.Values["owner"], owner) {
			values, name = maps.Clone(r.Values), r.Account.ID
			break
		}
	}
	values["repos"] = repo
	id := wire.AccountID{Provider: d.ID, ID: cmp.Or(values["owner"], name)}
	adapter, err := p.c.Registry.Make(provider.Account{ID: id, Values: values})
	return id, adapter, err
}

// addProject adds the feed of a project, and one time for each account its change feed.
func (p *Poller) addProject(l *listing, pr Project) {
	key, id := keyOfProject(pr.Ref), pr.Ref.Account
	f := l.old[key]
	fresh := f == nil
	if fresh {
		f = &feed{kind: projectFeed, account: id}
	}
	f.project = pr
	e := engine.Feed{Place: pr.Ref.StoreKey(), Doc: true, Every: p.plan.TrackerEvery}
	if fresh {
		if doc, ok := p.c.Docs.Project(pr.Ref); ok {
			e.Have, e.Fetched = true, doc.FetchedAt
		}
	}
	l.add(key, f, e)

	key = keyOfChanges(id)
	if l.next[key] != nil {
		return
	}
	changes := l.old[key]
	if changes == nil {
		changes = &feed{kind: changeFeed, account: id}
	}
	l.add(key, changes, engine.Feed{Cursor: id.Provider + "/" + id.ID, Stream: true})
}

func (p *Poller) addWatch(l *listing, w wire.CIWatch) {
	i := slices.IndexFunc(p.plan.Repos, func(r Repo) bool { return strings.EqualFold(r.Path, w.Repo) })
	if i < 0 {
		return
	}
	repo := p.plan.Repos[i].Path
	ci := l.next[string(provider.LayerCI)+":"+repo]
	if ci == nil {
		return
	}
	key := "watch:" + repo + "@" + cmp.Or(w.SHA, w.Branch, w.Ref)
	f := l.old[key]
	if f == nil {
		f = &feed{kind: watchFeed, account: ci.account, repo: repo}
	}
	f.watch = w
	l.add(key, f, engine.Feed{Place: repo})
}

func (p *Poller) repoAdapter(kind feedKind, repo string) provider.Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, f := range p.feeds {
		if f.kind == kind && strings.EqualFold(f.repo, repo) {
			return f.adapter
		}
	}
	return nil
}

// CI gives the adapter of the CI feed of a repo of the plan.
func (p *Poller) CI(repo string) (provider.CIProvider, bool) {
	c, ok := p.repoAdapter(ciFeed, repo).(provider.CIProvider)
	return c, ok
}

// Host gives the adapter of the code host feed of a repo of the plan.
func (p *Poller) Host(repo string) (provider.CodeHost, bool) {
	h, ok := p.repoAdapter(hostFeed, repo).(provider.CodeHost)
	return h, ok
}

// Checker gives the code host of a repo of the plan when it reads the checks of a commit.
func (p *Poller) Checker(repo string) (ci.Checker, bool) {
	h, _ := p.Host(repo)
	c, ok := h.(ci.Checker)
	return c, ok
}

// PlanChanged adds and drops feeds.
func (p *Poller) PlanChanged() { p.engine.Changed() }

// AccountsChanged makes the adapters of these accounts again and starts them after a stop.
func (p *Poller) AccountsChanged(ids []wire.AccountID) { p.engine.Remake(ids) }

// Watch takes the watched commits. It replaces the list before.
func (p *Poller) Watch(ws []wire.CIWatch) {
	p.mu.Lock()
	p.watches = slices.Clone(ws)
	p.mu.Unlock()
	p.engine.Changed()
}

// Hint reads the named repo or project after 1 s. nil reads each feed once.
func (p *Poller) Hint(events []wire.ProviderEvent) {
	var keys []string
	after := time.Second
	p.mu.Lock()
	if events == nil {
		after = 0
		for key, f := range p.feeds {
			if f.kind == ciFeed || f.kind == hostFeed || f.kind == projectFeed {
				keys = append(keys, key)
			}
		}
	}
	for _, e := range events {
		keys = append(keys, p.named(e)...)
	}
	p.mu.Unlock()
	p.engine.Request(after, keys...)
}

// named gives the feeds of the subject of an event. The caller holds mu.
func (p *Poller) named(e wire.ProviderEvent) []string {
	var repo string
	var kind feedKind
	var project wire.ProjectRef
	ref := e.Subject.Ref
	switch e.Subject.Kind {
	case "change":
		var r wire.ChangeRef
		_ = json.Unmarshal(ref, &r) // a bad ref names nothing
		repo, kind = r.Repo.Path, hostFeed
	case "run":
		var r wire.RunRef
		_ = json.Unmarshal(ref, &r)
		if r.Repo != nil {
			repo, kind = r.Repo.Path, ciFeed
		}
	case "item":
		var r wire.ItemRef
		_ = json.Unmarshal(ref, &r)
		project = r.Project
	case "project":
		_ = json.Unmarshal(ref, &project)
	}
	var out []string
	for key, f := range p.feeds {
		switch {
		case repo != "" && f.kind == kind && strings.EqualFold(f.repo, repo),
			project.ID != "" && f.kind == projectFeed && f.project.Ref.Account == project.Account && f.project.Ref.ID == project.ID:
			out = append(out, key)
		}
	}
	return out
}

// Refresh reads the named projects and repos now, and keeps the marks. It waits up to r.Wait seconds.
func (p *Poller) Refresh(ctx context.Context, r wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
	answer := wire.VendorRefreshAnswer{Done: true, Failed: []wire.VendorFailure{}}
	if err := p.engine.Sync(); err != nil {
		return answer, err
	}
	p.keepMarks(r)
	keys, unknown := p.asked(r)
	answer.Failed = append(answer.Failed, unknown...)
	if r.Hint {
		p.engine.Soon(keys)
		return answer, nil
	}
	failed, done, err := p.engine.ReadNow(ctx, keys, time.Duration(min(max(r.Wait, 0), 60))*time.Second)
	answer.Failed, answer.Done = append(answer.Failed, failed...), done
	return answer, err
}

// asked gives the feeds of a refresh, and a failure for each place that the plan does not have.
func (p *Poller) asked(r wire.VendorRefresh) (keys []string, unknown []wire.VendorFailure) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ref := range r.Projects {
		if key := keyOfProject(ref); p.feeds[key] != nil {
			keys = append(keys, key)
		} else {
			unknown = append(unknown, wire.VendorFailure{Place: ref.StoreKey(), Error: "The plan does not have this project."})
		}
	}
	for _, repo := range r.Repos {
		found := false
		for key, f := range p.feeds {
			if (f.kind == ciFeed || f.kind == hostFeed) && strings.EqualFold(f.repo, repo) {
				found = true
				if !r.Hint || !p.hooked(f.repo) { // the daemon has the same signal from the hub
					keys = append(keys, key)
				}
			}
		}
		if !found {
			unknown = append(unknown, wire.VendorFailure{Place: repo, Error: "The plan does not have this repo."})
		}
	}
	return keys, unknown
}

// How long a mark stays.
const (
	commentMark = 5 * time.Minute
	runMark     = time.Hour
)

// keepMarks keeps the marks of a request for its places.
func (p *Poller) keepMarks(r wire.VendorRefresh) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var projects []string
	for _, ref := range r.Projects {
		projects = append(projects, ref.StoreKey())
	}
	for _, m := range r.Marks {
		k := &keptMark{mark: m, at: p.now(), places: projects, projects: map[string]bool{}}
		if m.Kind == "run" {
			k.places = r.Repos
		} else {
			for _, key := range projects {
				k.projects[key] = true
			}
		}
		p.marks = append(p.marks, k)
	}
	p.marks = slices.DeleteFunc(p.marks, func(k *keptMark) bool { return p.now().Sub(k.at) > runMark })
}

// marksOf gives the marks of a read that started at start: those of the rows, and those of the comment rows.
func (p *Poller) marksOf(place string, start time.Time) (rows, comments []wire.VendorMark) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range p.marks {
		if !slices.ContainsFunc(k.places, func(s string) bool { return strings.EqualFold(s, place) }) {
			continue
		}
		pending := k.projects[place] && !k.at.After(start)
		switch {
		case k.mark.Kind == "run":
			if start.Sub(k.at) <= runMark {
				rows = append(rows, k.mark)
			}
		case pending:
			rows = append(rows, k.mark)
			comments = append(comments, k.mark)
		case start.Sub(k.at) <= commentMark:
			comments = append(comments, k.mark)
		}
	}
	return rows, comments
}

// endMarks ends the item and epic marks of a project after a good read.
func (p *Poller) endMarks(place string, start time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range p.marks {
		if !k.at.After(start) {
			delete(k.projects, place)
		}
	}
}

// Accounts gives the state of each account of the plan.
func (p *Poller) Accounts() []wire.VendorAccountState { return p.engine.States() }

// Live gives the state of the live feed of an account, or "".
func (p *Poller) Live(id wire.AccountID) string { return p.engine.Live(id) }

func repoFeed(vendor string) bool { return vendor == "github" || vendor == "github-actions" }
