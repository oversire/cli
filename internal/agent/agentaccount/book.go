package agentaccount

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"

	agentwire "github.com/trebi-ai/agent-wire"
)

const (
	// PollEvery is the read cadence of a login, and the send cadence of the outbox.
	PollEvery = 10 * time.Minute
	// WarnEvery is the read cadence of a login at Warn or higher.
	WarnEvery = 2 * time.Minute
	// afterReset is the wait after the reset of a window at Warn or higher before a read.
	afterReset  = time.Minute
	tickEvery   = 30 * time.Second
	sessionKeep = time.Hour
	// maxReport is the most rows in one report.
	maxReport = 100
	// readsAtOnce is the most reads at the same time.
	readsAtOnce = 2
)

// Sessions gives the sessions of this machine (the session book through cmd).
type Sessions interface {
	All() []agent.Session
}

type BookOptions struct {
	Machine string
	// Logins is nil on Windows: the book has no login rows.
	Logins   Logins
	Sessions Sessions
	Clock    func() time.Time
	Log      *slog.Logger
	// Environ gives the env values that the error text must not show. Nil: os.Environ.
	Environ func() []string
}

// loginState is the state of one login.
type loginState struct {
	login  Login
	row    *agent.AgentAccount
	readAt time.Time // the last read or the read time of the cached account
}

type sessionRow struct {
	row agent.AgentAccount
	at  time.Time
}

// Book keeps the agent accounts of this machine: the logins and the token sessions. It reads each
// login on a cadence and makes the snapshot that the outbox sends to home.
type Book struct {
	machine  string
	logins   Logins
	sessions Sessions
	clock    func() time.Time
	log      *slog.Logger
	scrub    *scrubber
	changed  chan struct{}

	mu       sync.Mutex
	listed   []Login // the last list of Logins.Logins
	listedAt time.Time
	stale    bool
	rows     map[string]*loginState // by Login.key
	tokens   map[string]*sessionRow
	levels   agent.AgentLimitLevels
	home     map[string]agent.AgentLimitLevel      // the level of each id on the last home page
	secrets  map[string][]agent.AgentAccountOrigin // the secret origins of each id on the last home page
	watchers []chan struct{}                       // more change signals (Watch)
}

func NewBook(o BookOptions) *Book {
	b := &Book{
		machine: o.Machine, logins: o.Logins, sessions: o.Sessions, clock: o.Clock, log: o.Log,
		changed: make(chan struct{}, 1),
		rows:    map[string]*loginState{},
		tokens:  map[string]*sessionRow{},
		levels:  agent.DefaultAgentLimitLevels,
		home:    map[string]agent.AgentLimitLevel{},
		secrets: map[string][]agent.AgentAccountOrigin{},
	}
	if b.clock == nil {
		b.clock = time.Now
	}
	if b.log == nil {
		b.log = slog.Default()
	}
	environ := o.Environ
	if environ == nil {
		environ = os.Environ
	}
	b.scrub = newScrubber(environ())
	return b
}

// Start takes the cached account of each ready login. It starts no process.
func (b *Book) Start(ctx context.Context) {
	if b.logins == nil {
		return
	}
	b.relist(ctx)
	b.mu.Lock()
	ready := b.wantedLocked()
	b.mu.Unlock()
	for _, l := range ready {
		if a, ok := b.logins.Cached(ctx, l); ok {
			b.set(l, a, nil, agent.AgentSourceEvent, true)
		}
	}
}

// Run starts the book, then reads the due logins each tickEvery.
func (b *Book) Run(ctx context.Context) error {
	b.Start(ctx)
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			b.Tick(ctx)
		}
	}
}

// Tick reads each ready login that is due, at most 2 at the same time. It gives the count of reads.
func (b *Book) Tick(ctx context.Context) int {
	if b.logins == nil {
		b.prune()
		return 0
	}
	now := b.clock()
	b.mu.Lock()
	relist := b.stale || b.listedAt.IsZero() || now.Sub(b.listedAt) >= WarnEvery
	b.mu.Unlock()
	if relist {
		b.relist(ctx)
	}
	b.prune()
	b.mu.Lock()
	var due []Login
	for _, l := range b.wantedLocked() {
		if b.dueLocked(b.rows[l.key()], now) {
			due = append(due, l)
		}
	}
	b.mu.Unlock()
	b.read(ctx, due)
	return len(due)
}

// ReadNow reads each ready login now and gives the snapshot.
func (b *Book) ReadNow(ctx context.Context) agent.AgentAccountReport {
	if b.logins != nil {
		b.relist(ctx)
		b.prune()
		b.mu.Lock()
		all := b.wantedLocked()
		b.mu.Unlock()
		b.read(ctx, all)
	}
	return b.Report()
}

