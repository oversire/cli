package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/vendors"
)

// PatchSource is who gives a patch.
type PatchSource string

const (
	FromHook PatchSource = SessionSourceHook
	FromOrca PatchSource = SessionSourceOrca
	FromWire PatchSource = SessionSourceWire
	// FromPace is the patch that parks a session at the reserve of the pace. The contract set of Sources does not name it.
	FromPace PatchSource = "pace"
)

const (
	// Coalesce is the window in which more changes of one session give only one event.
	Coalesce = 300 * time.Millisecond
	// OrcaLag is how much newer an Orca patch must be than the last hook patch to set the state.
	OrcaLag = 5 * time.Second
	// EndWait is how long a session with a prompt stays done before its turn ends. A background sub-agent works
	// on after the Stop hook. Orca reports it after OrcaLag plus one busy poll (20 s).
	EndWait   = 45 * time.Second
	DoneTTL   = 24 * time.Hour
	CLIEndTTL = 10 * time.Minute
	// UnseenTTL is how long a keyed session that no source reported stays.
	UnseenTTL  = 10 * time.Minute
	persistGap = 2 * time.Second
	// houseInterval is the period of Prune and Save in Run.
	houseInterval = time.Second
)

// Patch is a partial update from one source. A nil field does not change.
type Patch struct {
	ID                                                                       string
	Source                                                                   PatchSource
	At                                                                       time.Time
	Runtime, Harness, Workspace, Terminal, HarnessSession, Cwd, Repo, Branch *string
	State                                                                    *SessionPhase
	Reason                                                                   *SessionReason // a pointer to "" clears it
	// Question is the open question id. A pointer to "" clears it.
	Question        *string
	Tool, ToolInput *string // from Orca toolName and toolInput, or the hook
	Prompt          *string
	LastMessage     *string
	End             bool // the source says the session is gone
	// Since is when the source saw the state start. Zero means At.
	Since time.Time
	// Key is the start key of the order that made the session.
	Key *string
	// Model, Effort and Profile come from the LaunchRequest of the start.
	Model, Effort, Profile *string
	// DefinedAccount is LaunchRequest.DefinedAccount of the start.
	DefinedAccount *string
	EnvKeys        *[]string // the env keys of the start, never a value
	View           *SessionView
	// Overseer is the session id of the overseer of the start.
	Overseer *string
	// Limit holds the facts of a usage limit: Provider, Code, Message and ResetsAt.
	Limit *SessionLimit
}

// Appender takes the hint rows of the book (vendors.Hints).
type Appender interface{ Append(e vendors.ProviderEvent) }

type entry struct {
	s               DaemonSession
	tool, toolInput string
	lastHook        time.Time
	lastOrca        time.Time
	ended           time.Time
	// sent is the session as the last event told it. A pending change waits until due.
	sent    DaemonSession
	pending bool
	due     time.Time
}

// Book merges the partial updates of each source (hooks, Orca, agent-wire) into one DaemonSession for each id.
// A change of state, reason or question sends one ProviderEvent to the log.
type Book struct {
	machine string
	mu      sync.Mutex
	byID    map[string]*entry
	log     Appender
	clock   func() time.Time
	dirty   map[string]bool // the ids of the sessions that changed or left after the last save
	db      *store.DB       // nil keeps the sessions in memory only
	savedAt time.Time
	saveMu  sync.Mutex // one save at a time; apart from mu, so a reader does not wait for the disk
	watch   watchers
	onSend  func(s DaemonSession, action string, at time.Time)
	// kick tells Run that a coalesce window is open.
	kick chan struct{}
}

// NewBook keeps the sessions in memory only until Keep.
func NewBook(machine string, log Appender, clock func() time.Time) *Book {
	if clock == nil {
		clock = time.Now
	}
	return &Book{machine: machine, byID: map[string]*entry{}, dirty: map[string]bool{}, log: log, clock: clock,
		kick: make(chan struct{}, 1)}
}

