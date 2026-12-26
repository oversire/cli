package worker

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// The page size of a read.
const (
	DefaultLimit = 200
	MaxLimit     = 1000
)

// escalationPrefix starts the id of a question that the daemon asks the user (internal/adapter/visor).
const escalationPrefix = "esc-"

// maxRequest is the length of the open request in the header, in characters.
const maxRequest = 200

// The limits of Wait and Brief.
const (
	MaxWait          = 25 * time.Second // one wait call stops before the 30 s client timeout
	DefaultPoll      = 2 * time.Second
	DefaultStall     = 10 * time.Minute
	DefaultStallTool = 30 * time.Minute
	maxNote          = 500 // characters of one note in a brief
	maxFailed        = 5   // failed tools in a brief
)

// Sessions is the session book (session.Book).
type Sessions interface {
	Get(id string) (session.DaemonSession, bool)
	ByKey(runtime, key string) (session.DaemonSession, bool)
	Tool(id string) (tool, input string)
	Watch() (<-chan string, func()) // the id of each changed session
}

// Chats opens the turns of a session (runtime.Registry).
type Chats interface {
	Chat(ctx context.Context, s session.DaemonSession) (runtime.TurnSource, error)
}

// Differ reads the repos of a worktree group (review.Git).
type Differ interface {
	GroupRepos(ctx context.Context, root, key string) ([]review.ReviewRepo, bool, error)
}

// Orders runs the start, send and stop orders of a runtime (orders.Runner).
type Orders interface {
	Launch(ctx context.Context, rt string, o runtime.Order, r session.LaunchRequest) (runtime.Started, error)
	Send(ctx context.Context, rt string, o runtime.Order, p session.SendPayload) error
	Stop(ctx context.Context, rt string, o runtime.Order, s session.SessionRef) error
}

// Oversight reads and escalates the asks of an overseen session (runtime.Registry).
type Oversight interface {
	Inspect(ctx context.Context, s session.DaemonSession) (runtime.Inspection, error)
	Escalate(ctx context.Context, s session.DaemonSession, q *session.RunnerQuestion) error
}

// Pacer asks the pace of the account of a new start (pace.Starts). A hold stops the start.
type Pacer interface {
	Hold(ctx context.Context, item, harness, defined string, work pace.PaceWork) (pace.PaceHold, bool)
}

// Header is the state of a worker at one read.
type Header struct {
	Session string                `json:"session"`
	Key     string                `json:"key,omitempty"`
	Harness string                `json:"harness,omitempty"`
	Model   string                `json:"model,omitempty"`
	State   session.SessionPhase  `json:"state"`
	Reason  session.SessionReason `json:"reason,omitempty"`
	Since   time.Time             `json:"since"`
	First   int                   `json:"first"` // the first and the last seq of the turns of the read; 0 with no turns
	Last    int                   `json:"last"`
	Tokens  int64                 `json:"tokens,omitempty"`
	Request string                `json:"request,omitempty"` // the open permission or question
	Verdict string                `json:"verdict,omitempty"` // the done or blocked report of the worker
	Note    string                `json:"note,omitempty"`
	Repos   []review.ReviewRepo   `json:"repos,omitempty"`
}

// Read is the answer of GET /v1/workers/{id}/read. Next is the cursor to commit after the reader shows the turns.
type Read struct {
	Header Header                `json:"header"`
	Turns  []session.SessionTurn `json:"turns"`
	Next   int                   `json:"next"`
}

// Cursor is the body of PUT /v1/workers/{id}/cursors/{reader}.
type Cursor struct {
	Seq int `json:"seq"`
}

// Engine reads the turns of worker sessions for each reader and keeps the cursor of each reader.
type Engine struct {
	Log       *slog.Logger
	Poll      time.Duration // the time between two checks in Wait, besides the check at each change of the session
	Stall     time.Duration // a working session with no turn for this time is stalled
	StallTool time.Duration // a running tool keeps off a stall for this time
	Tick      time.Duration // the time between two checks in Run

	store    *Store
	sessions Sessions
	chats    Chats
	diff     Differ
	orders   Orders
	watch    Oversight
	pace     Pacer
	notify   func(Change)
	now      func() time.Time

	mu     sync.Mutex      // the records
	posted map[string]bool // the sessions whose open escalation lives in the runtime
}

