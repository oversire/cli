//go:build !windows

package visor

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

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// The clip limits of a tool turn, in characters.
const (
	maxToolInput   = 200
	maxToolSummary = 2000
)

// maxTurns is the number of turns that a session keeps in memory.
const maxTurns = 5000

// turnLog keeps the chat turns of one session and feeds the live viewers. The visor keeps the events,
// so a restart builds the turns again. A tool turn that changes state goes again with the same seq.
type turnLog struct {
	mu     sync.Mutex
	turns  []session.SessionTurn // contiguous seqs
	seq    int
	tools  map[string]int // the seq of each running tool, by tool id
	feeds  map[*feed]struct{}
	closed bool
}

func newTurnLog() *turnLog {
	return &turnLog{tools: map[string]int{}, feeds: map[*feed]struct{}{}}
}

// add gives t the next seq, keeps it and gives it to the viewers.
func (l *turnLog) add(t session.SessionTurn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	t.Seq = l.seq
	l.put(t)
}

// lastAt is the time of the last turn, or zero.
func (l *turnLog) lastAt() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.turns) == 0 {
		return time.Time{}
	}
	return l.turns[len(l.turns)-1].At
}

// tool adds a turn when a tool starts. The end of the tool changes that turn.
func (l *turnLog) tool(ev *agentwire.ToolEvent, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var t session.SessionTurn
	seq, running := l.tools[ev.ID]
	if i := l.index(seq); running && i >= 0 {
		t = l.turns[i]
	} else {
		l.seq++
		t = session.SessionTurn{Seq: l.seq, Role: session.RoleTool, At: at, Tool: &session.TurnTool{Name: ev.Name}}
	}
	tool := *t.Tool
	if ev.Input != "" {
		tool.Input = app.ClipWithEllipsis(ev.Input, maxToolInput)
	}
	switch ev.Status {
	case "completed":
		tool.Status = session.ToolDone
	case "failed":
		tool.Status = session.ToolFailed
	default:
		tool.Status = session.ToolRunning
	}
	if ev.Output != "" {
		tool.Summary = app.ClipWithEllipsis(ev.Output, maxToolSummary)
	}
	t.Tool = &tool
	if tool.Status == session.ToolRunning && ev.ID != "" {
		l.tools[ev.ID] = t.Seq
	} else {
		delete(l.tools, ev.ID)
	}
	l.put(t)
}

// index gives the place of seq in l.turns, or -1. Call it with l.mu held.
func (l *turnLog) index(seq int) int {
	if len(l.turns) == 0 {
		return -1
	}
	i := seq - l.turns[0].Seq
	if i < 0 || i >= len(l.turns) {
		return -1
	}
	return i
}

// put keeps t, a new turn or a change of a turn, and gives it to the viewers. Call it with l.mu held.
func (l *turnLog) put(t session.SessionTurn) {
	if l.closed {
		return
	}
	if i := l.index(t.Seq); i >= 0 {
		l.turns[i] = t
	} else {
		l.turns = append(l.turns, t)
		if len(l.turns) > maxTurns {
			l.turns = append([]session.SessionTurn(nil), l.turns[len(l.turns)-maxTurns/2:]...)
		}
	}
	for f := range l.feeds {
		f.push(t)
	}
}

// follow gives the turns after the seq after, then the live turns until the session ends or ctx ends.
func (l *turnLog) follow(ctx context.Context, after int) ([]session.SessionTurn, <-chan session.SessionTurn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var history []session.SessionTurn
	for _, t := range l.turns {
		if t.Seq > after {
			history = append(history, t)
		}
	}
	f := newFeed()
	if l.closed {
		f.end()
	} else {
		l.feeds[f] = struct{}{}
	}
	go f.run(ctx, func() {
		l.mu.Lock()
		delete(l.feeds, f)
		l.mu.Unlock()
	})
	return history, f.out
}

// close ends the live feeds after their last turns.
func (l *turnLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	for f := range l.feeds {
		f.end()
	}
}

