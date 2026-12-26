package pace

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/shellcmd"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
)

// Refused is the last tool call that the pace gate refused.
type Refused struct {
	Tool  string    `json:"tool"`
	Input string    `json:"input"` // at most 200 characters
	At    time.Time `json:"at"`
}

// Entry is one piece of automatic work that the gate paces: a session that OverSire started, or a subagent.
// ID is the book id of a session, the agent id of a Claude subagent, or the session id of an OpenCode session.
type Entry struct {
	ID           string    `json:"id"`
	Kind         EntryKind `json:"kind"`
	Harness      string    `json:"harness,omitempty"`
	Session      string    `json:"session,omitempty"` // the harness session id
	Parent       string    `json:"parent,omitempty"`  // the session of the conductor of a subagent
	Agent        string    `json:"agent,omitempty"`
	Book         string    `json:"book,omitempty"` // the book id of the session
	Key          string    `json:"key,omitempty"`  // the item key
	Group        string    `json:"group,omitempty"`
	Account      string    `json:"account,omitempty"` // the account that the caller gave with --account
	Registered   time.Time `json:"registered"`
	Seen         time.Time `json:"seen"`
	ParkRefusals int       `json:"parkRefusals,omitempty"`
	LastRefused  *Refused  `json:"lastRefused,omitempty"`
	// GatePark is when `oversire pace gate` last answered park. It goes when the stage is no more park.
	GatePark *time.Time `json:"gatePark,omitempty"`

	// Parked is set while the pace parks the entry, Until is its wake time and Woke its last wake (OVERSIRE-1148).
	Parked    *time.Time        `json:"parked,omitempty"`
	Woke      *time.Time        `json:"woke,omitempty"`
	Until     *time.Time        `json:"until,omitempty"`
	Continues int               `json:"continues,omitempty"`
	NoWork    int               `json:"noWork,omitempty"`
	Heads     map[string]string `json:"heads,omitempty"` // the last commit of each repo at the park
	NeedsYou  bool              `json:"needsYou,omitempty"`

	// stage is the stage at the last Entries. A park refusal counts while it is park.
	stage Stage
}

// parked tells if the pace parks the entry now: a park that no wake ended.
func (e *Entry) parked() bool { return e.Parked != nil && e.Woke == nil }

// Assessed is an entry with the pace of its account as the model sees it now.
type Assessed struct {
	Entry
	Stage                                    Stage
	Known                                    bool // the model knows the account
	Label, Window                            string
	State                                    PaceLevel
	UsedPercent, LinePercent, ReservePercent float64
	Until                                    *time.Time
	IDs                                      []string    // the ids that name the calls of the entry at the hook
	Runtime                                  string      // of the book session, or of the session of the parent
	Worker                                   WorkerState // of the worker record of a session entry; empty when there is no record
}

// SessionReader is the session book (session.Book).
type SessionReader interface {
	Get(id string) (session.DaemonSession, bool)
	ByHarness(harnessSession string) (session.DaemonSession, bool)
	All() []session.DaemonSession
}

// WorkerState is the state of a worker record, with the text of the worker engine.
type WorkerState string

// WorkerWorking is the state of a worker that did not report and did not stop.
const WorkerWorking WorkerState = "working"

// WorkerRecord is what the pace reads of a worker record.
type WorkerRecord struct {
	Session   string
	Harness   string
	Item      string // the item key
	State     WorkerState
	UpdatedAt time.Time
}

// WorkerLister gives the worker records.
type WorkerLister interface {
	List() ([]WorkerRecord, error)
}

// RunReader tells if the autopilot started a run of a runbook, and gives the item key of that run.
type RunReader interface {
	AutopilotItem(run string) (key string, ok bool)
}

// EntryTTL is the time after the last call that an entry of the registry goes away.
const EntryTTL = 24 * time.Hour

// bindWithin is the time between the PreToolUse of `oversire pace gate` and the Register of the same subagent.
const bindWithin = 30 * time.Second

