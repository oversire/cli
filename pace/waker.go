package pace

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/session/keepgoing"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/worker"
)

// Planner plans the resume of a session of the book (keepgoing.Resumer).
type Planner interface {
	PlanPace(id string, wake time.Time, text string) (wire.DaemonSession, error)
	Expect(id, text string)
}

// LimitBook is the session book part that the Waker reads and writes (session.Book).
type LimitBook interface {
	Get(id string) (wire.DaemonSession, bool)
	ByHarness(harnessSession string) (wire.DaemonSession, bool)
	Apply(p session.Patch)
	ClearLimit(id string) bool
	UpdateLimit(id string, f func(*wire.SessionLimit)) bool
	Watch() (<-chan string, func())
}

// Sender sends a text to a session as the daemon (cmd/oversire.paceSend).
type Sender interface {
	Send(ctx context.Context, s wire.DaemonSession, text string) error
}

// WorkerWaker wakes and escalates a worker record (worker.Engine).
type WorkerWaker interface {
	Wake(ctx context.Context, ref, text string) error
	Escalate(ctx context.Context, ref, question string, reason worker.EscalationReason) error
}

// Heads reads the repos of a worktree group (review.Git). Commits of a repo are newest first.
type Heads interface {
	GroupRepos(ctx context.Context, root, key string) ([]wire.ReviewRepo, bool, error)
}

// EventAdder takes the event rows (capture.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, session string, d wire.EventDraft)
}

// WakeTick is the time between two passes of the Waker when nothing changes.
const WakeTick = 30 * time.Second

// wakePoll is the time between two answers of Wait when nothing changes.
const wakePoll = time.Second

// Waker parks the automatic work at the reserve of the pace and wakes it when the pace allows (OVERSIRE-1148). It
// implements hooks.QuestionSink.
type Waker struct {
	Log *slog.Logger

	model    Reader
	reg      *Registry
	book     LimitBook
	plan     Planner
	send     Sender
	workers  WorkerWaker
	heads    Heads
	events   EventAdder
	settings func() wire.AfterLimitSettings
	clock    func() time.Time
	ctx      context.Context
}

// NewWaker makes a Waker. clock nil is time.Now.
func NewWaker(m Reader, reg *Registry, book LimitBook, plan Planner, send Sender, workers WorkerWaker, heads Heads, ev EventAdder,
	settings func() wire.AfterLimitSettings, clock func() time.Time) *Waker {
	if clock == nil {
		clock = time.Now
	}
	return &Waker{Log: slog.Default(), model: m, reg: reg, book: book, plan: plan, send: send, workers: workers, heads: heads,
		events: ev, settings: settings, clock: clock}
}

// Run parks and wakes at each change of the model, the book and the registry, and each WakeTick.
func (w *Waker) Run(ctx context.Context) error {
	w.ctx = ctx
	model, stopModel := w.model.Watch()
	defer stopModel()
	book, stopBook := w.book.Watch()
	defer stopBook()
	reg, stopReg := w.reg.Watch()
	defer stopReg()
	t := time.NewTicker(WakeTick)
	defer t.Stop()
	for {
		w.pass(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-model:
			drain(model)
		case <-book:
			drain(book)
		case <-reg:
			drain(reg)
		case <-t.C:
		}
	}
}

// drain empties a channel of signals.
func drain[T any](ch <-chan T) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func (w *Waker) pass(ctx context.Context) {
	now := w.clock().UTC()
	for _, a := range w.reg.Entries(now) {
		if err := w.each(ctx, a, now); err != nil {
			w.Log.Warn("pace: cannot park or wake", "entry", a.ID, "err", err)
		}
	}
}

// each moves one entry: a parked entry wakes when the pace allows, a woken entry ends its wake, and an entry whose
// turn ended in park parks.
func (w *Waker) each(ctx context.Context, a Assessed, now time.Time) error {
	s, _ := w.book.Get(a.ID)
	switch {
	case a.parked():
		return w.parked(ctx, a, s, now)
	case a.Woke != nil:
		if !w.woken(a, s) {
			return nil
		}
		if mayPark(a, s) {
			return w.park(ctx, a, s, now, true)
		}
		return nil
	}
	if mayPark(a, s) {
		return w.park(ctx, a, s, now, false)
	}
	return nil
}

