package pace

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

const (
	stateVersion = 1
	rowActor     = "pace"
	rowVia       = "daemon"
	every        = time.Minute
)

// Accounts gives the agent accounts of home and the use history of their windows (*agentaccount.Ledger).
type Accounts interface {
	Page() wire.AgentAccountsPage
	ReachAt(account, ref string, target float64) *time.Time
}

// Events takes the pace.* rows (*capture.Writer).
type Events interface {
	AddFor(ctx context.Context, s wire.DaemonSession, d wire.EventDraft)
}

type BookOptions struct {
	Settings  *Store
	Accounts  Accounts
	Events    Events
	StatePath string // <data>/pace-state.json
	Machine   func() string
	Clock     func() time.Time
	Log       *slog.Logger
}

// bookState is the file StatePath on home: the last state of each account. It keeps the hysteresis and the
// time of each change over a restart.
type bookState struct {
	Version int                  `json:"version"`
	Last    map[string]lastState `json:"last"`
}

type lastState struct {
	State  wire.PaceLevel `json:"state"`
	Window string         `json:"window,omitempty"`
	Since  time.Time      `json:"since"`
}

// Book computes the pace of each agent account of the group. Home keeps the settings and the last states.
type Book struct {
	settings *Store
	accounts Accounts
	events   Events
	path     string
	machine  func() string
	clock    func() time.Time
	log      *slog.Logger
	// group tells if this machine is home. NewRoutes sets it.
	group    agentaccount.Group
	watchers []chan struct{}

	mu     sync.Mutex
	last   map[string]lastState      // by account id
	states map[string]wire.PaceState // the last evaluation, by account id
}

// NewBook reads the state file. Only a write error of a new file is an error. After a change of the settings,
// the store signals the watchers.
func NewBook(o BookOptions) (*Book, error) {
	b := &Book{settings: o.Settings, accounts: o.Accounts, events: o.Events, path: o.StatePath, machine: o.Machine, clock: o.Clock, log: o.Log,
		states: map[string]wire.PaceState{}}
	if b.clock == nil {
		b.clock = time.Now
	}
	if b.machine == nil {
		b.machine = func() string { return "" }
	}
	if b.log == nil {
		b.log = slog.Default()
	}
	if b.settings != nil {
		b.settings.OnChange = b.signal
	}
	var found bool
	if b.last, found = loadLast(b.path, b.log); !found {
		if err := b.save(b.last); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// loadLast reads the state file. found is false for a missing file. A bad file gives a warning and an empty state.
func loadLast(path string, log *slog.Logger) (last map[string]lastState, found bool) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]lastState{}, false
	}
	if err != nil {
		log.Warn("pace: cannot read the state file; it starts empty", "path", path, "err", err)
		return map[string]lastState{}, true
	}
	st := bookState{}
	if err := json.Unmarshal(data, &st); err != nil {
		log.Warn("pace: the state file is not valid; it starts empty", "path", path, "err", err)
		return map[string]lastState{}, true
	}
	if st.Last == nil {
		st.Last = map[string]lastState{}
	}
	return st.Last, true
}

func (b *Book) save(last map[string]lastState) error {
	return config.WriteJSON(b.path, bookState{Version: stateVersion, Last: last})
}

// Page evaluates each account now. It keeps the new states, writes the pace.changed rows and gives the page.
// account filters the accounts to one id.
func (b *Book) Page(account string) wire.PacePage {
	page := b.evaluate()
	if account != "" {
		page.Accounts = slices.DeleteFunc(slices.Clone(page.Accounts), func(st wire.PaceState) bool { return st.Account != account })
	}
	return page
}

// State gives the account as the last evaluation saw it. It evaluates nothing.
func (b *Book) State(account string) (wire.PaceState, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.states[account]
	return st, ok
}

// Settings gives the settings of the store, or the defaults with no store.
func (b *Book) Settings() wire.PaceSettings {
	if b.settings == nil {
		return wire.DefaultPaceSettings()
	}
	return b.settings.Get()
}

// Hold gives why the new automatic starts of an account wait for a kind of work. It evaluates the account now.
// account is the id of the account, or the defined account id that it matches (the account of a conductor run).
func (b *Book) Hold(account string, work wire.PaceWork) (wire.PaceHold, bool) {
	page := b.evaluate()
	i := slices.IndexFunc(page.Accounts, func(st wire.PaceState) bool { return st.Account == account })
	if i < 0 {
		i = slices.IndexFunc(page.Accounts, func(st wire.PaceState) bool { return st.Defined == account })
	}
	if i < 0 {
		return wire.PaceHold{}, false
	}
	return HoldOf(page.Accounts[i], page.Settings, work)
}

// Watch gives a channel that gets a signal at each change of a state or of the settings. The second value stops the watch.
func (b *Book) Watch() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	b.watchers = append(b.watchers, ch)
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.watchers = slices.DeleteFunc(b.watchers, func(c chan struct{}) bool { return c == ch })
	}
}