type registryFile struct {
	Version int      `json:"version"`
	Entries []*Entry `json:"entries"`
}

type pendingBind struct {
	agent string
	at    time.Time
}

// Registry keeps the automatic work that asked the gate: sessions that OverSire started and their subagents.
// The daemon writes it to <data>/pace/registry.json.
type Registry struct {
	Log *slog.Logger

	path    string
	model   Reader
	book    SessionReader
	workers WorkerLister
	runs    RunReader
	clock   func() time.Time
	onBind  func(Bound) // the hook of the binds of the entries to the tickets of the conductor runs

	mu      sync.Mutex
	byID    map[string]*Entry
	pending map[string]pendingBind // by harness session: the last pace-gate call with an agent id
	watched []chan struct{}
}

// Bound is what the bind hook gets: an entry that names a ticket, and the verdict of the gate with its wake time.
// The verdict is empty at a bind.
type Bound struct {
	Entry
	Verdict string
	Until   *time.Time
}

// NewRegistry reads the registry file of the data folder. A missing or bad file starts empty.
func NewRegistry(m Reader, path string, book SessionReader, workers WorkerLister, runs RunReader, clock func() time.Time) *Registry {
	if clock == nil {
		clock = time.Now
	}
	r := &Registry{Log: slog.Default(), path: filepath.Join(path, "pace", "registry.json"), model: m, book: book, workers: workers, runs: runs,
		clock: clock, byID: map[string]*Entry{}, pending: map[string]pendingBind{}}
	b, err := os.ReadFile(r.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.Log.Warn("pace: cannot read the registry; it starts empty", "path", r.path, "err", err)
	}
	var f registryFile
	if err == nil && json.Unmarshal(b, &f) == nil {
		for _, e := range f.Entries {
			if e.ID != "" {
				r.byID[e.ID] = e
			}
		}
	}
	return r
}

// Register adds or refreshes the entry of the caller of `oversire pace gate`. first is true when the caller is new.
// The bind hook gets an entry with a key at its first call (OVERSIRE-1156).
// A session of the oversire runtime and an Orca pane give a session entry with that book id. OpenCode names each
// session by its own id: a subagent entry. Claude: a PreToolUse of the command with an agent id in the same session
// in the last 30 s gives a subagent entry with that agent id. Else a session entry with the book id cli:<session>.
func (r *Registry) Register(req PaceGateRequest) (Entry, bool, error) {
	if req.Session == "" && req.OversireSession == "" && req.PaneKey == "" {
		return Entry{}, false, app.Refuse(app.Invalid, "Run the command in an agent session. The env has no session id.")
	}
	e, first := r.register(req)
	if first && e.Key != "" {
		r.bind(e, "", nil)
	}
	return e, first, nil
}

// register adds or refreshes the entry of the caller. It gives a copy that the caller reads outside the lock.
func (r *Registry) register(req PaceGateRequest) (Entry, bool) {
	now := r.clock()
	r.mu.Lock()
	defer r.mu.Unlock()
	var id string
	e := &Entry{Harness: req.Harness, Session: req.Session, Registered: now, Account: req.Account}
	switch {
	case req.OversireSession != "":
		id, e.Kind, e.Book = req.OversireSession, KindSession, req.OversireSession
	case req.PaneKey != "":
		id, e.Kind, e.Book = req.PaneKey, KindSession, req.PaneKey
	case isOpenCode(req.Harness):
		id, e.Kind, e.Book = req.Session, KindSubagent, "cli:"+req.Session
	case r.pending[req.Session].agent != "" && now.Sub(r.pending[req.Session].at) <= bindWithin:
		p := r.pending[req.Session]
		id, e.Kind, e.Agent, e.Parent, e.Book = p.agent, KindSubagent, p.agent, req.Session, "cli:"+req.Session
		delete(r.pending, req.Session)
	default:
		id, e.Kind, e.Book = "cli:"+req.Session, KindSession, "cli:"+req.Session
	}
	first := r.byID[id] == nil
	if cur := r.byID[id]; cur != nil {
		e = cur
	} else {
		r.byID[id] = e
	}
	e.ID, e.Seen = id, now
	if req.Account != "" {
		e.Account = req.Account
	}
	if req.Key != "" {
		e.Group, e.Key = req.Key, strings.ToUpper(req.Key)
	}
	r.saveLocked()
	return *e, first
}