// parked wakes a parked entry when the pace allows. A park that ended in another way goes: a prompt of the user, the
// answer to an escalation, or the end of the session. A subagent in Needs you goes when its park is over.
func (w *Waker) parked(ctx context.Context, a Assessed, s wire.DaemonSession, now time.Time) error {
	if a.Kind == KindSession && !paceLimited(s) {
		if s.Limit != nil && s.Limit.Provider == wire.LimitProviderPace && s.State != wire.PhaseLimited {
			// A fact of the pace that outlived its park: the answer to an escalation, a turn that ended with a question.
			w.book.ClearLimit(a.ID)
		}
		w.reg.Update(a.ID, func(e *Entry) { e.Parked, e.Woke, e.Continues, e.NoWork, e.NeedsYou = nil, nil, 0, 0, false })
		return nil
	}
	if a.NeedsYou {
		// The park is over: the next park of a subagent is a new count.
		if a.Kind == KindSubagent && a.Stage != StagePark {
			w.reg.Update(a.ID, func(e *Entry) { e.Parked, e.Woke, e.Continues, e.NoWork, e.NeedsYou = nil, nil, 0, 0, false })
		}
		return nil
	}
	if !canWake(a, w.model.Settings(), now) {
		return nil
	}
	return w.wake(ctx, a, s, now)
}

// woken tells if the wake of an entry is over, so that a new park may follow. A subagent leaves the Continue list
// of Wait at its next call. The wake of a session is over when its limit is gone. The turn of a wake that began,
// or ended, with no hook to clear the limit loses its limit here. Woke stays until the next park: that park then
// counts the work since the wake.
func (w *Waker) woken(a Assessed, s wire.DaemonSession) bool {
	switch {
	case a.Kind == KindSubagent:
		return a.Seen.After(*a.Woke)
	case s.Limit == nil:
		return true
	case s.State == wire.PhaseLimited && s.Limit.Resume != wire.LimitFailed:
		return false // the woken turn did not begin yet, or its hook clears the limit at its end
	case s.State == wire.PhaseLimited:
		w.reg.Update(a.ID, func(e *Entry) { e.Woke = nil }) // the plugin did not send the resume: parked again
		return false
	case s.State == wire.PhaseWorking && s.Limit.Resume == wire.LimitSent:
		return false
	}
	w.book.ClearLimit(a.ID)
	return true
}

// mayPark tells if the entry parks now. A subagent parks when the stage is park and the gate answered park to it
// or a call was refused in this park. A session parks when its turn ended: it said PARKED, or the gate refused its
// calls. A worker that reported is not parked: it waits for its overseer. A Claude or Codex session in a terminal
// is not parked: the daemon cannot send to it.
func mayPark(a Assessed, s wire.DaemonSession) bool {
	if a.Stage != StagePark {
		return false
	}
	if a.Kind == KindSubagent {
		return a.ParkRefusals > 0 || a.GatePark != nil
	}
	if a.Worker != "" && a.Worker != worker.StateWorking || s.Runtime == wire.RuntimeCLI && !isOpenCode(a.Harness) {
		return false
	}
	return s.State == wire.PhaseDone || s.State == wire.PhaseWaiting && s.Reason == wire.ReasonTurnEnd
}

// paceLimited tells if the pace parks the session in the book.
func paceLimited(s wire.DaemonSession) bool {
	return s.State == wire.PhaseLimited && s.Limit != nil && s.Limit.Provider == wire.LimitProviderPace
}

