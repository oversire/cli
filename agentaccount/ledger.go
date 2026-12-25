package agentaccount

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/wire"
)

// snapshotKeep is how long home keeps the rows of a machine that sends nothing, and an ack of an account that is gone.
const snapshotKeep = 7 * 24 * time.Hour

// Events takes the limits.* rows (*capture.Writer).
type Events interface {
	AddFor(ctx context.Context, s wire.DaemonSession, d wire.EventDraft)
}

// Doer sends an HTTP request (*http.Client).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

type LedgerOptions struct {
	Path    string          // <data>/agent-accounts.json
	Machine func() string   // this machine
	Members func() []string // the machines of the group; nil without a group
	Events  Events
	HTTP    Doer
	Clock   func() time.Time
	Log     *slog.Logger
}

// DefinedSource gives the defined accounts and the links to them (*Defs).
type DefinedSource interface {
	List() ([]wire.AgentAccountView, error)
	Links() map[string]string
}

// Ledger is the list of the agent accounts on home: the merged rows, the levels, the acks and the use history.
type Ledger struct {
	path    string
	machine func() string
	members func() []string
	events  Events
	http    Doer
	clock   func() time.Time
	log     *slog.Logger

	defined DefinedSource

	mu       sync.Mutex
	st       state
	accounts []wire.AgentAccount // merged, sorted by level rank, harness and id
}

