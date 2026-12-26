// Package ask sends a question to an agent session and waits for the reply of its turn.
package ask

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// screenLines is the number of screen lines in a screenTail.
const screenLines = 40

// Book is the session book (session.Book).
type Book interface {
	Get(id string) (session.DaemonSession, bool)
	Watch() (<-chan string, func())
}

// Screen reads and types into the Orca terminal of a session (orca.Screen).
type Screen interface {
	Read(ctx context.Context, terminal string, lines int) ([]string, error)
	Send(ctx context.Context, terminal, text string, enter bool) error
}

// Runtimes runs a sessionSend or sessionRead order in its runtime (runtime.Registry).
type Runtimes interface {
	Do(ctx context.Context, name string, o runtime.Order, p session.Payload) (*session.WorkOrderResult, error)
}

// Asker sends the text of an ask to a session and waits for the end of the turn.
// The turn ends when the book shows the session out of the working state after the send.
type Asker struct {
	book     Book
	screen   Screen
	runtimes Runtimes
	clock    func() time.Time

	// Poll is the check of the book between two notifications: the watch channel can drop ids.
	Poll time.Duration
	// Settle is the wait for a new last message after the turn end. A hook can give it after the state.
	Settle time.Duration
	// unit is one second of timeoutSec. Tests make it short.
	unit time.Duration
}

// NewAsker needs a book. screen and runtimes can be nil: then the sessions of that kind are unsupported.
func NewAsker(book Book, screen Screen, runtimes Runtimes, clock func() time.Time) *Asker {
	if clock == nil {
		clock = time.Now
	}
	return &Asker{book: book, screen: screen, runtimes: runtimes, clock: clock,
		Poll: time.Second, Settle: 2 * time.Second, unit: time.Second}
}

// Ask sends a.Prompt() to the session id and waits for the turn end. A reply with no turn end has an Error.
func (k *Asker) Ask(ctx context.Context, id string, a session.SessionAsk) session.SessionAskReply {
	deadline := k.clock().Add(a.Timeout() / time.Second * k.unit)
	before, ok := k.book.Get(id)
	if !ok {
		return session.SessionAskReply{Error: session.AskNoSession, Message: "The daemon has no session " + id + "."}
	}
	if refusal, refused := k.refuse(ctx, before); refused {
		return refusal
	}

	changes, stop := k.book.Watch()
	defer stop()
	sentAt := k.clock()
	if err := k.Deliver(ctx, before, a.Prompt()); err != nil {
		return session.SessionAskReply{Error: session.AskSendFailed, Message: err.Error()}
	}

	return k.wait(ctx, a, &turn{before: before, sentAt: sentAt}, deadline, changes)
}

// refuse gives the reply for a session that cannot take the text now. refused is false for a session that can.
func (k *Asker) refuse(ctx context.Context, s session.DaemonSession) (reply session.SessionAskReply, refused bool) {
	if !k.CanSend(s) {
		return session.SessionAskReply{Error: session.AskUnsupported,
			Message: fmt.Sprintf("OverSire cannot type into the %s session %s.", s.Runtime, s.ID)}, true
	}
	if s.State == session.PhaseLimited {
		until := "an unknown time"
		if s.Limit != nil && s.Limit.ResetsAt != nil {
			until = s.Limit.ResetsAt.Local().Format("15:04")
		}
		return session.SessionAskReply{Error: session.AskBusy,
			Message: "The session is limited until " + until + ". Use oversire session resume."}, true
	}
	if s.State == session.PhaseWorking && !steers(s) {
		return session.SessionAskReply{Error: session.AskBusy, ScreenTail: k.screenTail(ctx, s),
			Message: "The agent is in a turn. Ask again when the turn ends."}, true
	}
	return session.SessionAskReply{}, false
}