// canWake tells if the pace allows a wake now: the account is off, unknown, unread or failed (they never park); or
// with wake reset, its reset time came and no window is at its reserve; or with wake pace, it is on pace.
func canWake(a Assessed, s wire.PaceSettings, now time.Time) bool {
	switch {
	case !a.Known, a.State == wire.PaceOff, a.State == wire.PaceUnread, a.State == wire.PaceFailed:
		return true
	case a.State == wire.PaceAtReserve:
		return false
	case s.Wake == wire.PaceWakeReset:
		return a.Entry.Until != nil && !now.Before(*a.Entry.Until) // the wake time of the park
	}
	return a.State == wire.PaceOnPace
}

// park marks the entry parked, parks its session in the book, and writes pace.parked. afterWake: this park follows
// a wake. With no new commit since that wake, the entry did no work; at the cap it goes to Needs you.
func (w *Waker) park(ctx context.Context, a Assessed, s wire.DaemonSession, now time.Time, afterWake bool) error {
	heads := w.readHeads(ctx, a)
	noWork, continues := 0, 0
	if afterWake {
		noWork, continues = a.NoWork+1, a.Continues
		if !maps.Equal(heads, a.Heads) {
			noWork, continues = 0, 0
		}
	}
	stop := noWork >= w.settings().Cap
	// With no known time, the plan is far ahead: the wake comes from a change of the pace.
	wake := now.Add(keepgoing.MaxAhead)
	if a.Until != nil {
		wake = *a.Until
	}
	w.reg.Update(a.ID, func(e *Entry) {
		e.Parked, e.Woke, e.Until, e.Heads, e.NoWork, e.Continues, e.NeedsYou = &now, nil, a.Until, heads, noWork, continues, stop
	})
	a.Heads = heads
	if a.Kind == KindSession {
		limited, message := wire.PhaseLimited, "Parked by pace: "+a.Label+" at "+num(a.UsedPercent)+"%"
		w.book.Apply(session.Patch{ID: a.ID, Source: session.FromPace, At: now, State: &limited,
			Limit: &wire.SessionLimit{Provider: wire.LimitProviderPace, Message: message, ResetsAt: a.Until}})
		if stop {
			w.book.UpdateLimit(a.ID, func(l *wire.SessionLimit) { l.Resume, l.ResumeAt = wire.LimitStopped, nil })
			if a.Worker == worker.StateWorking {
				question := fmt.Sprintf("%s did no work after %d continues of the pace. Answer to give it %d more, or stop it.", cmp.Or(a.Key, a.ID), noWork, w.settings().Cap)
				if err := w.workers.Escalate(ctx, a.ID, question, worker.ReasonPace); err != nil {
					return err
				}
			}
		} else if _, err := w.plan.PlanPace(a.ID, wake, w.prompt(a)); err != nil {
			return err
		}
	}
	resume := wire.LimitPlanned
	if stop {
		resume = wire.LimitStopped
	}
	until := a.Until
	if until == nil {
		until = &wake
	}
	w.parkedRow(ctx, a, *until, resume, noWork, now)
	return nil
}

// wake continues a parked entry: the plugin sends the prompt at its next tick, the daemon sends it to a worker or a
// session, and a conductor continues a subagent. Each wake counts. A send writes pace.woke; the plugin writes it
// with its LimitResumed.
func (w *Waker) wake(ctx context.Context, a Assessed, s wire.DaemonSession, now time.Time) error {
	prompt := w.prompt(a)
	how := "send"
	switch {
	case a.Kind == KindSubagent:
		how = "conductor"
	case isOpenCode(a.Harness) && s.Runtime != wire.RuntimeOversire:
		how = "plugin"
		if _, err := w.plan.PlanPace(a.ID, now, prompt); err != nil {
			return err
		}
	case a.Worker == worker.StateWorking:
		w.plan.Expect(a.ID, prompt)
		if err := w.workers.Wake(ctx, a.ID, prompt); err != nil {
			return err
		}
	default:
		w.plan.Expect(a.ID, prompt)
		if err := w.send.Send(ctx, s, prompt); err != nil {
			return err
		}
	}
	w.woke(a, now)
	if how != "plugin" {
		w.wokeRow(ctx, a, how, now, a.Continues+1)
	}
	return nil
}

