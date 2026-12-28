package agentaccount

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
)

// snapshotKeep is how long home keeps the rows of a machine that sends nothing, and an ack of an account that is gone.
const snapshotKeep = 7 * 24 * time.Hour

// Rows takes the limits.* and account.* rows (*session.Writer).
type Rows interface {
	Add(ctx context.Context, d event.Draft)
}

type LedgerOptions struct {
	DB      *store.DB       // core.db
	Machine func() string   // this machine
	Members func() []string // the machines of the group; nil without a group
	Events  Rows
	Remote  fleet.Remote // the calls of TakeHome; the calls need a time limit
	Clock   func() time.Time
	Log     *slog.Logger
}

// DefinedSource gives the defined accounts and the links to them (*Defs).
type DefinedSource interface {
	List() ([]agent.AgentAccountView, error)
	Links() map[string]string
}

// Ledger is the list of the agent accounts on home: the merged rows, the levels, the acks and the use history.
type Ledger struct {
	docs    stateDocs
	machine func() string
	members func() []string
	events  Rows
	remote  fleet.Remote
	clock   func() time.Time
	log     *slog.Logger

	defined DefinedSource

	saving   sync.Mutex // held for a write of docs. A read of the ledger never waits for it.
	mu       sync.Mutex
	st       state
	accounts []agent.AgentAccount // merged, sorted by level rank, harness and id
}

// OpenLedger reads the ledger of o.DB. A bad ledger is not an error; it starts empty.
func OpenLedger(ctx context.Context, o LedgerOptions) (*Ledger, error) {
	l := &Ledger{
		docs:    stateDocs{db: o.DB},
		machine: o.Machine,
		members: o.Members,
		events:  o.Events,
		remote:  o.Remote,
		clock:   o.Clock,
		log:     o.Log,
	}
	if l.clock == nil {
		l.clock = time.Now
	}
	if l.machine == nil {
		l.machine = func() string { return "" }
	}
	if l.members == nil {
		l.members = func() []string { return nil }
	}
	if l.log == nil {
		l.log = slog.Default()
	}
	st, found, err := l.docs.load(ctx, l.log)
	if err != nil {
		return nil, err
	}
	l.st = st
	l.rebuild(l.clock())
	if !found {
		if err := l.save(ctx); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// Merge replaces the snapshot of r.Machine, merges all rows and writes the rows of the crossed levels.
func (l *Ledger) Merge(ctx context.Context, r agent.AgentAccountReport) (agent.AgentAccountsPage, error) {
	r.Accounts = slices.Clone(r.Accounts)
	l.mu.Lock()
	now := l.clock()
	l.st.Machines[r.Machine] = snapshot{Report: r, SeenAt: now}
	l.dropMachines(now)
	rows := l.apply(now)
	page := l.pageLocked()
	l.mu.Unlock()
	err := l.save(ctx)
	l.emit(ctx, rows)
	return page, err
}

// SetSecrets replaces the rows of the token secrets on home, then merges as Merge does.
func (l *Ledger) SetSecrets(ctx context.Context, rows []agent.AgentAccount) {
	l.mu.Lock()
	l.st.Secrets = append([]agent.AgentAccount{}, rows...)
	events := l.apply(l.clock())
	l.mu.Unlock()
	err := l.save(ctx)
	l.emit(ctx, events)
	if err != nil {
		l.log.WarnContext(ctx, "agentaccount: cannot save the secret accounts", "err", err)
	}
}

// SetDefined sets the source of the defined accounts. Call it before the first Page.
func (l *Ledger) SetDefined(d DefinedSource) { l.defined = d }

// Page gives the accounts, the acks that still hold, the levels, the home and the defined accounts.
func (l *Ledger) Page() agent.AgentAccountsPage {
	l.mu.Lock()
	page := l.pageLocked()
	l.mu.Unlock()
	if l.defined == nil {
		return page
	}
	views, err := l.defined.List()
	if err != nil {
		l.log.Warn("agentaccount: cannot read the defined accounts", "err", err)
		return page
	}
	page.Defined = views
	for i, a := range page.Accounts {
		for _, v := range views {
			if slices.Contains(v.Observed, a.ID) {
				page.Accounts[i].Defined = v.Def.ID
			}
		}
	}
	return page
}

// Observed gives the merged accounts, with no link to a defined account.
func (l *Ledger) Observed() []agent.AgentAccount {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.accounts)
}

// Defined gives the defined account that the observed account links to (usage.AccountLinks).
func (l *Ledger) Defined(observed string) (string, bool) {
	if l.defined == nil {
		return "", false
	}
	id, ok := l.defined.Links()[observed]
	return id, ok
}

// ReachAt estimates when the use of a window reaches target percent, from the kept history of the window (history.ReachAt).
func (l *Ledger) ReachAt(account, ref string, target float64) *time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.st.History[historyKey(account, ref)]
	return ReachAt(h.Samples, target, h.ResetsAt, l.clock())
}