// OnBind sets the hook that binds an entry to the ticket of its key: at the first call of an entry with a key, when
// the agent id of a Claude subagent binds, and at each verdict of the gate (Keeper.Gate). nil turns it off.
func (r *Registry) OnBind(f func(Bound)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onBind = f
}

// bind calls the hook of an entry with a key. The caller holds no lock: the hook goes to the conductor runs.
func (r *Registry) bind(e Entry, verdict string, until *time.Time) {
	r.mu.Lock()
	f := r.onBind
	r.mu.Unlock()
	if f == nil || e.Key == "" {
		return
	}
	f(Bound{Entry: e, Verdict: verdict, Until: until})
}

// PreTool follows each PreToolUse call. It binds the agent id of a Claude subagent, in both orders: the call
// before Register stays pending, and the call after Register takes the session entry that Register made for it.
// It learns the conductor of an OpenCode child. A refusal of the pace gate sets LastRefused and, in park, counts.
// The bind hook gets the entry when the agent id of a Claude subagent binds (OVERSIRE-1156).
func (r *Registry) PreTool(c hooks.PaceCall) {
	if e, bound := r.preTool(c); bound {
		r.bind(e, "", nil)
	}
}

// preTool does the work of PreTool. bound is true when the call bound the agent id of a Claude subagent: e is then a
// copy of its entry.
func (r *Registry) preTool(c hooks.PaceCall) (e Entry, bound bool) {
	if c.Session == "" && c.Agent == "" && c.Book == "" {
		return Entry{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropPendingLocked(c.At)
	cur := r.findLocked(c.Harness, c.Session, c.Agent, c.Book)
	if c.Redirect == "" && c.Agent != "" && isGateCall(c.Tool, c.Input) {
		if sub := r.bindAgentLocked(c); sub != nil {
			cur, bound = sub, true
		}
	}
	if cur == nil {
		return Entry{}, false
	}
	if isOpenCode(c.Harness) && cur.Kind == KindSubagent && cur.ID == c.Agent && cur.Parent == "" {
		cur.Parent = c.Session
	}
	cur.Seen = c.At
	if c.Redirect == "pace" {
		cur.LastRefused = &Refused{Tool: c.Tool, Input: app.Clip(string(c.Input), 200), At: c.At}
		if cur.stage == StagePark {
			cur.ParkRefusals++
		}
	}
	r.saveLocked()
	return *cur, bound
}

// dropPendingLocked drops each pace-gate call that is too old to bind.
func (r *Registry) dropPendingLocked(now time.Time) {
	for s, p := range r.pending {
		if now.Sub(p.at) > bindWithin {
			delete(r.pending, s)
		}
	}
}

// bindAgentLocked keeps the agent id of a call of `oversire pace gate` for the Register that follows. When Register
// came first, the session has an entry that no call touched since. That entry is the one of the subagent that ran the
// command, not the one of its conductor: it goes, and the subagent gets its own. It gives that new entry, else nil.
func (r *Registry) bindAgentLocked(c hooks.PaceCall) *Entry {
	r.pending[c.Session] = pendingBind{c.Agent, c.At}
	ses := r.byID["cli:"+c.Session]
	if ses == nil || ses.Kind != KindSession || !ses.Seen.Equal(ses.Registered) || c.At.Sub(ses.Registered) > bindWithin {
		return nil
	}
	delete(r.byID, ses.ID)
	if r.byID[c.Agent] != nil {
		return nil
	}
	sub := &Entry{ID: c.Agent, Kind: KindSubagent, Harness: c.Harness, Session: c.Session, Parent: c.Session, Agent: c.Agent,
		Book: ses.Book, Key: ses.Key, Group: ses.Group, Account: ses.Account, Registered: ses.Registered}
	r.byID[sub.ID] = sub
	return sub
}

// Lookup gives the entry of a call with the pace of its account, and its book session. ok is false when no entry
// paces the call.
func (r *Registry) Lookup(c hooks.PaceCall) (Assessed, session.DaemonSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.findLocked(c.Harness, c.Session, c.Agent, c.Book)
	if e == nil {
		return Assessed{}, session.DaemonSession{}, false
	}
	ses, _ := r.sessionOf(e)
	return r.assessLocked(e, r.settings()), ses, true
}

// Entries gives the registered entries that a call touched in the last EntryTTL (a parked entry stays), a session
// entry for each working worker record, and one for each session of a step of an autopilot run.
func (r *Registry) Entries(now time.Time) []Assessed {
	r.mu.Lock()
	defer r.mu.Unlock()
	settings := r.settings()
	byID := map[string]*Entry{}
	dirty := false
	for id, e := range r.byID {
		if now.Sub(e.Seen) > EntryTTL && !e.parked() {
			delete(r.byID, id)
			dirty = true
			continue
		}
		byID[id] = e
	}
	if dirty {
		r.saveLocked()
	}
	automatic, records := r.automaticLocked()
	for id, e := range automatic {
		if byID[id] == nil {
			byID[id] = e
		}
	}
	out := []Assessed{}
	dirty = false
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		e := byID[id]
		a := r.assessLocked(e, settings)
		a.Worker = records[id].State
		// A park that ended resets the count of its refusals and the park answer of the gate.
		if a.Stage != StagePark && (e.ParkRefusals != 0 || e.GatePark != nil) {
			e.ParkRefusals, e.GatePark, a.ParkRefusals, a.GatePark, dirty = 0, nil, 0, nil, true
		}
		out = append(out, a)
	}
	if dirty {
		r.saveLocked()
	}
	return out
}

// automaticLocked gives the automatic work that no call registered: a session entry for each working worker record
// and for each session of a step of an autopilot run. It also gives the worker records, by session id. The caller
// holds r.mu.
func (r *Registry) automaticLocked() (map[string]*Entry, map[string]WorkerRecord) {
	entries, records := map[string]*Entry{}, map[string]WorkerRecord{}
	if r.workers != nil {
		recs, err := r.workers.List()
		if err != nil {
			r.Log.Warn("pace: cannot read the worker records", "err", err)
		}
		for _, rec := range recs {
			if rec.Session == "" {
				continue
			}
			records[rec.Session] = rec
			if rec.State == WorkerWorking {
				entries[rec.Session] = &Entry{ID: rec.Session, Kind: KindSession, Harness: rec.Harness, Book: rec.Session, Key: rec.Item, Seen: rec.UpdatedAt}
			}
		}
	}
	if r.book != nil {
		for _, s := range r.book.All() {
			if rest, ok := strings.CutPrefix(s.Key, "runbook:"); ok {
				if key, ok := r.autopilot(rest); ok && entries[s.ID] == nil {
					entries[s.ID] = &Entry{ID: s.ID, Kind: KindSession, Harness: s.Harness, Session: s.HarnessSession, Book: s.ID, Key: key, Seen: s.UpdatedAt}
				}
			}
		}
	}
	return entries, records
}

// Watch gives a channel that gets a signal at each save of the registry. The second value stops the watch.
func (r *Registry) Watch() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	r.mu.Lock()
	r.watched = append(r.watched, ch)
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.watched = slices.DeleteFunc(r.watched, func(c chan struct{}) bool { return c == ch })
	}
}