// woke counts the wake of an entry.
func (w *Waker) woke(a Assessed, now time.Time) {
	w.reg.Update(a.ID, func(e *Entry) { e.Woke, e.Continues, e.NeedsYou = &now, e.Continues+1, false })
}

// prompt is the continue prompt of the entry.
func (w *Waker) prompt(a Assessed) string {
	var tool, input string
	if r := a.LastRefused; r != nil {
		tool, input = r.Tool, r.line()
	}
	return ContinuePrompt(ContinueFacts{Key: a.Key, Commit: commitText(a.Heads), Tool: tool, Input: input})
}

// limitCall is the payload of the limit hooks that the Waker reads.
type limitCall struct {
	SessionID string `json:"session_id"`
	OK        bool   `json:"ok"`
}

// OnHook parks a session at once at its Stop, and writes pace.woke when the plugin resumed a parked session.
func (w *Waker) OnHook(ev sessionhooks.Event) {
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var p limitCall
	_ = json.Unmarshal(ev.Payload, &p)
	switch ev.Name {
	case "Stop":
		w.parkAtStop(ctx, ev, p.SessionID)
	case "LimitResumed":
		now := w.clock().UTC()
		if p.OK {
			w.resumed(ev.Session, now)
		}
	}
}

// parkAtStop parks a session at once at the end of its turn, when the stage of its account is park.
func (w *Waker) parkAtStop(ctx context.Context, ev sessionhooks.Event, harnessSession string) {
	if a, _, ok := w.reg.Lookup(sessionhooks.PaceCall{Harness: ev.Harness, Session: harnessSession, Book: ev.Session}); !ok || a.Kind != KindSession || a.Stage != StagePark {
		return
	}
	// Entries knows the worker record and the park answer of the gate.
	now := w.clock().UTC()
	for _, a := range w.reg.Entries(now) {
		if s, _ := w.book.Get(ev.Session); a.ID == ev.Session && mayPark(a, s) {
			_ = w.park(ctx, a, s, now, false)
		}
	}
}

// resumed counts the wake of a parked session that the plugin resumed, and writes pace.woke.
func (w *Waker) resumed(id string, now time.Time) {
	for _, a := range w.reg.Entries(now) {
		if a.ID != id || a.Kind != KindSession || a.Parked == nil {
			continue
		}
		continues := a.Continues
		if a.Woke != nil {
			now = *a.Woke // the pass woke it: this row is its wake
		} else {
			w.woke(a, now)
			continues++
		}
		w.wokeRow(context.Background(), a, "plugin", now, continues)
	}
}

// Wait blocks until the pace says go to the conductor session, or until max. Go: a parked subagent of the conductor
// woke and waits for its continue, or the conductor has no parked subagent and its account is on pace, off, unread
// or failed. With an empty session, each subagent counts.
func (w *Waker) Wait(ctx context.Context, session string, max time.Duration) (wire.PaceWakeAnswer, error) {
	if max <= 0 || max > worker.MaxWait {
		return wire.PaceWakeAnswer{}, server.Refuse(server.Invalid, "The max is above 0 and at most %s.", worker.MaxWait)
	}
	model, stopModel := w.model.Watch()
	defer stopModel()
	reg, stopReg := w.reg.Watch()
	defer stopReg()
	timer := time.NewTimer(max)
	defer timer.Stop()
	tick := time.NewTicker(wakePoll)
	defer tick.Stop()
	for {
		out := w.answer(session, w.clock())
		if out.Verdict == wire.PaceGo {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return wire.PaceWakeAnswer{}, ctx.Err()
		case <-timer.C:
			return out, nil
		case <-model:
			drain(model)
		case <-reg:
			drain(reg)
		case <-tick.C:
		}
	}
}