// UsageVersion gives a hash of the links to the defined accounts (usage.UsageVersioner). A new link makes the kept
// usage answers old.
func (l *Ledger) UsageVersion() string {
	if l.defined == nil {
		return ""
	}
	links := l.defined.Links()
	h := fnv.New64a()
	for _, id := range slices.Sorted(maps.Keys(links)) {
		fmt.Fprintf(h, "%s\x00%s\x00", id, links[id])
	}
	return strconv.FormatUint(h.Sum64(), 16)
}

func (l *Ledger) pageLocked() agent.AgentAccountsPage {
	return agent.AgentAccountsPage{
		Accounts: append([]agent.AgentAccount{}, l.accounts...),
		Acks:     append([]agent.AgentAccountAck{}, l.st.Acks...),
		Levels:   l.st.Levels,
		Home:     l.machine(),
	}
}

// dropMachines removes the snapshots of machines that left the group or sent nothing for 7 days. It keeps this machine.
func (l *Ledger) dropMachines(now time.Time) {
	self, members := l.machine(), l.members()
	maps.DeleteFunc(l.st.Machines, func(name string, s snapshot) bool {
		return name != self && (!slices.Contains(members, name) || now.Sub(s.SeenAt) > snapshotKeep)
	})
}

// apply merges the rows again and finds the crossings. It gives the rows to emit after the save. The caller holds mu.
func (l *Ledger) apply(now time.Time) []event.Draft {
	l.rebuild(now)
	return l.crossings(now)
}

// save writes the state of this moment. It ends also when the caller stops the wait: the list in memory has the
// change. The caller does not hold mu.
func (l *Ledger) save(ctx context.Context) error {
	l.saving.Lock()
	defer l.saving.Unlock()
	l.mu.Lock()
	next, err := l.st.documents()
	l.mu.Unlock()
	if err == nil {
		err = l.docs.save(context.WithoutCancel(ctx), next)
	}
	if err != nil {
		return fmt.Errorf("agentaccount: cannot save the ledger: %w", err)
	}
	return nil
}

func (l *Ledger) emit(ctx context.Context, rows []event.Draft) {
	if l.events == nil {
		return
	}
	for _, d := range rows {
		l.events.Add(ctx, d)
	}
}

// rebuild groups the rows of the snapshots and the secrets by id, sets the levels, adds the history samples
// and sets fullAt.
func (l *Ledger) rebuild(now time.Time) {
	byID := map[string][]agent.AgentAccount{}
	for _, name := range slices.Sorted(maps.Keys(l.st.Machines)) {
		for _, a := range l.st.Machines[name].Report.Accounts {
			if a.ID != "" {
				byID[a.ID] = append(byID[a.ID], a)
			}
		}
	}
	for _, a := range l.st.Secrets {
		if a.ID != "" {
			byID[a.ID] = append(byID[a.ID], a)
		}
	}
	used := map[string]bool{}
	accounts := make([]agent.AgentAccount, 0, len(byID))
	for _, rows := range byID {
		accounts = append(accounts, l.mergeRows(rows, now, used))
	}
	maps.DeleteFunc(l.st.History, func(k string, _ window) bool { return !used[k] })
	accounts = foldZAI(accounts)
	slices.SortFunc(accounts, func(a, b agent.AgentAccount) int {
		return cmp.Or(cmp.Compare(b.Level.Rank(), a.Level.Rank()), cmp.Compare(a.Harness, b.Harness), cmp.Compare(a.ID, b.ID))
	})
	l.accounts = accounts
}