// OnSend calls fn after each change that the book sends to the log: action is the new state, "question" or "removed".
// fn runs under the lock of the book: it must not call the book.
func (b *Book) OnSend(fn func(s DaemonSession, action string, at time.Time)) {
	b.mu.Lock()
	b.onSend = fn
	b.mu.Unlock()
}

func (b *Book) Apply(p Patch) {
	if p.ID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if p.At.IsZero() {
		p.At = b.clock()
	}
	e, ok := b.byID[p.ID]
	if !ok {
		if p.End {
			return
		}
		e = b.add(p)
	}
	before := copySession(e.s)
	e.merge(p)
	if p.End {
		if e.s.Runtime == agent.RuntimeOrca {
			b.remove(e, p.At)
			return
		}
		e.ended = p.At
		b.watch.notify(p.ID)
	}
	if e.s.State != before.State || e.s.Reason != before.Reason {
		e.s.StateSince = p.At
		if !p.Since.IsZero() && p.Since.Before(p.At) {
			e.s.StateSince = p.Since
		}
		b.watch.notify(p.ID)
	}
	if !reflect.DeepEqual(e.s, before) {
		e.s.UpdatedAt = p.At
		b.dirty[p.ID] = true
	}
	// The first change opens the window. The state at its end goes out.
	if e.differs() && !e.pending {
		e.pending, e.due = true, p.At.Add(Coalesce)
		select {
		case b.kick <- struct{}{}:
		default:
		}
	}
	b.flush(p.At)
}

// add puts a new session of the first patch p in the book.
func (b *Book) add(p Patch) *entry {
	start := p.At
	if !p.Since.IsZero() && p.Since.Before(start) {
		start = p.Since
	}
	e := &entry{s: DaemonSession{ID: p.ID, Machine: b.machine, State: PhaseStarting, StateSince: p.At, StartedAt: &start,
		UpdatedAt: p.At, Sources: []string{}}}
	b.byID[p.ID], b.dirty[p.ID] = e, true
	return e
}

// merge applies the fields of p by the precedence rules.
func (e *entry) merge(p Patch) {
	e.mergeFields(p)
	e.mergeLimit(p)
	if p.Source != "" && p.Source != FromPace && !slices.Contains(e.s.Sources, string(p.Source)) {
		e.s.Sources = append(e.s.Sources, string(p.Source))
		sort.Strings(e.s.Sources)
	}

	if e.ownsState(p) {
		e.mergeState(p)
	}
	switch p.Source {
	case FromHook:
		e.lastHook = p.At
	case FromOrca:
		e.lastOrca = p.At
	}
	// Needs input: a done turn that ends with a question.
	if e.s.State == PhaseDone && e.s.Reason == "" && TurnQuestion(e.s.LastMessage) != "" {
		e.s.Reason = ReasonQuestion
	}
}

// mergeFields copies each field of p that does not depend on the precedence.
func (e *entry) mergeFields(p Patch) {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&e.s.Runtime, p.Runtime)
	set(&e.s.Harness, p.Harness)
	set(&e.s.Workspace, p.Workspace)
	set(&e.s.Terminal, p.Terminal)
	set(&e.s.HarnessSession, p.HarnessSession)
	set(&e.s.Cwd, p.Cwd)
	set(&e.s.Repo, p.Repo)
	set(&e.s.Branch, p.Branch)
	set(&e.s.Question, p.Question)
	set(&e.s.Key, p.Key)
	set(&e.s.Model, p.Model)
	set(&e.s.Effort, p.Effort)
	set(&e.s.Profile, p.Profile)
	set(&e.s.DefinedAccount, p.DefinedAccount)
	set(&e.s.Overseer, p.Overseer)
	if p.EnvKeys != nil {
		e.s.EnvKeys = slices.Clone(*p.EnvKeys)
	}
	if p.View != nil {
		e.s.View = *p.View
	}
	set(&e.tool, p.Tool)
	set(&e.toolInput, p.ToolInput)
	if p.Prompt != nil {
		e.s.Prompt = app.Clip(*p.Prompt, MaxSessionPrompt)
	}
	// Only a hook gives the text of an error. Orca keeps the answer from before it.
	if p.LastMessage != nil && (p.Source != FromOrca || e.s.Reason != ReasonError) {
		e.s.LastMessage = app.Clip(*p.LastMessage, MaxSessionLastMessage)
	}
}