func NewEngine(store *Store, sessions Sessions, chats Chats, diff Differ, orders Orders, watch Oversight, notify func(Change), now func() time.Time) *Engine {
	if now == nil {
		now = time.Now
	}
	if notify == nil {
		notify = func(Change) {}
	}
	return &Engine{Log: slog.Default(), Poll: DefaultPoll, Stall: DefaultStall, StallTool: DefaultStallTool, Tick: DefaultTick,
		store: store, sessions: sessions, chats: chats, diff: diff, orders: orders, watch: watch, notify: notify, now: now, posted: map[string]bool{}}
}

// WithPace gives the engine the pace of a new start. Without it, a start never waits.
func (e *Engine) WithPace(p Pacer) *Engine {
	e.pace = p
	return e
}

// Resolve finds the session of a ref: a session id, or an item key. A stopped session is found
// through the store, because a stop clears its key in the book.
func (e *Engine) Resolve(ref string) (session.DaemonSession, error) {
	if s, ok := e.sessions.Get(ref); ok {
		return s, nil
	}
	key := "work:" + strings.ToUpper(ref)
	if s, ok := e.sessions.ByKey(agent.RuntimeOversire, key); ok {
		return s, nil
	}
	e.mu.Lock()
	rec, ok, err := e.store.ByKey(key)
	e.mu.Unlock()
	if err != nil {
		return session.DaemonSession{}, err
	}
	if ok {
		if s, ok := e.sessions.Get(rec.Session); ok {
			return s, nil
		}
	}
	return session.DaemonSession{}, app.Refuse(app.NotFound, "There is no worker session %s.", ref)
}

// session resolves ref and checks that the session is on the oversire runtime.
func (e *Engine) session(ref string) (session.DaemonSession, error) {
	s, err := e.Resolve(ref)
	if err != nil {
		return s, err
	}
	if s.Runtime != agent.RuntimeOversire {
		return s, app.Refuse(app.Conflict, "The session %s runs on the %s runtime. A worker runs on the oversire runtime.", s.ID, s.Runtime)
	}
	return s, nil
}

