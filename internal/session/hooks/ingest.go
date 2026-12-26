package hooks

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/digest"
)

// MaxSpool is the largest size of the hook spool.
const MaxSpool = 5 << 20

const (
	heldFor       = 30 * time.Second
	heldTick      = 5 * time.Second
	unboundFor    = 24 * time.Hour
	maxHeldCalls  = 32
	maxHeldGroups = 64
	maxUnbound    = 256
)

type holdGroup struct {
	calls            []heldCall
	first            time.Time
	replaying, toCLI bool
}

type heldCall struct {
	harness string
	call    session.HookCall
	at      time.Time
}

// QuestionSink gets each hook event after the book applied it (questions.Channel).
type QuestionSink interface{ OnHook(ev Event) }

// Hinter gets the pane after each patch of an Orca pane.
type Hinter interface{ HintPane(pane string) }

// Answerer gives the answer of a hook call to the harness (POST /v1/hooks/{harness}).
type Answerer interface {
	Answer(ev Event) session.HookAnswer
}

// PaceCall is one PreToolUse call for the pace registry. Book is the session book id: OVERSIRE_SESSION, else BookID.
type PaceCall struct {
	Harness, Session, Agent, Book, Tool, Redirect string
	Input                                         json.RawMessage
	At                                            time.Time
}

// PaceSink gets each live PreToolUse call, also of a session of the oversire runtime (pace.Registry).
type PaceSink interface {
	PreTool(c PaceCall)
}

// FeedCall is a hook call that can take a text. Session is the book id.
type FeedCall struct {
	Harness, Event, Session, HarnessSession string
	Confirm                                 bool
}

// Inbox has a text for a session. Take gives the oldest queued text and claims it: delivered at once, or sending
// when c.Confirm. Settle ends a sending claim.
type Inbox interface {
	Take(ctx context.Context, c FeedCall) (FeedItem, bool)
	Settle(ctx context.Context, harnessSession, batch string, ok bool, reason string)
}

// Ingest turns hook calls into patches of the session book. It implements the hook sink of the daemon.
type Ingest struct {
	book      *session.Book
	questions QuestionSink
	sinks     []QuestionSink
	pace      PaceSink
	answerer  Answerer
	inbox     Inbox
	ownPrompt func(session, prompt string) bool
	byName    map[string]Harness
	clock     func() time.Time
	hinter    Hinter
	watch     *Watch
	rec       *recorder
	spans     SpanAdder
	// lastMessage reads the last reply from a transcript when the Stop payload has none.
	lastMessage func(harness, transcript string) (string, bool)

	mu          sync.Mutex
	transcripts map[string]string // session id to transcript_path
	asked       map[string]bool   // a PermissionRequest came in the current turn

	bindMu  sync.Mutex
	held    map[string]*holdGroup
	unbound map[string]time.Time
}

// NewIngest takes all harnesses when hs is empty. questions can be nil.
func NewIngest(book *session.Book, questions QuestionSink, hs ...Harness) *Ingest {
	if len(hs) == 0 {
		hs = append(Harnesses(), Aliases()...)
	}
	g := &Ingest{book: book, questions: questions, byName: map[string]Harness{}, clock: time.Now,
		lastMessage: transcriptLastMessage, transcripts: map[string]string{}, asked: map[string]bool{},
		held: map[string]*holdGroup{}, unbound: map[string]time.Time{}}
	for _, h := range hs {
		g.byName[h.Name()] = h
	}
	return g
}

// WithHinter sets the hinter. nil turns it off.
func (g *Ingest) WithHinter(h Hinter) *Ingest {
	g.hinter = h
	return g
}

// WithWatch tells w of each hook call. nil turns it off.
func (g *Ingest) WithWatch(w *Watch) *Ingest {
	g.watch = w
	return g
}

// WithEvents sends the event rows of each hook call to a. nil turns it off.
func (g *Ingest) WithEvents(a EventAdder) *Ingest {
	g.rec = nil
	if a != nil {
		g.rec = newRecorder(a)
		g.rec.spans = g.spans
	}
	return g
}

// WithSpans sends the "you" spans of the hook calls to a. It stays set when WithEvents runs again. nil turns it off.
func (g *Ingest) WithSpans(a SpanAdder) *Ingest {
	g.spans = a
	if g.rec != nil {
		g.rec.spans = a
	}
	return g
}

// Decided tells that you answered the oldest open approval of a book session at at, through the app or Keep going.
func (g *Ingest) Decided(session string, at time.Time) {
	if g.rec == nil || g.spans == nil {
		return
	}
	if spans := g.rec.decided(session, at); len(spans) > 0 {
		g.spans.AddYouSpans(spans)
	}
}