func (e *entry) mergeLimit(p Patch) {
	if p.Limit != nil {
		l := &SessionLimit{Provider: p.Limit.Provider, Code: p.Limit.Code, Message: p.Limit.Message, Resume: LimitUnknownReset}
		if p.Limit.ResetsAt != nil {
			t := *p.Limit.ResetsAt
			l.ResetsAt = &t
		}
		if e.s.Limit != nil {
			l.InRow, l.Cap = e.s.Limit.InRow, e.s.Limit.Cap
		}
		e.s.Limit = l
	}
	if p.End {
		e.s.Limit = nil
	}
}

// keepsLimit tells whether a limited session stays limited against the state of p.
func (e *entry) keepsLimit(p Patch) bool {
	keepLimited := p.Source == FromOrca && e.s.State == PhaseLimited && p.State != nil && *p.State != PhaseWorking
	// A park of the pace with a planned resume stays against each state but a new turn (working, starting).
	if l := e.s.Limit; p.State != nil && e.s.State == PhaseLimited && l != nil && l.Provider == LimitProviderPace && l.Resume == LimitPlanned &&
		*p.State != PhaseWorking && *p.State != PhaseStarting {
		keepLimited = true
	}
	return keepLimited
}

// mergeState sets the state and the reason of a patch that owns them.
func (e *entry) mergeState(p Patch) {
	keepLimited := e.keepsLimit(p)
	if p.State != nil && !keepLimited {
		e.s.State = *p.State
		if p.Reason == nil {
			e.s.Reason = ""
		}
	}
	if p.Reason != nil && !keepLimited && (*p.Reason != ReasonMonitoring || p.Source == FromOrca) {
		e.s.Reason = *p.Reason
	}
}

// ownsState tells whether p may set the state and the reason.
// Wire is the truth for its own sessions, with the park of the pace. For Orca sessions the newer of hook and Orca wins, but Orca lags, so it needs OrcaLag.
func (e *entry) ownsState(p Patch) bool {
	if e.s.Runtime == agent.RuntimeOversire {
		return p.Source == FromWire || p.Source == FromPace
	}
	switch p.Source {
	case FromHook:
		return !p.At.Before(e.lastOrca)
	case FromOrca:
		return e.lastHook.IsZero() || !p.At.Before(e.lastHook.Add(OrcaLag))
	}
	return true
}

func (e *entry) differs() bool {
	return e.s.State != e.sent.State || e.s.Reason != e.sent.Reason || e.s.Question != e.sent.Question
}

// Flush sends the changes whose coalesce window is over.
func (b *Book) Flush(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flush(now)
}

func (b *Book) flush(now time.Time) {
	for _, e := range b.byID {
		if !e.differs() {
			e.pending = false
			continue
		}
		if !e.pending || now.Before(e.due) {
			continue
		}
		action := string(e.s.State)
		if e.s.State == e.sent.State && e.s.Reason == e.sent.Reason {
			action = "question"
		}
		b.send(e.s, action, now)
		e.sent, e.pending = e.s, false
	}
}

func (b *Book) remove(e *entry, now time.Time) {
	delete(b.byID, e.s.ID)
	b.dirty[e.s.ID] = true
	b.watch.notify(e.s.ID)
	b.send(e.s, "removed", now)
}

func (b *Book) send(s DaemonSession, action string, now time.Time) {
	if b.onSend != nil {
		b.onSend(copySession(s), action, now)
	}
	if b.log == nil {
		return
	}
	id := fmt.Sprintf("daemon-%s-%s-%s-%d", b.machine, s.ID, s.State, s.StateSince.UnixMilli())
	switch action {
	case "question":
		id += "-q-" + s.Question
	case "removed":
		id += "-removed"
	case ActionAuto:
		id += fmt.Sprintf("-auto-%d", now.UnixMilli())
	case ActionLimit:
		id += fmt.Sprintf("-limit-%d", now.UnixMilli())
	}
	b.log.Append(s.Event(id, b.machine, action, now))
}