// Read gives the turns of the session after the cursor of the reader, at most limit. 0 is the default limit.
func (e *Engine) Read(ctx context.Context, ref, reader string, limit int) (Read, error) {
	if reader == "" {
		return Read{}, app.Refuse(app.Invalid, "Give the reader.")
	}
	if limit < 0 || limit > MaxLimit {
		return Read{}, app.Refuse(app.Invalid, "The limit is 1 to %d.", MaxLimit)
	}
	if limit == 0 {
		limit = DefaultLimit
	}
	ses, err := e.session(ref)
	if err != nil {
		return Read{}, err
	}
	rec, err := e.remember(ses)
	if err != nil {
		return Read{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	src, err := openTurns(ctx, e.chats, ses)
	if err != nil {
		return Read{}, err
	}
	cursor := rec.Cursors[reader]
	history, _, err := src.Turns(ctx, cursor)
	if err != nil {
		return Read{}, err
	}
	turns := history[:min(limit, len(history))]
	out := Read{Header: e.header(ctx, ses, rec, turns), Turns: turns, Next: next(turns, cursor)}
	if out.Turns == nil {
		out.Turns = []session.SessionTurn{}
	}
	return out, nil
}

// openTurns opens the turns of a session.
func openTurns(ctx context.Context, chats Chats, ses session.DaemonSession) (runtime.TurnSource, error) {
	src, err := chats.Chat(ctx, ses)
	if errors.Is(err, runtime.ErrNoView) {
		return nil, app.Refuse(app.Conflict, "The session %s has no turns.", ses.ID)
	}
	return src, err
}

// next is the cursor after the turns. It stops before the first running tool, because a tool turn
// changes in place with the same seq.
func next(turns []session.SessionTurn, cursor int) int {
	n := cursor
	for _, t := range turns {
		if t.Tool != nil && t.Tool.Status == session.ToolRunning {
			return max(n, t.Seq-1)
		}
		n = max(n, t.Seq)
	}
	return n
}

// remember loads the record of the session and keeps its start key.
func (e *Engine) remember(ses session.DaemonSession) (Record, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec, err := e.store.Load(ses.ID)
	if err != nil {
		return Record{}, err
	}
	if ses.Key != "" && rec.Key != ses.Key {
		rec.Session, rec.Key, rec.UpdatedAt = ses.ID, ses.Key, e.now().UTC()
		if err := e.store.Save(rec); err != nil {
			return Record{}, err
		}
	}
	return rec, nil
}

// Commit sets the cursor of the reader. The reader runs it after it shows the turns.
func (e *Engine) Commit(ref, reader string, seq int) error {
	if reader == "" {
		return app.Refuse(app.Invalid, "Give the reader.")
	}
	if seq < 0 {
		return app.Refuse(app.Invalid, "The seq is 0 or more.")
	}
	ses, err := e.session(ref)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	rec, err := e.store.Load(ses.ID)
	if err != nil {
		return err
	}
	rec.Session = ses.ID
	if ses.Key != "" {
		rec.Key = ses.Key
	}
	if rec.Cursors == nil {
		rec.Cursors = map[string]int{}
	}
	rec.Cursors[reader] = seq
	rec.UpdatedAt = e.now().UTC()
	return e.store.Save(rec)
}

func (e *Engine) header(ctx context.Context, ses session.DaemonSession, rec Record, turns []session.SessionTurn) Header {
	h := Header{Session: ses.ID, Key: ses.Key, Harness: ses.Harness, Model: ses.Model, State: ses.State, Reason: ses.Reason, Since: ses.StateSince}
	if h.Key == "" {
		h.Key = rec.Key
	}
	if len(turns) > 0 {
		h.First, h.Last = turns[0].Seq, turns[len(turns)-1].Seq
	}
	if rec.State == StateAwaitingCheck || rec.State == StateBlocked {
		h.Verdict, h.Note = rec.Verdict, rec.Note
	}
	insp, inspected := e.inspect(ctx, ses)
	if inspected {
		h.Tokens = insp.Tokens
		h.Request = requestOf(insp.Session)
	}
	if h.Request == "" {
		switch ses.Reason {
		case session.ReasonPermission:
			tool, input := e.sessions.Tool(ses.ID)
			h.Request = app.Clip(strings.TrimSpace("permission "+tool+" "+input), maxRequest)
		case session.ReasonQuestion:
			h.Request = strings.TrimSpace("question " + ses.Question)
		}
	}
	if root, name, ok := session.GroupOf(ses.Repo); ok {
		repos, found, err := e.diff.GroupRepos(ctx, root, name)
		if err != nil {
			e.Log.WarnContext(ctx, "worker group repos", "session", ses.ID, "err", err)
		}
		if found {
			h.Repos = repos
		}
	}
	return h
}

// inspect reads the session from its runtime. It is false when the runtime cannot say.
func (e *Engine) inspect(ctx context.Context, ses session.DaemonSession) (runtime.Inspection, bool) {
	if e.watch == nil {
		return runtime.Inspection{}, false
	}
	insp, err := e.watch.Inspect(ctx, ses)
	if err != nil {
		if !errors.Is(err, runtime.ErrUnsupported) && !errors.Is(err, runtime.ErrNotFound) {
			e.Log.WarnContext(ctx, "worker inspect", "session", ses.ID, "err", err)
		}
		return runtime.Inspection{}, false
	}
	return insp, true
}

// requestOf names the open permission or question of a runner session. The id is the argument of worker answer.
func requestOf(s session.RunnerSession) string {
	switch {
	case s.Permission != nil:
		return strings.TrimSpace("permission " + s.Permission.ID + " " + app.Clip(strings.TrimSpace(s.Permission.Tool+" "+s.Permission.Text), maxRequest))
	case s.Question != nil && len(s.Question.Items) > 0:
		return strings.TrimSpace("question " + s.Question.ID + " " + app.Clip(s.Question.Items[0].Text, maxRequest))
	case s.Question != nil:
		return "question " + s.Question.ID
	}
	return ""
}

// WakeReason tells why Wait returned.
type WakeReason string

const (
	WakeInput      WakeReason = "input"      // the turn ended; the worker waits for input
	WakePermission WakeReason = "permission" // the worker asks for a permission
	WakeQuestion   WakeReason = "question"   // the worker asks a question
	WakeDone       WakeReason = "done"
	WakeFailed     WakeReason = "failed"
	WakeStall      WakeReason = "stall"
	WakeNone       WakeReason = "none" // the wait ended at max with no change
)

// Wake is the answer of GET /v1/workers/{id}/wait.
type Wake struct {
	Reason WakeReason `json:"reason"`
	Header Header     `json:"header"`
}

// wakeFor maps the state of a session to a wake reason. WakeNone means the worker needs no action.
func wakeFor(s session.DaemonSession) WakeReason {
	switch s.State {
	case session.PhaseDone:
		return WakeDone
	case session.PhaseFailed:
		return WakeFailed
	case session.PhaseLimited:
		return WakeNone
	case session.PhaseWaiting:
		switch s.Reason {
		case session.ReasonTurnEnd, session.ReasonInterrupted:
			return WakeInput
		case session.ReasonPermission:
			return WakePermission
		case session.ReasonQuestion:
			return WakeQuestion
		}
	}
	return WakeNone
}

// Wait blocks until the worker needs an action, or until max. It checks at each change of the session and every Poll.
func (e *Engine) Wait(ctx context.Context, ref string, max time.Duration) (Wake, error) {
	if max <= 0 || max > MaxWait {
		return Wake{}, app.Refuse(app.Invalid, "The max is above 0 and at most %s.", MaxWait)
	}
	changes, stopWatch := e.sessions.Watch()
	defer stopWatch()
	ses, err := e.session(ref)
	if err != nil {
		return Wake{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.NewTimer(max)
	defer timer.Stop()
	tick := time.NewTicker(e.Poll)
	defer tick.Stop()
	var tail lastTurn
	for {
		reason, err := e.reasonNow(ctx, ses, &tail)
		if err != nil {
			return Wake{}, err
		}
		if reason != WakeNone {
			return e.wake(ctx, ses, reason)
		}
		end, err := pause(ctx, ses.ID, changes, tick.C, timer.C)
		if err != nil {
			return Wake{}, err
		}
		if end {
			return e.wake(ctx, ses, WakeNone)
		}
		if ses, err = e.session(ref); err != nil {
			return Wake{}, err
		}
	}
}

// reasonNow is wakeOf, and also WakeStall for a working session with no turn for too long.
func (e *Engine) reasonNow(ctx context.Context, ses session.DaemonSession, tail *lastTurn) (WakeReason, error) {
	reason, err := e.wakeOf(ctx, ses)
	if err != nil || reason != WakeNone || ses.State != session.PhaseWorking {
		return reason, err
	}
	if err := tail.update(ctx, e.chats, ses); err != nil {
		return WakeNone, err
	}
	if e.stalled(ses, *tail) {
		return WakeStall, nil
	}
	return WakeNone, nil
}

// pause waits for the next check of the session id: a tick, or a change of it. It is true at the end of the wait.
func pause(ctx context.Context, id string, changes <-chan string, tick, end <-chan time.Time) (bool, error) {
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-end:
			return true, nil
		case <-tick:
			return false, nil
		case changed := <-changes:
			if changed == id {
				return false, nil
			}
		}
	}
}

// wakeOf tells what the worker needs now. A worker that reported done or blocked needs a check.
// An overseen session takes its state from the runtime, because the book does not show the hidden asks.
func (e *Engine) wakeOf(ctx context.Context, ses session.DaemonSession) (WakeReason, error) {
	e.mu.Lock()
	rec, err := e.store.Load(ses.ID)
	e.mu.Unlock()
	if err != nil {
		return WakeNone, err
	}
	if rec.State == StateAwaitingCheck || rec.State == StateBlocked {
		return WakeDone, nil
	}
	if ses.Overseer != "" {
		if insp, ok := e.inspect(ctx, ses); ok {
			return wakeOverseen(insp.Session), nil
		}
	}
	return wakeFor(ses), nil
}

// wakeOverseen maps a runner session to a wake reason. An open escalation waits for the user, so it gives no wake.
func wakeOverseen(s session.RunnerSession) WakeReason {
	switch {
	case s.State == session.SessionDone:
		return WakeDone
	case s.State == session.SessionFailed:
		return WakeFailed
	case s.Permission != nil || s.State == session.SessionWaitingPermission:
		return WakePermission
	case s.Question != nil && strings.HasPrefix(s.Question.ID, escalationPrefix):
		return WakeNone
	case s.Question != nil:
		return WakeQuestion
	case s.State == session.SessionWaitingInput:
		return WakeInput
	}
	return WakeNone
}

func (e *Engine) wake(ctx context.Context, ses session.DaemonSession, r WakeReason) (Wake, error) {
	rec, err := e.remember(ses)
	if err != nil {
		return Wake{}, err
	}
	return Wake{Reason: r, Header: e.header(ctx, ses, rec, nil)}, nil
}

// stalled tells if a working session has had no turn for Stall. A running tool counts as
// activity for StallTool. A session with no turn counts from the start of its state.
func (e *Engine) stalled(ses session.DaemonSession, t lastTurn) bool {
	at, limit := ses.StateSince, e.Stall
	if t.ok {
		at = t.turn.At
		if t.turn.Tool != nil && t.turn.Tool.Status == session.ToolRunning {
			limit = e.StallTool
		}
	}
	return !at.IsZero() && e.now().Sub(at) > limit
}

// lastTurn follows the last turn of a session. A tool turn changes in place, so each update
// reads again from the turn before the last.
type lastTurn struct {
	src   runtime.TurnSource
	after int
	turn  session.SessionTurn
	ok    bool
}

func (l *lastTurn) update(ctx context.Context, chats Chats, ses session.DaemonSession) error {
	if l.src == nil {
		src, err := openTurns(ctx, chats, ses)
		if err != nil {
			return err
		}
		l.src = src
	}
	ctx, cancel := context.WithCancel(ctx) // ends the live feed of this call
	defer cancel()
	turns, _, err := l.src.Turns(ctx, l.after)
	if err != nil {
		return err
	}
	if len(turns) > 0 {
		l.turn, l.ok = turns[len(turns)-1], true
		l.after = max(l.turn.Seq-1, 0)
	}
	return nil
}

// Brief is a short summary of a run for a new overseer.
type Brief struct {
	Header Header                `json:"header"`
	Plan   string                `json:"plan"`   // the first user turn
	Notes  []session.SessionTurn `json:"notes"`  // the later user turns of the overseer and the user, clipped
	Last   string                `json:"last"`   // the last agent text
	Failed []session.SessionTurn `json:"failed"` // the last failed tools
}

// Brief builds the brief of a worker from all its turns.
func (e *Engine) Brief(ctx context.Context, ref string) (Brief, error) {
	ses, err := e.session(ref)
	if err != nil {
		return Brief{}, err
	}
	rec, err := e.remember(ses)
	if err != nil {
		return Brief{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	src, err := openTurns(ctx, e.chats, ses)
	if err != nil {
		return Brief{}, err
	}
	turns, _, err := src.Turns(ctx, 0)
	if err != nil {
		return Brief{}, err
	}
	b := Brief{Header: e.header(ctx, ses, rec, turns), Notes: []session.SessionTurn{}, Failed: []session.SessionTurn{}}
	planned := false
	for _, t := range turns {
		switch {
		case t.Role == session.RoleUser && !planned:
			b.Plan, planned = t.Text, true
		case t.Role == session.RoleUser && t.Origin != session.OriginSystem:
			t.Text = app.Clip(t.Text, maxNote)
			b.Notes = append(b.Notes, t)
		case t.Role == session.RoleAssistant && t.Tool == nil && strings.TrimSpace(t.Text) != "":
			b.Last = t.Text
		case t.Tool != nil && t.Tool.Status == session.ToolFailed:
			b.Failed = append(b.Failed, t)
		}
	}
	b.Failed = b.Failed[max(0, len(b.Failed)-maxFailed):]
	return b, nil
}