// HarnessChanged takes the cached account of the visor harness. It starts no process.
func (b *Book) HarnessChanged(ctx context.Context, harness string) {
	if b.logins == nil {
		return
	}
	b.mu.Lock()
	var found *Login
	for _, l := range b.listed {
		if l.Harness == harness && l.Ready {
			found = &l
			break
		}
	}
	if found == nil {
		// A new login, or a login state change: the next Tick lists the logins again.
		b.stale = true
	}
	b.mu.Unlock()
	if found == nil {
		return
	}
	if a, ok := b.logins.Cached(ctx, *found); ok {
		b.set(*found, a, nil, agent.AgentSourceEvent, true)
	}
}

// SessionRead takes the account of a token session. Home gives its origin (UsePage). Until then
// the book keeps the row only for the link.
func (b *Book) SessionRead(a agentwire.Account, err error) {
	if a.ID == "" {
		if err != nil {
			b.log.Debug("read the account of a session", "err", b.scrub.line(err.Error()))
		}
		return
	}
	now := b.clock()
	b.mu.Lock()
	var last *agent.AgentAccount
	if s := b.tokens[a.ID]; s != nil {
		last = &s.row
	}
	row, ok := toRow(a, err, last, nil, b.machine, agent.AgentSourceSession, b.levels, now, b.scrub)
	if !ok {
		b.mu.Unlock()
		return
	}
	before := b.reportLocked()
	b.tokens[a.ID] = &sessionRow{row: row, at: now}
	b.signalLocked(before)
	b.mu.Unlock()
}

// UsePage keeps the levels, the level of each id and the secret origins of each id from home.
func (b *Book) UsePage(p agent.AgentAccountsPage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	before := b.reportLocked()
	if CheckLevels(p.Levels) == nil {
		b.levels = agent.AgentLimitLevels{WarnAt: p.Levels.WarnAt, HighAt: p.Levels.HighAt}
	}
	b.home = map[string]agent.AgentLimitLevel{}
	b.secrets = map[string][]agent.AgentAccountOrigin{}
	for _, a := range p.Accounts {
		b.home[a.ID] = a.Level
		for _, o := range a.Origins {
			if o.Kind == agent.OriginSecret {
				b.secrets[a.ID] = append(b.secrets[a.ID], o)
			}
		}
	}
	b.signalLocked(before)
}

// Report gives the snapshot of this machine: at most 100 rows, the newest first.
func (b *Book) Report() agent.AgentAccountReport {
	b.mu.Lock()
	defer b.mu.Unlock()
	return agent.AgentAccountReport{Machine: b.machine, Accounts: b.reportLocked(), At: b.clock().UTC()}
}

// Changed gives one signal after each change of the snapshot.
func (b *Book) Changed() <-chan struct{} { return b.changed }

// LoginAccount gives the account id of the login harness/home on this machine.
func (b *Book) LoginAccount(harness, home string) (id string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.rows[Login{Harness: harness, Home: home}.key()]
	if r == nil || r.row == nil || r.row.ID == "" {
		return "", false
	}
	return r.row.ID, true
}

// relist reads the logins of the visor. On an error the book keeps the last list.
func (b *Book) relist(ctx context.Context) {
	list, err := b.logins.Logins(ctx)
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil && len(list) == 0 {
		b.log.WarnContext(ctx, "list the harness logins", "err", b.scrub.line(err.Error()))
		b.stale = true
		return
	}
	b.listed, b.listedAt, b.stale = list, now, false
}

// wantedLocked gives the ready logins, plus the user login of each separate harness that a live
// Orca or cli session uses.
func (b *Book) wantedLocked() []Login {
	var out []Login
	seen := map[string]bool{}
	add := func(l Login) {
		if !seen[l.key()] {
			seen[l.key()] = true
			out = append(out, l)
		}
	}
	for _, l := range b.listed {
		if l.Ready {
			add(l)
		}
	}
	if b.sessions == nil {
		return out
	}
	live := map[string]bool{}
	for _, s := range b.sessions.All() {
		if (s.Runtime == agent.RuntimeOrca || s.Runtime == agent.RuntimeCLI) && !s.Closed {
			live[s.Harness] = true
		}
	}
	for _, l := range b.listed {
		if l.Ready && l.Home != agent.OriginHomeUser && live[l.Harness] {
			add(Login{Harness: l.Harness, Base: l.Base, Home: agent.OriginHomeUser, Ready: true})
		}
	}
	return out
}

// prune drops the logins that are not wanted and the old session rows.
func (b *Book) prune() {
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	before := b.reportLocked()
	keep := map[string]bool{}
	for _, l := range b.wantedLocked() {
		keep[l.key()] = true
	}
	for k := range b.rows {
		if !keep[k] {
			delete(b.rows, k)
		}
	}
	for id, s := range b.tokens {
		if now.Sub(s.at) >= sessionKeep {
			delete(b.tokens, id)
		}
	}
	b.signalLocked(before)
}