// wait follows the session until the turn of t ends, and not past the deadline.
func (k *Asker) wait(ctx context.Context, a session.SessionAsk, t *turn, deadline time.Time, changes <-chan string) session.SessionAskReply {
	id := t.before.ID
	timer := time.NewTimer(max(deadline.Sub(k.clock()), 0))
	defer timer.Stop()
	poll := time.NewTicker(k.Poll)
	defer poll.Stop()
	for {
		s, ok := k.book.Get(id)
		if !ok {
			return session.SessionAskReply{Error: session.AskGone, Message: "The session " + id + " went away."}
		}
		if t.ended(s) {
			if s.LastMessage == t.before.LastMessage {
				s = k.settle(ctx, s, deadline)
			}
			at := s.StateSince
			if at.Before(t.sentAt) {
				at = k.clock()
			}
			return session.SessionAskReply{Reply: app.Clip(s.LastMessage, session.MaxAskReply), TurnEndedAt: &at,
				ScreenTail: k.screenTail(ctx, s)}
		}
		select {
		case <-ctx.Done():
			return session.SessionAskReply{Error: session.AskTimeout, Message: "The caller went away."}
		case <-timer.C:
			return session.SessionAskReply{Error: session.AskTimeout, ScreenTail: k.screenTail(ctx, s),
				Message: fmt.Sprintf("The agent did not end its turn in %d s.", a.Timeout()/time.Second)}
		case <-changes:
		case <-poll.C:
		}
	}
}

// turn tells the end of the turn that the ask started.
type turn struct {
	before  session.DaemonSession
	sentAt  time.Time
	working bool
}

// ended is true when the session left the working state after the send. A state that changed after the send
// with a new last message also counts: a short turn can start and end between two checks.
func (t *turn) ended(s session.DaemonSession) bool {
	if s.State == session.PhaseWorking || s.State == session.PhaseStarting {
		t.working = true
		return false
	}
	return t.working || !s.StateSince.Before(t.sentAt) && s.LastMessage != t.before.LastMessage
}

// settle waits up to Settle, and not past the deadline, for a new last message: the turn end can come before it.
func (k *Asker) settle(ctx context.Context, s session.DaemonSession, deadline time.Time) session.DaemonSession {
	end := k.clock().Add(k.Settle)
	if deadline.Before(end) {
		end = deadline
	}
	before := s.LastMessage
	for s.LastMessage == before && k.clock().Before(end) {
		select {
		case <-ctx.Done():
			return s
		case <-time.After(50 * time.Millisecond):
		}
		if n, ok := k.book.Get(s.ID); ok {
			s = n
		}
	}
	return s
}

// steers is true when the runtime takes a message during a turn. The oversire runtime adds it to the turn.
func steers(s session.DaemonSession) bool { return s.Runtime == agent.RuntimeOversire }

// CanSend tells if OverSire can type into the session s.
func (k *Asker) CanSend(s session.DaemonSession) bool {
	switch s.Runtime {
	case agent.RuntimeOversire:
		return k.runtimes != nil
	case agent.RuntimeOrca:
		return k.screen != nil && s.Terminal != ""
	}
	return false
}

// Deliver types the text into the Orca terminal, or gives it to the oversire runtime as a sessionSend order.
func (k *Asker) Deliver(ctx context.Context, s session.DaemonSession, text string) error {
	if s.Runtime == agent.RuntimeOrca {
		return k.screen.Send(ctx, s.Terminal, text, true)
	}
	_, err := k.do(ctx, s, session.SendPayload{Session: s.Ref(), Text: text})
	return err
}

// screenTail gives the last screen lines of an Orca terminal, or the transcript tail of an oversire session. A failed read gives "".
func (k *Asker) screenTail(ctx context.Context, s session.DaemonSession) string {
	var lines []string
	switch {
	case s.Runtime == agent.RuntimeOrca && k.screen != nil && s.Terminal != "":
		lines, _ = k.screen.Read(ctx, s.Terminal, screenLines)
	case s.Runtime == agent.RuntimeOversire && k.runtimes != nil:
		if res, err := k.do(ctx, s, session.ReadPayload{Session: s.Ref(), Lines: screenLines}); err == nil && res != nil {
			lines = res.Lines
		}
	}
	return tail(strings.TrimRight(strings.Join(lines, "\n"), "\n \t"), session.MaxAskScreenTail)
}

// do runs one order of the ask in the runtime of the session.
func (k *Asker) do(ctx context.Context, s session.DaemonSession, p session.Payload) (*session.WorkOrderResult, error) {
	return k.runtimes.Do(ctx, s.Runtime, runtime.Order{ID: "ask-" + s.ID}, p)
}

func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