// Update changes one entry with f and saves the file. An id that no call registered becomes an entry when it is
// automatic work (a working worker record, a step of an autopilot run). It gives false for each other id.
func (r *Registry) Update(id string, f func(*Entry)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byID[id]
	if !ok {
		automatic, _ := r.automaticLocked()
		if e, ok = automatic[id]; !ok {
			return false
		}
		r.byID[id] = e
	}
	f(e)
	r.saveLocked()
	return true
}

// findLocked gives the entry that paces a call: the subagent with that agent id, for OpenCode the session with that
// id, else the session entry with that book id.
func (r *Registry) findLocked(harness, session, agent, book string) *Entry {
	if agent != "" {
		if e := r.byID[agent]; e != nil && e.Kind == KindSubagent {
			return e
		}
	}
	if isOpenCode(harness) && session != "" {
		for _, e := range r.byID {
			if e.Kind == KindSubagent && e.Session == session {
				return e
			}
		}
	}
	if book != "" {
		if e := r.byID[book]; e != nil && e.Kind == KindSession {
			return e
		}
	}
	return nil
}

// assessLocked gives the entry with the pace of its account and the ids that name its calls. The account is the
// one that the caller gave, else the account of its book session, else the account of the session of its parent.
func (r *Registry) assessLocked(e *Entry, settings PaceSettings) Assessed {
	a := Assessed{Entry: *e, IDs: []string{e.ID}, Stage: StageGo}
	if r.book != nil {
		if s, ok := r.sessionOf(e); ok {
			a.Runtime = s.Runtime
			if a.Account == "" {
				a.Account = s.Account
			}
			if e.Kind == KindSession && s.HarnessSession != "" && !slices.Contains(a.IDs, s.HarnessSession) {
				a.IDs = append(a.IDs, s.HarnessSession, "cli:"+s.HarnessSession)
			}
		}
	}
	if a.Account != "" {
		if st, ok := r.model.State(a.Account); ok {
			a.Known, a.Stage, a.Label, a.Window, a.State = true, StageOf(st, settings), label(st), st.Worst, st.State
			a.UsedPercent, a.LinePercent, a.ReservePercent, a.Until = st.Used, st.Line, reserveOf(st), st.WakeAt
		}
	}
	e.stage = a.Stage
	return a
}