// AlsoTo adds a sink that gets each hook event after the question sink.
func (g *Ingest) AlsoTo(s QuestionSink) *Ingest {
	g.sinks = append(g.sinks, s)
	return g
}

// WithPace sends each live PreToolUse call to s. nil turns it off.
func (g *Ingest) WithPace(s PaceSink) *Ingest {
	g.pace = s
	return g
}

// WithAnswerer sets the answerer of the hook calls. nil turns it off.
func (g *Ingest) WithAnswerer(a Answerer) *Ingest {
	g.answerer = a
	return g
}

// WithInbox sets the inbox of the texts that the hooks give to the agents. nil turns it off.
func (g *Ingest) WithInbox(in Inbox) *Ingest {
	g.inbox = in
	return g
}

// WithPromptSource sets the check for a prompt that the daemon typed. The recorder writes no prompt row for it.
// It stays set when WithEvents runs again.
func (g *Ingest) WithPromptSource(f func(session, prompt string) bool) *Ingest {
	g.ownPrompt = f
	return g
}

// WithClock sets the clock, for tests.
func (g *Ingest) WithClock(c func() time.Time) *Ingest {
	g.clock = c
	return g
}

// Ingest gives each live PreToolUse call to the pace registry, applies one hook call, then asks the inbox for a text
// that the hook gives to the agent. Only Ingest asks: a replayed or a spooled call takes no text.
func (g *Ingest) Ingest(ctx context.Context, harness string, call session.HookCall) (session.HookAnswer, error) {
	at := g.clock()
	g.paceCall(harness, call, at)
	ans, booked, err := g.apply(ctx, harness, call, at, false)
	if err != nil || g.inbox == nil || call.Env.OversireSession != "" {
		return ans, err
	}
	p := ReadPayload(call.Payload)
	f, ok := g.byName[harness].(Feeding)
	if !ok {
		return ans, nil
	}
	feeds, confirms := f.Feeds(p.HookEventName)
	if !feeds {
		return ans, nil
	}
	it, ok := g.inbox.Take(ctx, FeedCall{Harness: harness, Event: p.HookEventName, Session: booked, HarnessSession: p.SessionID, Confirm: confirms})
	if !ok {
		return ans, nil
	}
	feed := f.Feed(p.HookEventName, it, p.SessionID)
	ans.Decision, ans.Reason, ans.HookSpecificOutput, ans.Feedback = feed.Decision, feed.Reason, feed.HookSpecificOutput, feed.Feedback
	return ans, nil
}

// paceCall gives a live PreToolUse call to the pace registry, also one of a session of the oversire runtime. The lines
// of the spool and the held calls of a pane bind are old news: they do not go there.
func (g *Ingest) paceCall(harness string, call session.HookCall, at time.Time) {
	if g.pace == nil || !json.Valid(call.Payload) {
		return
	}
	p := ReadPayload(call.Payload)
	if p.HookEventName != "PreToolUse" {
		return
	}
	g.pace.PreTool(PaceCall{Harness: harness, Session: p.SessionID, Agent: p.AgentID, Book: cmp.Or(call.Env.OversireSession, BookID(call.Env, p.SessionID)),
		Tool: p.ToolName, Redirect: call.Redirect, Input: p.ToolInput, At: at})
}

// Transcript gives the last transcript_path of a session, or "".
func (g *Ingest) Transcript(session string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.transcripts[session]
}

// apply books one hook call and gives its answer with the id of the booked session ("" for none).
func (g *Ingest) apply(ctx context.Context, harness string, call session.HookCall, at time.Time, replay bool) (session.HookAnswer, string, error) {
	env, payload := call.Env, call.Payload
	if isOpenCode(harness) && json.Valid(payload) {
		if p := ReadPayload(payload); p.HookEventName == PaneSession {
			g.bind(ctx, harness, env, p.SessionID)
			return session.HookAnswer{}, "", nil
		}
	}
	// Each call shows that the hook binary runs, also the calls of the oversire runtime.
	g.watch.Call(harness, at)
	// Sessions of the oversire runtime report through agent-wire.
	if env.OversireSession != "" {
		return session.HookAnswer{}, "", nil
	}
	h, ok := g.byName[harness]
	if !ok {
		return session.HookAnswer{}, "", fmt.Errorf("no hooks for the harness %q", harness)
	}
	if !json.Valid(payload) {
		return session.HookAnswer{}, "", errors.New("the hook payload is not JSON")
	}
	p := ReadPayload(payload)
	ev := newEvent(harness, p, call, at)
	patch, ok := h.Map(ev)
	if isOpenCode(harness) {
		if held := g.route(ctx, harness, call, p, &patch, at, replay); held {
			return session.HookAnswer{}, "", nil
		}
	}
	if ok {
		g.applyPatch(ctx, &ev, p, patch)
	} else {
		g.applyNoPatch(ctx, &ev, p, patch.ID)
	}
	return g.answer(ev), ev.Session, nil
}

