package hooks

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/wire"
)

// Hinter gets the pane after each patch of an Orca pane.
type Hinter interface{ HintPane(pane string) }

// Answerer gives the answer of a hook call to the harness (POST /v1/hooks/{harness}).
type Answerer interface {
	Answer(ev Event) wire.HookAnswer
}

// Ingest turns hook calls into patches of the session book. It implements server.HookSink.
type Ingest struct {
	book      *sessions.Book
	questions QuestionSink
	sinks     []QuestionSink
	answerer  Answerer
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
}

// NewIngest takes all harnesses when hs is empty. questions can be nil.
func NewIngest(book *sessions.Book, questions QuestionSink, hs ...Harness) *Ingest {
	if len(hs) == 0 {
		hs = append(Harnesses(), Aliases()...)
	}
	g := &Ingest{book: book, questions: questions, byName: map[string]Harness{}, clock: time.Now,
		lastMessage: transcriptLastMessage, transcripts: map[string]string{}, asked: map[string]bool{}}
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
		g.spans.AddSpans(spans)
	}
}

// AlsoTo adds a sink that gets each hook event after the question sink.
func (g *Ingest) AlsoTo(s QuestionSink) *Ingest {
	g.sinks = append(g.sinks, s)
	return g
}

// WithAnswerer sets the answerer of the hook calls. nil turns it off.
func (g *Ingest) WithAnswerer(a Answerer) *Ingest {
	g.answerer = a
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

func (g *Ingest) Ingest(_ context.Context, harness string, call server.HookCall) (wire.HookAnswer, error) {
	return g.apply(harness, call, g.clock())
}

// Transcript gives the last transcript_path of a session, or "".
func (g *Ingest) Transcript(session string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.transcripts[session]
}

func (g *Ingest) apply(harness string, call server.HookCall, at time.Time) (wire.HookAnswer, error) {
	// Each call shows that the hook binary runs, also the calls of the oversire runtime.
	g.watch.Call(harness, at)
	env, payload := call.Env, call.Payload
	// Sessions of the oversire runtime report through agent-wire.
	if env.OversireSession != "" {
		return wire.HookAnswer{}, nil
	}
	h, ok := g.byName[harness]
	if !ok {
		return wire.HookAnswer{}, fmt.Errorf("no hooks for the harness %q", harness)
	}
	if !json.Valid(payload) {
		return wire.HookAnswer{}, errors.New("the hook payload is not JSON")
	}
	p := readPayload(payload)
	redirect := call.Redirect
	if redirect == "" && call.Redirected {
		redirect = "ci" // a spool line from before the gate names
	}
	ev := Event{Harness: harness, Name: p.HookEventName, Payload: json.RawMessage(payload), Env: env, At: at, Redirected: call.Redirected, Redirect: redirect, Approval: call.Approval}
	patch, ok := h.Map(ev)
	if !ok {
		// PreCompact, SubagentStop and the tools of a subagent change no session, but they make rows.
		if g.rec != nil && patch.ID != "" {
			g.rec.record(ev, p, patch.ID, "")
		}
		g.countAllowed(ev, patch.ID)
		ev.Session = patch.ID
		switch ev.Name {
		case LimitPending, LimitResume, LimitResumed:
			for _, s := range g.sinks {
				s.OnHook(ev)
			}
		}
		return g.answer(ev), nil
	}
	g.track(&patch, ev.Name, p, ev.Approval.Allowed())
	if ev.Name == "Stop" {
		if patch.LastMessage == nil && p.TranscriptPath != "" && g.lastMessage != nil {
			if msg, ok := g.lastMessage(harness, p.TranscriptPath); ok {
				patch.LastMessage = &msg
			}
		}
		// Needs input: a turn that ends with a question.
		if patch.LastMessage != nil && patch.Reason != nil && *patch.Reason == wire.ReasonTurnEnd && sessions.TurnQuestion(*patch.LastMessage) != "" {
			patch.Reason = ptr(wire.ReasonQuestion)
		}
	}
	g.book.Apply(patch)
	g.countAllowed(ev, patch.ID)
	ev.Session = patch.ID
	if ev.Name == "UserPromptSubmit" && g.ownPrompt != nil {
		ev.Own = g.ownPrompt(patch.ID, p.Prompt)
	}
	if g.rec != nil {
		var reason wire.SessionReason
		if patch.Reason != nil {
			reason = *patch.Reason
		}
		g.rec.record(ev, p, patch.ID, reason)
	}
	if g.questions != nil {
		g.questions.OnHook(ev)
	}
	for _, s := range g.sinks {
		s.OnHook(ev)
	}
	if env.PaneKey != "" && g.hinter != nil {
		g.hinter.HintPane(env.PaneKey)
	}
	return g.answer(ev), nil
}

// answer gives the answer of the answerer with the session id of the call, or an empty answer.
func (g *Ingest) answer(ev Event) wire.HookAnswer {
	if g.answerer == nil {
		return wire.HookAnswer{}
	}
	return g.answerer.Answer(ev)
}

// countAllowed adds one to the allowed count of the session for a call that a rule allowed.
func (g *Ingest) countAllowed(ev Event, id string) {
	if ev.Name == "PermissionRequest" && ev.Approval.Allowed() && id != "" {
		g.book.UpdateAuto(id, func(a *wire.SessionAuto) { a.Allowed++ })
	}
}

// track keeps the transcript of each session, and drops a permission Notification that follows a PermissionRequest.
func (g *Ingest) track(patch *sessions.Patch, name string, p payload, allowed bool) {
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
		var l spoolLine
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Harness == "" {
			continue
		}
		if l.At.IsZero() {
			l.At = g.clock()
		}
		_, _ = g.apply(l.Harness, l.HookCall, l.At)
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
	b := wire.NewHistoryBudget(0, 1, wire.MaxSessionLastMessage)
	d, err := digest.NewTranscriptReader(agentwire.Claude, "").DigestFile(path, &b, wire.DigestFromFile)
	if err != nil || len(d.Last) == 0 || d.Last[len(d.Last)-1].Text == "" {
		return "", false
	}
	return d.Last[len(d.Last)-1].Text, true
}