// sessionOf gives the book session of a session entry, else the book session of the parent of a subagent entry.
func (r *Registry) sessionOf(e *Entry) (session.DaemonSession, bool) {
	if r.book == nil {
		return session.DaemonSession{}, false
	}
	if e.Kind == KindSession {
		return r.book.Get(e.ID)
	}
	return r.book.ByHarness(e.Parent)
}

func (r *Registry) settings() PaceSettings { return r.model.Settings() }

// autopilot gives the item of the run of a step key <run>.<step>.<round> when the autopilot started that run.
func (r *Registry) autopilot(stepKey string) (string, bool) {
	if r.runs == nil {
		return "", false
	}
	run, _, _ := strings.Cut(stepKey, ".")
	return r.runs.AutopilotItem(run)
}

func (r *Registry) saveLocked() {
	f := registryFile{Version: 1, Entries: slices.SortedFunc(maps.Values(r.byID), func(x, y *Entry) int { return cmp.Compare(x.ID, y.ID) })}
	if err := config.WriteJSON(r.path, f); err != nil {
		r.Log.Warn("pace: cannot save the registry", "path", r.path, "err", err)
	}
	for _, c := range r.watched {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// reserveOf gives the reserve of the worst window of an account, in percent.
func reserveOf(st PaceState) float64 {
	if i := slices.IndexFunc(st.Windows, func(w PaceWindow) bool { return w.Ref == st.Worst }); i >= 0 {
		return float64(st.Windows[i].Reserve)
	}
	return 0
}

// isGateCall tells if a tool call runs `oversire pace gate`.
func isGateCall(tool string, input json.RawMessage) bool {
	cmd, ok := command(tool, input)
	if !ok {
		return false
	}
	cmds, ok := shellcmd.Split(cmd)
	if !ok {
		return false
	}
	for _, c := range cmds {
		if a := argv(c); len(a) > 0 {
			return path.Base(a[0]) == "oversire" && len(a) > 2 && a[1] == "pace" && a[2] == "gate"
		}
	}
	return false
}