// newEvent is the event of a hook call.
func newEvent(harness string, p Payload, call session.HookCall, at time.Time) Event {
	redirect := call.Redirect
	if redirect == "" && call.Redirected {
		redirect = "ci" // a spool line from before the gate names
	}
	return Event{Harness: harness, Name: p.HookEventName, Payload: call.Payload, Env: call.Env, At: at,
		Redirected: call.Redirected, Redirect: redirect, Approval: call.Approval}
}

// applyNoPatch handles a call that changes no session. PreCompact, SubagentStop and the tools of a subagent make rows.
func (g *Ingest) applyNoPatch(ctx context.Context, ev *Event, p Payload, id string) {
	if g.rec != nil && id != "" {
		g.rec.record(ctx, *ev, p, id, "")
	}
	g.countAllowed(*ev, id)
	ev.Session = id
	switch ev.Name {
	case LimitPending, LimitResume, LimitResumed:
		for _, s := range g.sinks {
			s.OnHook(*ev)
		}
	case FeedbackSettled:
		// A spooled or held confirm still counts.
		if g.inbox != nil {
			g.inbox.Settle(ctx, p.SessionID, p.Batch, p.OK, p.Error)
		}
	}
}

// applyPatch books the patch of a call, then tells the recorder, the sinks and the hinter.
func (g *Ingest) applyPatch(ctx context.Context, ev *Event, p Payload, patch session.Patch) {
	g.track(&patch, ev.Name, p, ev.Approval.Allowed())
	if ev.Name == "Stop" {
		g.stopPatch(&patch, ev.Harness, p)
	}
	g.book.Apply(patch)
	g.countAllowed(*ev, patch.ID)
	ev.Session = patch.ID
	if ev.Name == "UserPromptSubmit" && g.ownPrompt != nil {
		ev.Own = g.ownPrompt(patch.ID, p.Prompt)
	}
	if g.rec != nil {
		var reason session.SessionReason
		if patch.Reason != nil {
			reason = *patch.Reason
		}
		g.rec.record(ctx, *ev, p, patch.ID, reason)
	}
	if g.questions != nil {
		g.questions.OnHook(*ev)
	}
	for _, s := range g.sinks {
		s.OnHook(*ev)
	}
	if patch.Runtime != nil && *patch.Runtime == agent.RuntimeOrca && g.hinter != nil {
		g.hinter.HintPane(patch.ID)
	}
}

// stopPatch adds the last reply to the patch of a Stop call. A turn that ends with a question needs input.
func (g *Ingest) stopPatch(patch *session.Patch, harness string, p Payload) {
	if patch.LastMessage == nil && p.TranscriptPath != "" && g.lastMessage != nil {
		if msg, ok := g.lastMessage(harness, p.TranscriptPath); ok {
			patch.LastMessage = &msg
		}
	}
	if patch.LastMessage != nil && patch.Reason != nil && *patch.Reason == session.ReasonTurnEnd && session.TurnQuestion(*patch.LastMessage) != "" {
		patch.Reason = new(session.ReasonQuestion)
	}
}

func isOpenCode(harness string) bool { return harness == "opencode" || harness == "opencode2" }

func clearOrcaEnv(env session.HookEnv) session.HookEnv {
	env.PaneKey, env.TabID, env.WorktreeID, env.TerminalHandle, env.WorktreePath = "", "", "", "", ""
	return env
}

func (g *Ingest) remapCLI(harness string, call session.HookCall, p Payload, at time.Time) session.Patch {
	h := g.byName[harness]
	if h == nil {
		return session.Patch{}
	}
	call.Env = clearOrcaEnv(call.Env)
	patch, _ := h.Map(newEvent(harness, p, call, at))
	return patch
}

// route picks the book entry of an OpenCode hook call by its session id, and holds calls that wait for a pane bind.
func (g *Ingest) route(ctx context.Context, harness string, call session.HookCall, p Payload, patch *session.Patch, at time.Time, replay bool) (held bool) {
	if p.SessionID == "" {
		return false
	}
	for {
		g.bindMu.Lock()
		held, expire := g.routeLocked(heldCall{harness: harness, call: call, at: at}, p, patch, replay)
		g.bindMu.Unlock()
		if expire == "" {
			return held
		}
		g.drain(ctx, expire)
	}
}