// OpenLedger reads the file at o.Path. Only a write error of a new file is an error.
func OpenLedger(o LedgerOptions) (*Ledger, error) {
	l := &Ledger{
		path:    o.Path,
		machine: o.Machine,
		members: o.Members,
		events:  o.Events,
		http:    o.HTTP,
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
	if l.http == nil {
		l.http = &http.Client{Timeout: 20 * time.Second}
	}
	if l.log == nil {
		l.log = slog.Default()
	}
	st, found := loadState(l.path, l.log)
	l.st = st
	l.rebuild(l.clock())
	if !found {
		if err := l.saveLocked(); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// Merge replaces the snapshot of r.Machine, merges all rows and writes the rows of the crossed levels.
func (l *Ledger) Merge(ctx context.Context, r wire.AgentAccountReport) (wire.AgentAccountsPage, error) {
	r.Accounts = slices.Clone(r.Accounts)
	l.mu.Lock()
	now := l.clock()
	l.st.Machines[r.Machine] = snapshot{Report: r, SeenAt: now}
	l.dropMachines(now)
	rows, err := l.apply(now)
	page := l.pageLocked()
	l.mu.Unlock()
	l.emit(ctx, rows)
	return page, err
}

// SetSecrets replaces the rows of the token secrets on home, then merges as Merge does.
func (l *Ledger) SetSecrets(ctx context.Context, rows []wire.AgentAccount) {
	l.mu.Lock()
	l.st.Secrets = append([]wire.AgentAccount{}, rows...)
	events, err := l.apply(l.clock())
	l.mu.Unlock()
	l.emit(ctx, events)
	if err != nil {
		l.log.Warn("agentaccount: cannot save the secret accounts", "err", err)
	}
}

// SetDefined sets the source of the defined accounts. Call it before the first Page.
func (l *Ledger) SetDefined(d DefinedSource) { l.defined = d }

// Page gives the accounts, the acks that still hold, the levels, the home and the defined accounts.
func (l *Ledger) Page() wire.AgentAccountsPage {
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
func (l *Ledger) Observed() []wire.AgentAccount {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.accounts)
}

// Defined gives the defined account that the observed account links to (events.AccountLinks).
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

// UsageVersion gives a hash of the links to the defined accounts (events.UsageVersioner). A new link makes the kept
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

func (l *Ledger) pageLocked() wire.AgentAccountsPage {
	return wire.AgentAccountsPage{
		Accounts: append([]wire.AgentAccount{}, l.accounts...),
		Acks:     append([]wire.AgentAccountAck{}, l.st.Acks...),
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

// apply merges the rows again, finds the crossings and saves. It gives the rows to emit after the unlock.
func (l *Ledger) apply(now time.Time) ([]wire.EventDraft, error) {
	l.rebuild(now)
	rows := l.crossings(now)
	return rows, l.saveLocked()
}

func (l *Ledger) saveLocked() error {
	if err := l.st.save(l.path); err != nil {
		return fmt.Errorf("agentaccount: cannot save the ledger: %w", err)
	}
	return nil
}

func (l *Ledger) emit(ctx context.Context, rows []wire.EventDraft) {
	if l.events == nil {
		return
	}
	for _, d := range rows {
		l.events.AddFor(ctx, wire.DaemonSession{}, d)
	}
}

// rebuild groups the rows of the snapshots and the secrets by id, sets the levels, adds the history samples
// and sets fullAt.
func (l *Ledger) rebuild(now time.Time) {
	byID := map[string][]wire.AgentAccount{}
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
	accounts := make([]wire.AgentAccount, 0, len(byID))
	for _, rows := range byID {
		accounts = append(accounts, l.mergeRows(rows, now, used))
	}
	maps.DeleteFunc(l.st.History, func(k string, _ window) bool { return !used[k] })
	accounts = foldZAI(accounts)
	slices.SortFunc(accounts, func(a, b wire.AgentAccount) int {
		return cmp.Or(cmp.Compare(b.Level.Rank(), a.Level.Rank()), cmp.Compare(a.Harness, b.Harness), cmp.Compare(a.ID, b.ID))
	})
	l.accounts = accounts
}

// mergeRows merges the rows of one id. used gets the history keys of the windows.
func (l *Ledger) mergeRows(rows []wire.AgentAccount, now time.Time, used map[string]bool) wire.AgentAccount {
	slices.SortStableFunc(rows, func(a, b wire.AgentAccount) int { return a.ReadAt.Compare(b.ReadAt) })
	newest := rows[len(rows)-1]
	acc := wire.AgentAccount{
		ID:       newest.ID,
		Harness:  newest.Harness,
		Login:    wire.AgentLoginUnknown,
		Origins:  []wire.AgentAccountOrigin{},
		Machines: []string{},
		Level:    wire.AgentLevelUnknown,
		ReadAt:   newest.ReadAt,
		Source:   newest.Source,
		Error:    newest.Error,
	}
	var limits *wire.AgentAccount
	for i, r := range rows {
		if r.Plan != "" {
			acc.Plan = r.Plan
		}
		if r.Login != "" && r.Login != wire.AgentLoginUnknown {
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
		if atWarn(w.Level) && w.Level != wire.AgentLevelReached {
			w.FullAt = FullAt(h.Samples, w.ResetsAt, now)
		}
	}
	acc.Limits = &wire.AgentLimits{Rejected: limits.Limits.Rejected, Windows: windows}
	acc.Level = level
	return acc
}

func compareOrigins(a, b wire.AgentAccountOrigin) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Machine, b.Machine), cmp.Compare(a.Home, b.Home),
		cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Key, b.Key))
}

// windows gives the windows of a, or one window "rejected" for a refused call with no window.
func (l *Ledger) windows(a wire.AgentAccount) []wire.AgentLimitWindow {
	if rejectedOnly(a) {
		c := l.st.Crossings[historyKey(a.ID, rejectedRef)]
		return []wire.AgentLimitWindow{{Key: rejectedRef, Level: wire.AgentLevelReached, ResetsAt: c.FirstRejected}}
	}
	if a.Limits == nil {
		return nil
	}
	return a.Limits.Windows
}

func rejectedOnly(a wire.AgentAccount) bool {
	return a.Limits != nil && a.Limits.Rejected && len(a.Limits.Windows) == 0
}

// crossings compares each window with its kept crossing. It gives the limits.warned, limits.reached and
// limits.reset rows, and drops the acks that no longer hold.
func (l *Ledger) crossings(now time.Time) []wire.EventDraft {
	var rows []wire.EventDraft
	live := map[string]bool{}
	present := map[string]bool{}
	for _, a := range l.accounts {
		present[a.ID] = true
		if rejectedOnly(a) {
			key := historyKey(a.ID, rejectedRef)
			if c := l.st.Crossings[key]; c.FirstRejected == nil {
				at := cmp.Or(a.ReadAt, now).UTC()
				l.st.Crossings[key] = crossing{ResetsAt: &at, Level: wire.AgentLevelOK, FirstRejected: &at}
			}
		}
		for _, w := range l.windows(a) {
			ref := w.Ref()
			key := historyKey(a.ID, ref)
			live[key] = true
			c, had := l.st.Crossings[key]
			switch {
			case !had:
				c = crossing{ResetsAt: w.ResetsAt, Level: wire.AgentLevelOK, FirstRejected: c.FirstRejected}
			case c.ResetsAt != nil && w.ResetsAt != nil && w.ResetsAt.Sub(*c.ResetsAt) > resetSlack:
				if atWarn(c.Level) {
					rows = append(rows, systemRow(eventID(a.ID, ref, c.ResetsAt, "reset"), wire.KindLimitsReset,
						summary(wire.KindLimitsReset, a, w, c.Level),
						resetPayload{Account: a.ID, Harness: a.Harness, Plan: a.Plan, Window: ref, From: c.Level, ResetsAt: c.ResetsAt}, now))
				}
				c = crossing{ResetsAt: w.ResetsAt, Level: wire.AgentLevelOK}
			case c.ResetsAt == nil && w.ResetsAt != nil:
				c.ResetsAt = w.ResetsAt
			}
			l.st.Acks = slices.DeleteFunc(l.st.Acks, func(k wire.AgentAccountAck) bool {
				return k.Account == a.ID && k.Window == ref && k.ResetsAt != nil && w.ResetsAt != nil && w.ResetsAt.Sub(*k.ResetsAt) > resetSlack
			})
			if atWarn(w.Level) && w.Level.Rank() > c.Level.Rank() {
				rows = append(rows, levelRow(a, w, c.ResetsAt, now))
				l.st.Acks = slices.DeleteFunc(l.st.Acks, func(k wire.AgentAccountAck) bool {
					return k.Account == a.ID && k.Window == ref && k.Level.Rank() < w.Level.Rank()
				})
				c.Level = w.Level
			}
			l.st.Crossings[key] = c
		}
	}
	maps.DeleteFunc(l.st.Crossings, func(k string, _ crossing) bool { return !live[k] })
	l.st.Acks = slices.DeleteFunc(l.st.Acks, func(k wire.AgentAccountAck) bool {
		if present[k.Account] {
			return !live[historyKey(k.Account, k.Window)]
		}
		return now.Sub(k.At) > snapshotKeep // an account that is gone, or not reported yet after a home move
	})
	return rows
}

// levelRow gives the limits.warned or limits.reached row of a window that crossed a level.
func levelRow(a wire.AgentAccount, w wire.AgentLimitWindow, keptReset *time.Time, now time.Time) wire.EventDraft {
	ref := w.Ref()
	id := eventID(a.ID, ref, keptReset, string(w.Level))
	if w.Level != wire.AgentLevelReached {
		return systemRow(id, wire.KindLimitsWarned, summary(wire.KindLimitsWarned, a, w, w.Level), warnedPayload{
			Account: a.ID, Harness: a.Harness, Plan: a.Plan, Window: ref, Level: w.Level,
			UsedPercent: w.UsedPercent, ResetsAt: w.ResetsAt, FullAt: w.FullAt,
		}, now)
	}
	p := reachedPayload{Account: a.ID, Harness: a.Harness, Plan: a.Plan, Window: ref, ResetsAt: w.ResetsAt, Rejected: a.Limits.Rejected}
	if ref != rejectedRef {
		p.UsedPercent = &w.UsedPercent
	}
	return systemRow(id, wire.KindLimitsReached, summary(wire.KindLimitsReached, a, w, w.Level), p, now)
}