func (b *Book) signal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.watchers {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// Run evaluates each minute. On a member it does nothing: home keeps the pace.
func (b *Book) Run(ctx context.Context) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		b.evaluate()
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// isHome is true without a group, with a cloud home, or when this machine is the home of the group. It is the
// rule of the home routes.
func (b *Book) isHome() bool {
	if b.group == nil {
		return true
	}
	g, ok := b.group.Snapshot()
	return !ok || g.Cloud != nil || g.Home == "" || g.Home == b.group.Self().Machine
}

// changedPayload is the pace.changed payload.
type changedPayload struct {
	Account     string         `json:"account"`
	Harness     string         `json:"harness"`
	Plan        string         `json:"plan,omitempty"`
	From        wire.PaceLevel `json:"from"`
	To          wire.PaceLevel `json:"to"`
	Window      string         `json:"window,omitempty"`
	UsedPercent *float64       `json:"usedPercent,omitempty"`
	Line        *float64       `json:"line,omitempty"`
	Until       *time.Time     `json:"until,omitempty"`
}

// evaluate computes the page of all accounts at now. It keeps the new states and their times in the state file.
// A change of state signals the watchers; a change between two paced states also writes a pace.changed row.
// On a member it gives an empty page.
func (b *Book) evaluate() wire.PacePage {
	now := b.clock()
	page := wire.PacePage{Settings: wire.DefaultPaceSettings(), Accounts: []wire.PaceState{}, Home: b.machine(), At: now.UTC()}
	if !b.isHome() || b.accounts == nil {
		return page
	}
	if b.settings != nil {
		page.Settings = b.settings.Get()
	}
	accounts := b.accounts.Page().Accounts
	b.mu.Lock()
	last := maps.Clone(b.last)
	b.mu.Unlock()
	live, rows, states := map[string]bool{}, []wire.EventDraft{}, map[string]wire.PaceState{}
	dirty, moved := false, false
	for _, a := range accounts {
		live[a.ID] = true
		prev, had := last[a.ID]
		st := Account(a, page.Settings, prev.State, b.accounts.ReachAt, now)
		since := now
		if had && prev.State == st.State {
			since = prev.Since
		}
		if cur := (lastState{State: st.State, Window: st.Worst, Since: since}); !had || cur != prev {
			last[a.ID], dirty = cur, true
			if had && prev.State != st.State {
				moved = true
				if paced(prev.State) && paced(st.State) {
					rows = append(rows, changedRow(st, prev.State, now))
				}
			}
		}
		since = last[a.ID].Since
		st.Since = &since
		states[a.ID] = st
		page.Accounts = append(page.Accounts, st)
	}
	for id := range last {
		if !live[id] {
			delete(last, id)
			dirty = true
		}
	}
	if dirty {
		if err := b.save(last); err != nil {
			b.log.Warn("pace: cannot save the state", "err", err)
		}
	}
	b.mu.Lock()
	b.last, b.states = last, states
	b.mu.Unlock()
	if moved {
		b.signal()
	}
	slices.SortFunc(page.Accounts, func(x, y wire.PaceState) int {
		return cmp.Or(cmp.Compare(y.State.Rank(), x.State.Rank()), cmp.Compare(x.Harness, y.Harness), cmp.Compare(x.Account, y.Account))
	})
	if b.events != nil {
		for _, d := range rows {
			b.events.AddFor(context.Background(), wire.DaemonSession{}, d)
		}
	}
	return page
}

// paced is true for the states between which home writes pace.changed.
func paced(l wire.PaceLevel) bool {
	return l == wire.PaceOnPace || l.HoldsStarts()
}

// changedRow gives the pace.changed row of an account that goes from `from` to its state now.
func changedRow(st wire.PaceState, from wire.PaceLevel, now time.Time) wire.EventDraft {
	p := changedPayload{Account: st.Account, Harness: st.Harness, Plan: st.Plan, From: from, To: st.State, Window: st.Worst, Until: st.Until}
	if st.Worst != "" {
		p.UsedPercent, p.Line = &st.Used, &st.Line
	}
	return wire.EventDraft{
		ID: "pace:" + st.Account + ":" + string(st.State) + ":" + strconv.FormatInt(now.Unix(), 10),
		At: now.UTC(), Kind: wire.KindPaceChanged, ActorType: wire.ActorSystem, Actor: rowActor, Via: rowVia,
		Summary: summary(st), Payload: payload(p),
	}
}

// summary gives the text of a pace.changed row. It holds no email, no token and no vendor account id.
func summary(st wire.PaceState) string {
	name := accountName(st)
	if st.Worst == "" {
		return name + ": " + string(st.State)
	}
	return fmt.Sprintf("%s: %s, %s window at %s%% (line %s%%)", name, st.State,
		agentaccount.WindowName(agentaccount.RefWindow(st.Worst)), num(st.Used), num(st.Line))
}

func payload(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