// routeLocked is one try of route. When expire names a held group, route drains it and tries again.
func (g *Ingest) routeLocked(hc heldCall, p Payload, patch *session.Patch, replay bool) (held bool, expire string) {
	sid, pane := p.SessionID, hc.call.Env.PaneKey
	if !replay {
		if gr := g.held[sid]; gr != nil {
			g.appendHeldLocked(gr, hc)
			return true, ""
		}
	}
	if e, ok := g.book.OrcaByHarness(sid); ok {
		patch.ID = e.ID
		patch.HarnessSession = nil
		if e.ID != pane {
			patch.Workspace, patch.Terminal, patch.Cwd = nil, nil, nil
			if p.Cwd != "" {
				patch.Cwd = new(p.Cwd)
			}
		}
		return false, ""
	}
	now := g.clock()
	// A call that the harness waits for cannot wait for a pane bind.
	if !g.unboundLocked(sid, now) {
		if pane == "" {
			return false, ""
		}
		if !g.asks(hc.harness, p.HookEventName) && !replay {
			return g.holdLocked(sid, hc, now)
		}
	}
	*patch = g.remapCLI(hc.harness, hc.call, p, hc.at)
	return false, ""
}

// unboundLocked reports that no pane binds the session. It drops an old mark.
func (g *Ingest) unboundLocked(sid string, now time.Time) bool {
	exp, ok := g.unbound[sid]
	if !ok {
		return false
	}
	if now.Before(exp) {
		return true
	}
	delete(g.unbound, sid)
	return false
}

// asks reports that the harness waits for the answer of the event.
func (g *Ingest) asks(harness, event string) bool {
	a, ok := g.byName[harness].(Asking)
	return ok && a.Asks(event)
}

// holdLocked starts a held group. A full table first gives its oldest group to expire.
func (g *Ingest) holdLocked(sid string, hc heldCall, now time.Time) (held bool, expire string) {
	if len(g.held) >= maxHeldGroups {
		if id := g.oldestHeldLocked(); id != "" {
			gr := g.held[id]
			gr.toCLI, gr.replaying = true, true
			g.markUnboundLocked(id, now)
			return false, id
		}
	}
	g.held[sid] = &holdGroup{calls: []heldCall{hc}, first: now}
	return true, ""
}

func (g *Ingest) appendHeldLocked(gr *holdGroup, hc heldCall) {
	if len(gr.calls) >= maxHeldCalls {
		gr.calls = gr.calls[1:]
	}
	gr.calls = append(gr.calls, hc)
}

func (g *Ingest) oldestHeldLocked() string {
	oldest := ""
	var first time.Time
	for id, gr := range g.held {
		if gr.replaying {
			continue
		}
		if oldest == "" || gr.first.Before(first) {
			oldest, first = id, gr.first
		}
	}
	return oldest
}

func (g *Ingest) markUnboundLocked(id string, now time.Time) {
	for k, exp := range g.unbound {
		if !now.Before(exp) {
			delete(g.unbound, k)
		}
	}
	g.unbound[id] = now.Add(unboundFor)
	for len(g.unbound) > maxUnbound {
		oldest := ""
		var oldestExp time.Time
		for k, exp := range g.unbound {
			if k == id {
				continue
			}
			if oldest == "" || exp.Before(oldestExp) {
				oldest, oldestExp = k, exp
			}
		}
		if oldest == "" {
			break
		}
		delete(g.unbound, oldest)
	}
}

func (g *Ingest) bind(ctx context.Context, harness string, env session.HookEnv, sid string) {
	if env.PaneKey == "" || sid == "" {
		return
	}
	g.bindMu.Lock()
	patch := session.Patch{ID: env.PaneKey, At: g.clock(), Runtime: new(agent.RuntimeOrca), Harness: new(harness)}
	if env.WorktreeID != "" {
		patch.Workspace = new(env.WorktreeID)
	}
	if env.TerminalHandle != "" {
		patch.Terminal = new(env.TerminalHandle)
	}
	cwd := env.Pwd
	if env.WorktreePath != "" {
		cwd = env.WorktreePath
	}
	if cwd != "" {
		patch.Cwd = new(cwd)
	}
	g.book.Apply(patch)
	g.book.TakeHarnessSession(env.PaneKey, sid)
	delete(g.unbound, sid)
	g.book.Apply(session.Patch{ID: "cli:" + sid, End: true})
	if gr := g.held[sid]; gr != nil {
		gr.replaying = true
	}
	g.bindMu.Unlock()
	g.drain(ctx, sid)
}