// answer gives the answer of Wait now.
func (w *Waker) answer(session string, now time.Time) wire.PaceWakeAnswer {
	l := waitList{out: wire.PaceWakeAnswer{Verdict: wire.PaceWait, Accounts: []wire.PaceState{}, Continue: []wire.PaceContinue{}},
		accounts: map[string]wire.PaceState{}}
	for _, a := range w.reg.Entries(now) {
		if a.Kind != KindSubagent || a.Parked == nil || session != "" && a.Parent != session && "cli:"+a.Parent != session {
			continue
		}
		if st, ok := w.model.State(a.Account); ok {
			l.accounts[a.Account] = st
		}
		if a.Woke != nil && !a.NeedsYou && a.Seen.After(*a.Woke) {
			continue // the conductor continued it: it left the list
		}
		l.add(a, w.prompt(a))
	}
	if l.out.Until == nil {
		l.untilFirstWake()
	}
	l.out.Verdict = w.verdict(l, session)
	l.untilFirstWake()
	for _, account := range slices.Sorted(maps.Keys(l.accounts)) {
		l.out.Accounts = append(l.out.Accounts, l.accounts[account])
	}
	return l.out
}

// verdict is go when a subagent waits for its continue, or when nothing is parked and no account holds. In the second
// case it adds the account of the conductor session to the list.
func (w *Waker) verdict(l waitList, session string) string {
	switch {
	case len(l.out.Continue) > 0:
		return wire.PaceGo
	case l.parked:
		return wire.PaceWait
	}
	if s, ok := w.book.ByHarness(session); ok && s.Account != "" {
		if st, ok := w.model.State(s.Account); ok {
			l.accounts[s.Account] = st
		}
	}
	for _, st := range l.accounts {
		if st.State != wire.PaceOnPace && st.State != wire.PaceOff && st.State != wire.PaceUnread && st.State != wire.PaceFailed {
			return wire.PaceWait
		}
	}
	return wire.PaceGo
}

// waitList is the answer of Wait as answer makes it.
type waitList struct {
	out      wire.PaceWakeAnswer
	accounts map[string]wire.PaceState // by account id
	parked   bool                      // a subagent waits for its wake
}

// add puts a parked subagent in the list of its state.
func (l *waitList) add(a Assessed, prompt string) {
	c := wire.PaceContinue{Key: a.Key, Harness: a.Harness, Session: a.Session, Parent: a.Parent, Account: a.Account, Commit: commitText(a.Heads),
		Refused: a.LastRefused.Call(), Prompt: prompt, ParkedAt: *a.Parked, Continues: a.Continues}
	switch {
	case a.NeedsYou:
		l.out.NeedsYou = append(l.out.NeedsYou, c)
	case a.Woke == nil:
		l.parked = true
		if a.Until != nil && (l.out.Until == nil || a.Until.Before(*l.out.Until)) {
			l.out.Until = a.Until
		}
	default:
		l.out.Continue = append(l.out.Continue, c)
	}
}

// untilFirstWake moves Until to the first wake time of the accounts.
func (l *waitList) untilFirstWake() {
	for _, st := range l.accounts {
		if st.WakeAt != nil && (l.out.Until == nil || st.WakeAt.Before(*l.out.Until)) {
			l.out.Until = st.WakeAt
		}
	}
}

// Routes are the pace wait route. The CLI on this machine calls it.
func (w *Waker) Routes() []server.Route {
	return []server.Route{{Pattern: "GET /v1/pace/wait", Access: server.LoopbackOnly, Handle: w.serveWait}}
}

func (w *Waker) serveWait(rw http.ResponseWriter, req *http.Request) {
	max := worker.MaxWait
	if raw := req.URL.Query().Get("max"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			server.WriteError(rw, http.StatusBadRequest, "The max is not a duration.")
			return
		}
		max = d
	}
	out, err := w.Wait(req.Context(), req.URL.Query().Get("session"), max)
	if err != nil {
		server.Fail(rw, err)
		return
	}
	server.WriteJSON(rw, http.StatusOK, out)
}