// mergeRows merges the rows of one id. used gets the history keys of the windows.
func (l *Ledger) mergeRows(rows []agent.AgentAccount, now time.Time, used map[string]bool) agent.AgentAccount {
	slices.SortStableFunc(rows, func(a, b agent.AgentAccount) int { return a.ReadAt.Compare(b.ReadAt) })
	newest := rows[len(rows)-1]
	acc := agent.AgentAccount{
		ID:       newest.ID,
		Harness:  newest.Harness,
		Login:    agent.AgentLoginUnknown,
		Origins:  []agent.AgentAccountOrigin{},
		Machines: []string{},
		Level:    agent.AgentLevelUnknown,
		ReadAt:   newest.ReadAt,
		Source:   newest.Source,
		Error:    newest.Error,
	}
	var limits *agent.AgentAccount
	for i, r := range rows {
		if r.Plan != "" {
			acc.Plan = r.Plan
		}
		if r.Login != "" && r.Login != agent.AgentLoginUnknown {
			acc.Login = r.Login
		}
		if r.Limits != nil {
			limits = &rows[i]
		}
		for _, o := range r.Origins {
			if !slices.Contains(acc.Origins, o) {
				acc.Origins = append(acc.Origins, o)
			}
		}
		for _, m := range r.Machines {
			if !slices.Contains(acc.Machines, m) {
				acc.Machines = append(acc.Machines, m)
			}
		}
	}
	slices.SortFunc(acc.Origins, compareOrigins)
	slices.Sort(acc.Machines)
	if limits == nil {
		return acc
	}
	windows, level := AccountLevel(limits.Limits, l.st.Levels)
	for i := range windows {
		w := &windows[i]
		w.FullAt = nil
		if w.Below > 0 {
			continue
		}
		key := historyKey(acc.ID, w.Ref())
		used[key] = true
		h := l.st.History[key]
		h.add(sample{At: limits.ReadAt, Used: w.UsedPercent}, w.ResetsAt)
		l.st.History[key] = h
		if atWarn(w.Level) && w.Level != agent.AgentLevelReached {
			w.FullAt = FullAt(h.Samples, w.ResetsAt, now)
		}
	}
	acc.Limits = &agent.AgentLimits{Rejected: limits.Limits.Rejected, Windows: windows}
	acc.Level = level
	return acc
}

func compareOrigins(a, b agent.AgentAccountOrigin) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Machine, b.Machine), cmp.Compare(a.Home, b.Home),
		cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Key, b.Key))
}

// windows gives the windows of a, or one window "rejected" for a refused call with no window.
func (l *Ledger) windows(a agent.AgentAccount) []agent.AgentLimitWindow {
	if rejectedOnly(a) {
		c := l.st.Crossings[historyKey(a.ID, rejectedRef)]
		return []agent.AgentLimitWindow{{Key: rejectedRef, Level: agent.AgentLevelReached, ResetsAt: c.FirstRejected}}
	}
	if a.Limits == nil {
		return nil
	}
	return a.Limits.Windows
}

func rejectedOnly(a agent.AgentAccount) bool {
	return a.Limits != nil && a.Limits.Rejected && len(a.Limits.Windows) == 0
}

// crossings compares each window with its kept crossing. It gives the limits.warned, limits.reached and
// limits.reset rows, and drops the acks that no longer hold.
func (l *Ledger) crossings(now time.Time) []event.Draft {
	var rows []event.Draft
	live := map[string]bool{}
	present := map[string]bool{}
	for _, a := range l.accounts {
		present[a.ID] = true
		l.keepRejected(a, now)
		for _, w := range l.windows(a) {
			key := historyKey(a.ID, w.Ref())
			live[key] = true
			rows = append(rows, l.cross(key, a, w, now)...)
		}
	}
	maps.DeleteFunc(l.st.Crossings, func(k string, _ crossing) bool { return !live[k] })
	l.st.Acks = slices.DeleteFunc(l.st.Acks, func(k agent.AgentAccountAck) bool {
		if present[k.Account] {
			return !live[historyKey(k.Account, k.Window)]
		}
		return now.Sub(k.At) > snapshotKeep // an account that is gone, or not reported yet after a home move
	})
	return rows
}