func (g *Ingest) drain(ctx context.Context, sid string) {
	for {
		g.bindMu.Lock()
		gr := g.held[sid]
		if gr == nil {
			g.bindMu.Unlock()
			return
		}
		calls := gr.calls
		gr.calls = nil
		toCLI := gr.toCLI
		if len(calls) == 0 {
			delete(g.held, sid)
			g.bindMu.Unlock()
			return
		}
		g.bindMu.Unlock()
		for _, hc := range calls {
			if toCLI {
				hc.call.Env = clearOrcaEnv(hc.call.Env)
			}
			_, _, _ = g.apply(ctx, hc.harness, hc.call, hc.at, true)
		}
	}
}

func (g *Ingest) flushHeld(ctx context.Context, now time.Time) {
	g.bindMu.Lock()
	var marked []string
	for id, gr := range g.held {
		if gr.replaying {
			continue
		}
		if now.Sub(gr.first) >= heldFor {
			gr.toCLI, gr.replaying = true, true
			g.markUnboundLocked(id, now)
			marked = append(marked, id)
		}
	}
	for id, exp := range g.unbound {
		if !now.Before(exp) {
			delete(g.unbound, id)
		}
	}
	g.bindMu.Unlock()
	for _, id := range marked {
		g.drain(ctx, id)
	}
}

func (g *Ingest) Run(ctx context.Context) error {
	t := time.NewTicker(heldTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			g.flushHeld(ctx, g.clock())
		}
	}
}

// answer gives the answer of the answerer with the session id of the call, or an empty answer.
func (g *Ingest) answer(ev Event) session.HookAnswer {
	if g.answerer == nil {
		return session.HookAnswer{}
	}
	return g.answerer.Answer(ev)
}

// countAllowed adds one to the allowed count of the session for a call that a rule allowed.
func (g *Ingest) countAllowed(ev Event, id string) {
	if ev.Name == "PermissionRequest" && ev.Approval.Allowed() && id != "" {
		g.book.UpdateAuto(id, func(a *session.SessionAuto) { a.Allowed++ })
	}
}

// track keeps the transcript of each session, and drops a permission Notification that follows a PermissionRequest.
func (g *Ingest) track(patch *session.Patch, name string, p Payload, allowed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := patch.ID
	if patch.End {
		delete(g.transcripts, id)
		delete(g.asked, id)
		return
	}
	if p.TranscriptPath != "" {
		g.transcripts[id] = p.TranscriptPath
	}
	switch name {
	case "PermissionRequest":
		// An allowed call gets no Notification, and the next tool call clears the flag.
		g.asked[id] = !allowed
	case "Notification":
		if g.asked[id] {
			patch.State, patch.Reason, patch.Tool, patch.ToolInput = nil, nil, nil, nil
		}
	default:
		delete(g.asked, id)
	}
}

// SpoolLine is one line of the hook spool: a call that did not reach the daemon, with its harness and time.
type SpoolLine struct {
	Harness string    `json:"harness"`
	At      time.Time `json:"at"`
	session.HookCall
}

// SpoolPath is the hook spool in the data folder of the daemon.
func SpoolPath(data string) string { return filepath.Join(data, "spool", "hooks.jsonl") }

// DrainSpool applies the calls that the hook command spooled, then removes the file. A bad line is skipped.
// The file moves aside first, so that a hook that runs now writes a new file.
func (g *Ingest) DrainSpool(path string) error {
	work := path + ".draining"
	if err := os.Rename(path, work); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.Open(work)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), MaxSpool)
	for sc.Scan() {
		var l SpoolLine
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Harness == "" {
			continue
		}
		if l.At.IsZero() {
			l.At = g.clock()
		}
		_, _, _ = g.apply(context.Background(), l.Harness, l.HookCall, l.At, false)
	}
	err = sc.Err()
	f.Close()
	if rmErr := os.Remove(work); err == nil {
		err = rmErr
	}
	return err
}

// transcriptLastMessage reads the last reply from a Claude transcript.
func transcriptLastMessage(harness, path string) (string, bool) {
	if harness != digest.Claude {
		return "", false
	}
	b := session.NewHistoryBudget(0, 1, session.MaxSessionLastMessage)
	d, err := digest.NewTranscriptReader(agentwire.Claude, "").DigestFile(path, &b, session.DigestFromFile)
	if err != nil || len(d.Last) == 0 || d.Last[len(d.Last)-1].Text == "" {
		return "", false
	}
	return d.Last[len(d.Last)-1].Text, true
}
