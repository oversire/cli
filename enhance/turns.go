package enhance

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/wire"
)

const (
	// showTime is the time in which the daemon lists a started session.
	showTime = 3 * time.Minute
	// historyChars holds a long result block. The runtime routes give less.
	historyChars = 200_000
)

// Runtimes gives the runtime of a launch and the runtime of a session (runtime.Registry).
type Runtimes interface {
	Pick(ctx context.Context, id string) (string, error)
	Get(id string) (runtime.Runtime, bool)
}

// Questions gives the open questions (questions.Channel).
type Questions interface {
	Open() []session.DaemonQuestion
}

// Turns follows the turns of the sessions of start keys (Enhance and Groom).
type Turns struct {
	sessions  *session.Book
	questions Questions
	runtimes  Runtimes
	now       func() time.Time
	log       *slog.Logger
	born      time.Time

	mu     sync.Mutex
	clocks map[string]*clock // by start key
}

func NewTurns(book *session.Book, questions Questions, runtimes Runtimes, now func() time.Time, log *slog.Logger) *Turns {
	return &Turns{sessions: book, questions: questions, runtimes: runtimes, now: now, log: log, born: now(), clocks: map[string]*clock{}}
}

// clock counts the work time of one turn. It is not on the disk: after a restart, the count starts again.
type clock struct {
	at, since, asked time.Time
	waited           time.Duration
}

func (c *clock) worked(now time.Time) time.Duration {
	d := now.Sub(c.since) - c.waited
	if !c.asked.IsZero() {
		d -= now.Sub(c.asked)
	}
	return d
}

// wait starts the time of a question, one time.
func (c *clock) wait(now time.Time) {
	if c.asked.IsZero() {
		c.asked = now
	}
}

// resume takes the time of an answered question out of the work time.
func (c *clock) resume(now time.Time) {
	if !c.asked.IsZero() {
		c.waited, c.asked = c.waited+now.Sub(c.asked), time.Time{}
	}
}

// Turn is the end of a turn. A turn whose session is gone has no text and no failure.
type Turn struct {
	Text    string // of the last turn in the history
	Last    string // the last message of the session list, which is clipped
	Failure string // why the turn has no answer
	Worked  time.Duration
}

// Session gives the session of a key: the live one, else one that ended since the start of the turn.
func (t *Turns) Session(key string, since time.Time) (session.DaemonSession, bool) {
	var ended *session.DaemonSession
	for _, s := range t.sessions.All() {
		if s.Key != key {
			continue
		}
		if !t.sessions.Ended(s.ID) {
			return s, true
		}
		if ended == nil && !s.UpdatedAt.Before(since) {
			ended = &s
		}
	}
	if ended != nil {
		return *ended, true
	}
	return session.DaemonSession{}, false
}

// Asked gives the session of a key with its open question. Nil: no session.
func (t *Turns) Asked(key string, since time.Time) *wire.AskedSession {
	s, ok := t.Session(key, since)
	if !ok {
		return nil
	}
	q, _ := t.question(s)
	return &wire.AskedSession{ID: s.ID, Question: q.ID}
}

// question gives the open question of a session.
func (t *Turns) question(s session.DaemonSession) (session.DaemonQuestion, bool) {
	open := t.questions.Open()
	n := slices.IndexFunc(open, func(q session.DaemonQuestion) bool {
		return q.Session == s.ID || s.Terminal != "" && q.Terminal == s.Terminal
	})
	if n < 0 {
		return session.DaemonQuestion{}, false
	}
	return open[n], true
}

// Ended gives the end of the turn of a key that started at at, after worked of work before it. The turn ends when the
// agent stops or the work time passes limit. The time that a question waits does not count. False: the turn goes on.
func (t *Turns) Ended(ctx context.Context, key string, at time.Time, worked, limit time.Duration) (Turn, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	c := t.clock(key, at, now)
	turn, done := t.look(ctx, c, key, now, worked, limit)
	if done {
		turn.Worked = c.worked(now)
	}
	return turn, done
}

// clock gives the clock of the turn of a key that started at at. The caller holds mu.
func (t *Turns) clock(key string, at, now time.Time) *clock {
	c := t.clocks[key]
	if c == nil || !c.at.Equal(at) {
		c = &clock{at: at, since: at}
		if at.Before(t.born.Truncate(time.Second)) {
			c.since = now
		}
		t.clocks[key] = c
	}
	return c
}

// look reads the session of the turn of c. False: the turn goes on. It counts the time that a question waits.
func (t *Turns) look(ctx context.Context, c *clock, key string, now time.Time, worked, limit time.Duration) (Turn, bool) {
	s, ok := t.Session(key, c.at)
	if !ok {
		// The sources report a session some time after the daemon start and after the launch.
		return Turn{}, now.Sub(c.at) > showTime && now.Sub(t.born) > showTime
	}
	_, asking := t.question(s)
	switch {
	case t.sessions.Ended(s.ID):
		return t.read(ctx, s), true
	case s.State == session.PhaseFailed:
		return Turn{Failure: cmp.Or(s.LastMessage, "The session did not start.")}, true
	case s.State == session.PhaseLimited:
		text := "Usage limit"
		if s.Limit != nil && s.Limit.ResetsAt != nil {
			text += " until " + s.Limit.ResetsAt.Local().Format("15:04")
		}
		return Turn{Failure: text}, true
	case asking || s.State == session.PhaseWaiting || s.Reason == session.ReasonQuestion:
		c.wait(now)
		return Turn{}, false
	}
	c.resume(now)
	switch {
	case answered(s, c.at, now):
		return t.read(ctx, s), true
	case worked+c.worked(now) > limit:
		return Turn{Failure: fmt.Sprintf("No result after %d minutes of work. Open the session to look.", int(limit.Minutes()))}, true
	}
	return Turn{}, false
}

// answered tells that the agent is done with the turn that started at at. A done state from before the turn is the old
// answer. An Orca session is done before its first prompt, and between two tool calls for a short time.
func answered(s session.DaemonSession, at, now time.Time) bool {
	return s.State == session.PhaseDone && !s.StateSince.Before(at) &&
		(s.Runtime == agent.RuntimeOversire || s.Prompt != "" && now.Sub(s.StateSince) >= session.EndWait)
}

// read gets the last message of a session.
func (t *Turns) read(ctx context.Context, s session.DaemonSession) Turn {
	out := Turn{Last: s.LastMessage}
	rt, ok := t.runtimes.Get(s.Runtime)
	if !ok {
		return out
	}
	ref := s.Ref()
	ref.ID = cmp.Or(s.Terminal, s.ID)
	d, err := rt.History(ctx, ref, session.NewHistoryBudget(0, 1, historyChars))
	if err != nil {
		t.log.Warn("read the session", "session", s.ID, "err", err) //nolint:sloglint // the line stays as it was
	} else if len(d.Last) > 0 {
		out.Text = d.Last[len(d.Last)-1].Text
	}
	return out
}