// readTurns reads the turn file of a session from before agent-visor: the turns after the seq after, in seq order.
func readTurns(path string, after int) ([]session.SessionTurn, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []session.SessionTurn
	at := map[int]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var t session.SessionTurn
		if json.Unmarshal(sc.Bytes(), &t) != nil || t.Seq <= after {
			continue
		}
		if i, ok := at[t.Seq]; ok {
			out[i] = t
			continue
		}
		at[t.Seq] = len(out)
		out = append(out, t)
	}
	return out, sc.Err()
}

// feed gives the turns to one viewer. Its queue has no limit, so the session never waits for a viewer.
type feed struct {
	mu    sync.Mutex
	queue []session.SessionTurn
	done  bool
	wake  chan struct{}
	out   chan session.SessionTurn
}

func newFeed() *feed {
	return &feed{wake: make(chan struct{}, 1), out: make(chan session.SessionTurn)}
}

func (f *feed) push(t session.SessionTurn) {
	f.mu.Lock()
	f.queue = append(f.queue, t)
	f.mu.Unlock()
	f.signal()
}

func (f *feed) end() {
	f.mu.Lock()
	f.done = true
	f.mu.Unlock()
	f.signal()
}

func (f *feed) signal() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *feed) run(ctx context.Context, leave func()) {
	defer close(f.out)
	defer leave()
	for {
		f.mu.Lock()
		queue, done := f.queue, f.done
		f.queue = nil
		f.mu.Unlock()
		for _, t := range queue {
			select {
			case f.out <- t:
			case <-ctx.Done():
				return
			}
		}
		if done && len(queue) == 0 {
			return
		}
		if len(queue) > 0 {
			continue
		}
		select {
		case <-f.wake:
		case <-ctx.Done():
			return
		}
	}
}

// Chat opens the chat view of a session. A session from before agent-visor gives its history only.
func (rt *Runtime) Chat(_ context.Context, s session.DaemonSession) (runtime.TurnSource, error) {
	if !sessionID.MatchString(s.ID) {
		return nil, fmt.Errorf("The oversire runtime has no session %s.", s.ID) //nolint:staticcheck // a person reads the text
	}
	return chatView{rt: rt, ref: session.SessionRef{ID: s.ID}}, nil
}

// StreamState: agent-wire gives each turn live.
func (rt *Runtime) StreamState() session.RuntimeStream {
	return session.RuntimeStream{State: session.StreamLive}
}

type chatView struct {
	rt  *Runtime
	ref session.SessionRef
}

func (c chatView) Turns(ctx context.Context, after int) ([]session.SessionTurn, <-chan session.SessionTurn, error) {
	if s, err := c.rt.session(c.ref); err == nil {
		history, live := s.turns.follow(ctx, after)
		return history, live, nil
	}
	turns, err := readTurns(c.rt.turnsPath(c.ref.ID), after)
	if errors.Is(err, fs.ErrNotExist) {
		turns, err = c.digestTurns(ctx, after)
	}
	if err != nil {
		return nil, nil, err
	}
	ended := make(chan session.SessionTurn)
	close(ended)
	return turns, ended, nil
}

// digestTurns builds the turns of an old session with no turn log from the transcript of the harness.
func (c chatView) digestTurns(ctx context.Context, after int) ([]session.SessionTurn, error) {
	d, err := c.rt.History(ctx, c.ref, session.NewHistoryBudget(100, session.DefaultFull, session.DefaultMaxChars))
	if err != nil {
		return nil, err
	}
	var all []session.SessionTurn
	add := func(role session.TurnRole, text string) {
		if text != "" {
			all = append(all, session.SessionTurn{Seq: len(all) + 1, Role: role, Text: text})
		}
	}
	for _, t := range d.Earlier {
		add(session.RoleUser, t.Prompt)
		add(session.RoleAssistant, t.Closing)
	}
	for _, t := range d.Last {
		add(session.RoleUser, t.Prompt)
		add(session.RoleAssistant, t.Text)
	}
	return all[min(after, len(all)):], nil
}

// Send goes the path of sessionSend: the text joins the turn or starts a new one.
func (c chatView) Send(ctx context.Context, text string) error {
	return c.rt.Send(ctx, session.SendPayload{Session: c.ref, Text: text})
}

func (c chatView) Interrupt(ctx context.Context) error {
	s, err := c.rt.session(c.ref)
	if err != nil {
		return err
	}
	return s.interrupt(ctx)
}