// heads gives the last commit of each repo of the worktree group of a session entry, else of the session of the
// parent of a subagent. A session with no group gives no heads.
func (w *Waker) readHeads(ctx context.Context, a Assessed) map[string]string {
	heads := map[string]string{}
	s, _ := w.book.Get(a.ID)
	if a.Kind == KindSubagent {
		if parent, ok := w.book.ByHarness(a.Parent); ok {
			s = parent
		} else {
			s, _ = w.book.Get(a.Book)
		}
	}
	if root, name, ok := ticket.GroupOf(cmp.Or(s.Cwd, s.Repo)); ok && w.heads != nil {
		repos, _, err := w.heads.GroupRepos(ctx, root, name)
		if err != nil {
			w.Log.Warn("pace: cannot read the commits of the group", "group", name, "err", err)
		}
		for _, r := range repos {
			heads[r.Name] = ""
			if len(r.Commits) > 0 {
				heads[r.Name] = r.Commits[0].SHA
			}
		}
	}
	return heads
}

// parkedPayload is the pace.parked payload.
type parkedPayload struct {
	Account        string           `json:"account"`
	Window         string           `json:"window,omitempty"`
	UsedPercent    float64          `json:"usedPercent,omitempty"`
	ReservePercent float64          `json:"reservePercent,omitempty"`
	Until          *time.Time       `json:"until,omitempty"`
	Session        string           `json:"session,omitempty"`
	Kind           EntryKind        `json:"kind"`
	Resume         wire.LimitResume `json:"resume"`
	NoWork         int              `json:"noWork,omitempty"`
}

// wokePayload is the pace.woke payload.
type wokePayload struct {
	Account   string    `json:"account"`
	How       string    `json:"how"`
	Session   string    `json:"session,omitempty"`
	Kind      EntryKind `json:"kind,omitempty"`
	WaitedSec int       `json:"waitedSec"`
	Continues int       `json:"continues"`
}

func (w *Waker) parkedRow(ctx context.Context, a Assessed, until time.Time, resume wire.LimitResume, noWork int, now time.Time) {
	if w.events == nil {
		return
	}
	name := cmp.Or(a.Key, a.ID)
	text := fmt.Sprintf("Parked %s: %s at %s%%, wake at %s", name, a.Label, num(a.UsedPercent), until.In(time.Local).Format("15:04"))
	if resume == wire.LimitStopped {
		text = fmt.Sprintf("Parked %s: %s at %s%%, needs you: no work after %d continues", name, a.Label, num(a.UsedPercent), noWork)
	}
	p := parkedPayload{Account: a.Account, Window: a.Window, UsedPercent: a.UsedPercent, ReservePercent: a.ReservePercent, Until: a.Until,
		Session: a.ID, Kind: a.Kind, Resume: resume, NoWork: noWork}
	w.events.AddSession(ctx, a.Book, wire.EventDraft{ID: "pace:" + a.ID + ":parked:" + strconv.FormatInt(now.Unix(), 10), At: now, Kind: wire.KindPaceParked,
		Item: a.Key, ActorType: wire.ActorSystem, Actor: rowActor, Via: rowVia, Summary: wire.Clip(text, wire.MaxEventSummary), Payload: payload(p)})
}

func (w *Waker) wokeRow(ctx context.Context, a Assessed, how string, woke time.Time, continues int) {
	if w.events == nil {
		return
	}
	waited := 0
	if a.Parked != nil {
		waited = max(0, int(woke.Sub(*a.Parked).Seconds()))
	}
	p := wokePayload{Account: a.Account, How: how, Session: a.ID, Kind: a.Kind, WaitedSec: waited, Continues: continues}
	w.events.AddSession(ctx, a.Book, wire.EventDraft{ID: "pace:" + a.ID + ":woke:" + strconv.FormatInt(woke.Unix(), 10), At: woke, Kind: wire.KindPaceWoke,
		Item: a.Key, ActorType: wire.ActorSystem, Actor: rowActor, Via: rowVia,
		Summary: "Woke " + cmp.Or(a.Key, a.ID) + ": " + a.Label + " back on pace", Payload: payload(p)})
}