// Prune removes expired sessions: done or failed for DoneTTL, ended cli sessions after CLIEndTTL,
// and keyed sessions that no source reported in UnseenTTL.
// A done session that Orca still reports stays: its DoneTTL starts at the last Orca poll.
func (b *Book) Prune(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.byID {
		done := e.s.State == PhaseDone || e.s.State == PhaseFailed
		limited := e.s.State == PhaseLimited
		since := e.s.StateSince
		if limited && e.s.Limit != nil && e.s.Limit.ResetsAt != nil && e.s.Limit.ResetsAt.After(since) {
			since = *e.s.Limit.ResetsAt
		}
		if e.lastOrca.After(since) {
			since = e.lastOrca
		}
		unseen := len(e.s.Sources) == 0 && !now.Before(e.s.UpdatedAt.Add(UnseenTTL))
		if (done || limited) && !now.Before(since.Add(DoneTTL)) || !e.ended.IsZero() && !now.Before(e.ended.Add(CLIEndTTL)) || unseen {
			b.remove(e, now)
		}
	}
}

// All is sorted by updatedAt, newest first.
func (b *Book) All() []DaemonSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]DaemonSession, 0, len(b.byID))
	for _, e := range b.byID {
		out = append(out, copySession(e.s))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (b *Book) Get(id string) (DaemonSession, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.byID[id]
	if !ok {
		return DaemonSession{}, false
	}
	return copySession(e.s), true
}

// Ended tells if a source said that the session with the id ended, or the book does not know it.
func (b *Book) Ended(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.byID[id]
	return !ok || !e.ended.IsZero()
}

// SetAccount sets the agent account of an existing session. It makes no entry and sends no event:
// the account is not a state change. It gives false for an unknown id or the same account.
func (b *Book) SetAccount(id, account string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.byID[id]
	if !ok || e.s.Account == account {
		return false
	}
	e.s.Account = account
	b.dirty[id] = true
	return true
}

// SetHarnessSession sets the vendor harness session id of an existing session that has none.
// It makes no entry and sends no event: the id is not a state change. It gives false for an
// unknown id, an empty id, or a session that already has one.
func (b *Book) SetHarnessSession(id, harnessSession string) bool {
	if id == "" || harnessSession == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.byID[id]
	if !ok || e.s.HarnessSession != "" {
		return false
	}
	e.s.HarnessSession = harnessSession
	b.dirty[id] = true
	return true
}

// Unlinked gives the Orca sessions of harness with no vendor session id whose StartedAt is within
// of at. A session with a nil StartedAt is skipped. OpenCode takes either harness name.
func (b *Book) Unlinked(harness string, at time.Time, within time.Duration) []DaemonSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []DaemonSession
	for _, e := range b.byID {
		if e.s.Runtime != agent.RuntimeOrca || e.s.HarnessSession != "" || e.s.StartedAt == nil {
			continue
		}
		if !harnessSame(e.s.Harness, harness) {
			continue
		}
		d := e.s.StartedAt.Sub(at)
		if d < 0 {
			d = -d
		}
		if d > within {
			continue
		}
		out = append(out, copySession(e.s))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(*out[j].StartedAt) {
			return out[i].StartedAt.Before(*out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// harnessSame tells whether two harness names are the same, with both OpenCode names as one family.
func harnessSame(a, b string) bool {
	if a == b {
		return true
	}
	return (a == "opencode" || a == "opencode2") && (b == "opencode" || b == "opencode2")
}

// ActionAuto is the send action of UpdateAuto. It is not a state change, so the row writers ignore it.
const ActionAuto = "auto"

// ActionLimit is the send action of UpdateLimit and ClearLimit. It is not a state change, so the row writers ignore it.
const ActionLimit = "limit"

// cloneLimit gives a deep copy of l. A nil l stays nil.
func cloneLimit(l *SessionLimit) *SessionLimit {
	if l == nil {
		return nil
	}
	c := *l
	if l.ResetsAt != nil {
		t := *l.ResetsAt
		c.ResetsAt = &t
	}
	if l.ResumeAt != nil {
		t := *l.ResumeAt
		c.ResumeAt = &t
	}
	return &c
}

// sameLimit tells if two limits have the same values.
func sameLimit(a, b *SessionLimit) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Provider != b.Provider || a.Code != b.Code || a.Message != b.Message || a.Resume != b.Resume || a.InRow != b.InRow || a.Cap != b.Cap {
		return false
	}
	if (a.ResetsAt == nil) != (b.ResetsAt == nil) || a.ResetsAt != nil && !a.ResetsAt.Equal(*b.ResetsAt) {
		return false
	}
	return (a.ResumeAt == nil) == (b.ResumeAt == nil) && (a.ResumeAt == nil || a.ResumeAt.Equal(*b.ResumeAt))
}

// UpdateLimit changes the limit of an existing session with f and sends the change.
// A session with no limit starts with a zero limit. It gives false for an unknown id or a session with no limit and no limited phase.
func (b *Book) UpdateLimit(id string, f func(*SessionLimit)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.byID[id]
	if !ok {
		return false
	}
	if e.s.Limit == nil {
		if e.s.State != PhaseLimited {
			return false
		}
		e.s.Limit = &SessionLimit{}
	}
	l := cloneLimit(e.s.Limit)
	was := cloneLimit(l)
	f(l)
	if sameLimit(was, l) {
		return true
	}
	now := b.clock()
	e.s.Limit, e.s.UpdatedAt = l, now
	b.dirty[id] = true
	b.send(e.s, ActionLimit, now)
	return true
}

// ClearLimit removes the limit of a session and sends the change. It gives false for an unknown id.
func (b *Book) ClearLimit(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.byID[id]
	if !ok {
		return false
	}
	now := b.clock()
	e.s.Limit, e.s.UpdatedAt = nil, now
	b.dirty[id] = true
	b.send(e.s, ActionLimit, now)
	return true
}

// UpdateAuto changes the auto counts of an existing session with f and sends the change.
// A session with no counts starts with KeepGoing on. It gives false for an unknown id.
func (b *Book) UpdateAuto(id string, f func(*SessionAuto)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.byID[id]
	if !ok {
		return false
	}
	auto := SessionAuto{KeepGoing: true}
	if e.s.Auto != nil {
		auto = *e.s.Auto
	}
	was := auto
	f(&auto)
	if e.s.Auto != nil && was == auto {
		return true
	}
	now := b.clock()
	e.s.Auto, e.s.UpdatedAt = &auto, now
	e.sent.Auto = e.s.Auto
	b.dirty[id] = true
	b.send(e.s, ActionAuto, now)
	return true
}

// ByKey gives the live session of the runtime with the start key. An ended session frees its key.
func (b *Book) ByKey(runtime, key string) (DaemonSession, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.byID {
		if e.s.Key == key && e.s.Runtime == runtime && e.ended.IsZero() {
			return copySession(e.s), true
		}
	}
	return DaemonSession{}, false
}

// OrcaByHarness gives the Orca session with that harness session id, the newest UpdatedAt first.
// An ended Orca entry is removed from the book, so the entry is live. An empty id gives false.
func (b *Book) OrcaByHarness(harnessSession string) (DaemonSession, bool) {
	if harnessSession == "" {
		return DaemonSession{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *entry
	for _, e := range b.byID {
		if e.s.Runtime != agent.RuntimeOrca || e.s.HarnessSession != harnessSession {
			continue
		}
		if best == nil || e.s.UpdatedAt.After(best.s.UpdatedAt) {
			best = e
		}
	}
	if best == nil {
		return DaemonSession{}, false
	}
	return copySession(best.s), true
}

// TakeHarnessSession sets the id on entry id and clears the same id from every other Orca entry.
// It gives the ids of the entries that lost the id. An unknown entry or an empty id does nothing.
// It sends no event.
func (b *Book) TakeHarnessSession(id, harnessSession string) (cleared []string) {
	if id == "" || harnessSession == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	target, ok := b.byID[id]
	if !ok {
		return nil
	}
	target.s.HarnessSession, b.dirty[id] = harnessSession, true
	for _, o := range b.byID {
		if o != target && o.s.Runtime == agent.RuntimeOrca && o.s.HarnessSession == harnessSession {
			o.s.HarnessSession, b.dirty[o.s.ID] = "", true
			cleared = append(cleared, o.s.ID)
		}
	}
	sort.Strings(cleared)
	return cleared
}

// ClearHookHarnessSessions clears HarnessSession on each Orca entry of the OpenCode family whose sources contain hook.
// It gives the ids of the entries that lost an id.
func (b *Book) ClearHookHarnessSessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var cleared []string
	for _, e := range b.byID {
		if e.s.Runtime != agent.RuntimeOrca || e.s.HarnessSession == "" || !harnessSame(e.s.Harness, "opencode") {
			continue
		}
		if !slices.Contains(e.s.Sources, string(FromHook)) {
			continue
		}
		e.s.HarnessSession, b.dirty[e.s.ID] = "", true
		cleared = append(cleared, e.s.ID)
	}
	sort.Strings(cleared)
	return cleared
}

// ByHarness gives the session with that harness session id, the newest UpdatedAt first. It includes an ended session that the book keeps.
func (b *Book) ByHarness(harnessSession string) (DaemonSession, bool) {
	if harnessSession == "" {
		return DaemonSession{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *entry
	for _, e := range b.byID {
		if e.s.HarnessSession == harnessSession && (best == nil || e.s.UpdatedAt.After(best.s.UpdatedAt)) {
			best = e
		}
	}
	if best == nil {
		return DaemonSession{}, false
	}
	return copySession(best.s), true
}

// Unkey frees the start key of the session with the id or terminal ref. A stopped session can close late.
func (b *Book) Unkey(ref string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.byID {
		if e.s.Key != "" && (e.s.ID == ref || e.s.Terminal == ref) {
			e.s.Key, b.dirty[e.s.ID] = "", true
		}
	}
}

// ErrNoSession is the error of Claim for an unknown or ended session.
var ErrNoSession = errors.New("The daemon has no live session with this id.") //nolint:staticcheck // a person reads the text

// Claim is the result of Book.Claim. It is also the answer of POST /v1/sessions/claim.
type Claim struct {
	Session  DaemonSession `json:"session"`            // the session after the claim
	Previous string        `json:"previous,omitempty"` // the key that the session held before
	Freed    []string      `json:"freed,omitempty"`    // the ids of the sessions that lost the key
	Changed  bool          `json:"changed"`            // false: the session held the key already
}

// Claim gives the start key to the live session with the id. Each other live session of the same runtime loses the key.
// The move is one step under the lock, so a second claim cannot come between the two writes.
func (b *Book) Claim(id, key string) (Claim, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.byID[id]
	if !ok || !e.ended.IsZero() {
		return Claim{}, ErrNoSession
	}
	if e.s.Key == key {
		return Claim{Session: copySession(e.s)}, nil
	}
	now := b.clock()
	c := Claim{Previous: e.s.Key, Changed: true}
	for _, o := range b.byID {
		if o != e && o.s.Key == key && o.s.Runtime == e.s.Runtime && o.ended.IsZero() {
			o.s.Key, o.s.UpdatedAt, b.dirty[o.s.ID] = "", now, true
			c.Freed = append(c.Freed, o.s.ID)
		}
	}
	slices.Sort(c.Freed)
	e.s.Key, e.s.UpdatedAt = key, now
	b.dirty[id] = true
	c.Session = copySession(e.s)
	return c, nil
}

// Tool gives the last tool and its input of a session.
func (b *Book) Tool(id string) (tool, input string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.byID[id]; ok {
		return e.tool, e.toolInput
	}
	return "", ""
}

// nextDue gives the earliest end of an open coalesce window.
func (b *Book) nextDue() (time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var next time.Time
	found := false
	for _, e := range b.byID {
		if e.pending && e.differs() && (!found || e.due.Before(next)) {
			next, found = e.due, true
		}
	}
	return next, found
}

// Run sends each change at the end of its coalesce window. Each houseInterval it prunes and saves the sessions.
func (b *Book) Run(ctx context.Context) error {
	house := time.NewTicker(houseInterval)
	defer house.Stop()
	due := time.NewTimer(0)
	defer due.Stop()
	rearm := func() {
		if d, ok := b.nextDue(); ok {
			due.Reset(max(0, d.Sub(b.clock())))
		} else {
			due.Stop()
		}
	}
	rearm()
	for {
		select {
		case <-ctx.Done():
			_ = b.Save(ctx, true) // the daemon stops: there is no later try
			return nil
		case <-house.C:
			now := b.clock()
			b.Flush(now)
			b.Prune(now)
			_ = b.Save(ctx, false) // a session that did not save stays dirty
			rearm()
		case <-b.kick:
			rearm()
		case <-due.C:
			b.Flush(b.clock())
			rearm()
		}
	}
}

// Save writes the sessions that changed, also when the caller stops. Without force it waits 2 s after the last save.
func (b *Book) Save(ctx context.Context, force bool) error {
	b.saveMu.Lock()
	defer b.saveMu.Unlock()
	changed := b.takeDirty(force)
	if len(changed) == 0 {
		return nil
	}
	docs := b.db.Docs(sessionKind)
	err := b.db.Tx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		for id, s := range changed {
			var body json.RawMessage // nil removes the document
			if s != nil {
				var err error
				if body, err = json.Marshal(s); err != nil {
					return fmt.Errorf("session %s: %w", id, err)
				}
			}
			if _, err := docs.SetTx(tx, id, body); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		for id := range changed {
			b.dirty[id] = true
		}
	}
	return err
}

// takeDirty gives a copy of each dirty session, or nil for one that left the book, when a save is due.
func (b *Book) takeDirty(force bool) map[string]*DaemonSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	if b.db == nil || len(b.dirty) == 0 || !force && now.Sub(b.savedAt) < persistGap {
		return nil
	}
	changed := make(map[string]*DaemonSession, len(b.dirty))
	for id := range b.dirty {
		changed[id] = nil
		if e, ok := b.byID[id]; ok {
			s := copySession(e.s)
			changed[id] = &s
		}
	}
	clear(b.dirty)
	b.savedAt = now
	return changed
}

// Keep loads the sessions of db. Save writes their changes there. Call it before the first use.
// The next hook or Orca poll corrects a stale session.
func (b *Book) Keep(ctx context.Context, db *store.DB) error {
	docs, err := db.Docs(sessionKind).All(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.db = db
	errs := []error{err}
	for _, d := range docs {
		var s DaemonSession
		if err := json.Unmarshal(d.Body, &s); err != nil {
			errs = append(errs, fmt.Errorf("session %s: %w", d.ID, err))
			continue
		}
		s.Machine = b.machine
		e := &entry{s: s, sent: s}
		// Give the first Orca poll time to report the session again.
		if slices.Contains(s.Sources, string(FromOrca)) {
			e.lastOrca = b.clock()
		}
		b.byID[s.ID] = e
	}
	return errors.Join(errs...)
}

func copySession(s DaemonSession) DaemonSession {
	s.Sources = append([]string{}, s.Sources...)
	s.EnvKeys = slices.Clone(s.EnvKeys)
	if s.Auto != nil {
		a := *s.Auto
		s.Auto = &a
	}
	s.Limit = cloneLimit(s.Limit)
	return s
}