// dueLocked tells whether a login needs a read now.
func (b *Book) dueLocked(r *loginState, now time.Time) bool {
	if r == nil {
		return true
	}
	var home agent.AgentLimitLevel
	if r.row != nil {
		home = b.home[r.row.ID]
	}
	return due(r.row, r.readAt, home, now)
}

// due tells whether an account needs a read now: each PollEvery, each WarnEvery at Warn or higher (home is the
// level on the last home page), and once after the reset of a window at Warn or higher.
func due(row *agent.AgentAccount, readAt time.Time, home agent.AgentLimitLevel, now time.Time) bool {
	if readAt.IsZero() {
		return true
	}
	every := PollEvery
	if row != nil && atWarn(cmp.Or(home, row.Level)) {
		every = WarnEvery
	}
	if !now.Before(readAt.Add(every)) {
		return true
	}
	if row == nil || row.Limits == nil {
		return false
	}
	for _, w := range row.Limits.Windows {
		if w.ResetsAt == nil || !atWarn(w.Level) {
			continue
		}
		at := w.ResetsAt.Add(afterReset)
		if !now.Before(at) && readAt.Before(at) {
			return true
		}
	}
	return false
}

// read reads the logins, at most readsAtOnce at the same time.
func (b *Book) read(ctx context.Context, logins []Login) {
	sem := make(chan struct{}, readsAtOnce)
	var wg sync.WaitGroup
	for _, l := range logins {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			a, err := b.logins.Read(ctx, l)
			if err != nil {
				b.log.DebugContext(ctx, "read an agent account", "harness", l.Harness, "home", l.Home, "err", b.scrub.line(err.Error()))
			}
			b.set(l, a, err, agent.AgentSourceProbe, false)
		})
	}
	wg.Wait()
}

// set keeps the row of one read of the login l. cached: the account is the visor cache, and its
// read time is the read time of the login.
func (b *Book) set(l Login, a agentwire.Account, err error, src agent.AgentAccountSource, cached bool) {
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.rows[l.key()]
	if r == nil {
		r = &loginState{login: l}
	}
	if a.ID == "" {
		if r.row != nil {
			a.ID = r.row.ID
		} else {
			a.ID = fallbackID(b.machine, l)
		}
	}
	if a.Harness == "" {
		a.Harness = agentwire.Harness(l.base())
	}
	origin := []agent.AgentAccountOrigin{{Kind: agent.OriginLogin, Machine: b.machine, Home: l.Home}}
	row, ok := toRow(a, err, r.row, origin, b.machine, src, b.levels, now, b.scrub)
	if !ok {
		return
	}
	readAt := now
	if cached {
		readAt = a.ReadAt
	}
	before := b.reportLocked()
	r.row, r.readAt = &row, readAt
	b.rows[l.key()] = r
	b.signalLocked(before)
}

// reportLocked gives the rows of the snapshot. A token row needs a secret origin from home.
func (b *Book) reportLocked() []agent.AgentAccount {
	byID := map[string]agent.AgentAccount{}
	add := func(row agent.AgentAccount) {
		row = withLevels(row, b.levels)
		old, ok := byID[row.ID]
		if !ok {
			byID[row.ID] = row
			return
		}
		origins := append(slices.Clone(old.Origins), row.Origins...)
		if row.ReadAt.After(old.ReadAt) {
			old = row
		}
		old.Origins = uniqueOrigins(origins)
		byID[row.ID] = old
	}
	for _, r := range b.rows {
		if r.row != nil {
			add(*r.row)
		}
	}
	for id, s := range b.tokens {
		if o := b.secrets[id]; len(o) > 0 {
			row := s.row
			row.Origins = slices.Clone(o)
			add(row)
		}
	}
	out := make([]agent.AgentAccount, 0, len(byID))
	for _, row := range byID {
		out = append(out, row)
	}
	slices.SortFunc(out, func(x, y agent.AgentAccount) int {
		return cmp.Or(y.ReadAt.Compare(x.ReadAt), cmp.Compare(x.ID, y.ID))
	})
	if len(out) > maxReport {
		out = out[:maxReport]
	}
	return out
}

func uniqueOrigins(in []agent.AgentAccountOrigin) []agent.AgentAccountOrigin {
	out := make([]agent.AgentAccountOrigin, 0, len(in))
	for _, o := range in {
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// signalLocked sends one signal on Changed when the snapshot is not before.
func (b *Book) signalLocked(before []agent.AgentAccount) {
	if reflect.DeepEqual(before, b.reportLocked()) {
		return
	}
	for _, c := range append([]chan struct{}{b.changed}, b.watchers...) {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}