// keepRejected keeps the time of the first refused call of an account with no window.
func (l *Ledger) keepRejected(a agent.AgentAccount, now time.Time) {
	if !rejectedOnly(a) {
		return
	}
	key := historyKey(a.ID, rejectedRef)
	if c := l.st.Crossings[key]; c.FirstRejected == nil {
		at := cmp.Or(a.ReadAt, now).UTC()
		l.st.Crossings[key] = crossing{ResetsAt: &at, Level: agent.AgentLevelOK, FirstRejected: &at}
	}
}

// cross compares one window with its kept crossing at key, and drops the acks of the window that no longer hold.
func (l *Ledger) cross(key string, a agent.AgentAccount, w agent.AgentLimitWindow, now time.Time) []event.Draft {
	ref := w.Ref()
	c, rows := l.kept(key, a, w, now)
	l.st.Acks = slices.DeleteFunc(l.st.Acks, func(k agent.AgentAccountAck) bool {
		return k.Account == a.ID && k.Window == ref && k.ResetsAt != nil && w.ResetsAt != nil && w.ResetsAt.Sub(*k.ResetsAt) > resetSlack
	})
	if atWarn(w.Level) && w.Level.Rank() > c.Level.Rank() {
		rows = append(rows, levelRow(a, w, c.ResetsAt, now))
		l.st.Acks = slices.DeleteFunc(l.st.Acks, func(k agent.AgentAccountAck) bool {
			return k.Account == a.ID && k.Window == ref && k.Level.Rank() < w.Level.Rank()
		})
		c.Level = w.Level
	}
	l.st.Crossings[key] = c
	return rows
}

// kept gives the kept crossing of a window, with a limits.reset row when the window started again.
func (l *Ledger) kept(key string, a agent.AgentAccount, w agent.AgentLimitWindow, now time.Time) (c crossing, rows []event.Draft) {
	ref := w.Ref()
	c, had := l.st.Crossings[key]
	switch {
	case !had:
		c = crossing{ResetsAt: w.ResetsAt, Level: agent.AgentLevelOK, FirstRejected: c.FirstRejected}
	case c.ResetsAt != nil && w.ResetsAt != nil && w.ResetsAt.Sub(*c.ResetsAt) > resetSlack:
		if atWarn(c.Level) {
			rows = append(rows, systemRow(eventID(a.ID, ref, c.ResetsAt, "reset"), agent.KindLimitsReset,
				summary(agent.KindLimitsReset, a, w, c.Level),
				resetPayload{Account: a.ID, Harness: a.Harness, Plan: a.Plan, Window: ref, From: c.Level, ResetsAt: c.ResetsAt}, now))
		}
		c = crossing{ResetsAt: w.ResetsAt, Level: agent.AgentLevelOK}
	case c.ResetsAt == nil && w.ResetsAt != nil:
		c.ResetsAt = w.ResetsAt
	}
	return c, rows
}

// levelRow gives the limits.warned or limits.reached row of a window that crossed a level.
func levelRow(a agent.AgentAccount, w agent.AgentLimitWindow, keptReset *time.Time, now time.Time) event.Draft {
	ref := w.Ref()
	id := eventID(a.ID, ref, keptReset, string(w.Level))
	if w.Level != agent.AgentLevelReached {
		return systemRow(id, agent.KindLimitsWarned, summary(agent.KindLimitsWarned, a, w, w.Level), warnedPayload{
			Account: a.ID, Harness: a.Harness, Plan: a.Plan, Window: ref, Level: w.Level,
			UsedPercent: w.UsedPercent, ResetsAt: w.ResetsAt, FullAt: w.FullAt,
		}, now)
	}
	p := reachedPayload{Account: a.ID, Harness: a.Harness, Plan: a.Plan, Window: ref, ResetsAt: w.ResetsAt, Rejected: a.Limits.Rejected}
	if ref != rejectedRef {
		p.UsedPercent = &w.UsedPercent
	}
	return systemRow(id, agent.KindLimitsReached, summary(agent.KindLimitsReached, a, w, w.Level), p, now)
}
