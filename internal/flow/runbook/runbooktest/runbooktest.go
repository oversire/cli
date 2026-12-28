// Package runbooktest has the fakes of the runbook engine tests: the launcher, the session book, the runtime
// picker and the clock.
package runbooktest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/vendors"
)

// Launcher starts one fake session for each launch. A test reads its fields when no launch runs.
type Launcher struct {
	mu       sync.Mutex
	Requests []session.LaunchRequest
	Runtimes []string // the runtime of each request
	Stops    []session.SessionRef
	Fail     map[string]error // the launch of a step fails
	Turn     bool             // a launch starts a turn
	// Book gets the session of an oversire launch, as the oversire runtime reports it at its start.
	Book *Book
}

func NewLauncher(book *Book) *Launcher {
	return &Launcher{Fail: map[string]error{}, Turn: true, Book: book}
}

func (l *Launcher) Launch(_ context.Context, rt string, o runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !strings.HasPrefix(o.ID, "runbook-") || o.ExpiresAt.IsZero() {
		return runtime.Started{}, fmt.Errorf("bad order %+v", o)
	}
	l.Requests = append(l.Requests, r)
	l.Runtimes = append(l.Runtimes, rt)
	step := strings.Split(r.Key, ".")[1]
	if err := l.Fail[step]; err != nil {
		return runtime.Started{}, err
	}
	n := len(l.Requests)
	s := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: rt, ID: "local"}, ID: "ws-" + r.Item.Key}, ID: fmt.Sprintf("term-%d", n)}
	pane := fmt.Sprintf("pane-%d", n)
	if rt == agent.RuntimeOversire && l.Book != nil {
		l.Book.Set(session.DaemonSession{ID: pane, Runtime: rt, Key: r.Key, State: session.PhaseStarting})
	}
	return runtime.Started{Session: s, PaneKey: pane, TurnStarted: l.Turn}, nil
}

func (l *Launcher) Stop(_ context.Context, _ string, _ runtime.Order, s session.SessionRef) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Stops = append(l.Stops, s)
	return nil
}

func (l *Launcher) Last() session.LaunchRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Requests[len(l.Requests)-1]
}

func (l *Launcher) Count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.Requests)
}

// SessionLauncher starts each session in a real book at once, with the start key, as orders.Runner does.
type SessionLauncher struct {
	Book *session.Book
	mu   sync.Mutex
	reqs []session.LaunchRequest
}

// Launch starts a working session.
func (l *SessionLauncher) Launch(_ context.Context, rt string, _ runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	l.mu.Lock()
	l.reqs = append(l.reqs, r)
	id := fmt.Sprintf("s%d", len(l.reqs))
	l.mu.Unlock()
	working := session.PhaseWorking
	l.Book.Apply(session.Patch{ID: id, Source: session.FromWire, Runtime: &rt, Key: &r.Key, Prompt: &r.Prompt, State: &working})
	return runtime.Started{Session: session.SessionRef{ID: id}, PaneKey: id, TurnStarted: true}, nil
}

// Stop does nothing.
func (l *SessionLauncher) Stop(context.Context, string, runtime.Order, session.SessionRef) error {
	return nil
}

// Send does nothing. With it, the launcher is also a launcher of Groom.
func (*SessionLauncher) Send(context.Context, string, runtime.Order, session.SendPayload) error {
	return nil
}

// Picker is the runtime registry. Its value is the default runtime.
type Picker string

func (p Picker) Pick(_ context.Context, id string) (string, error) {
	if id == "" {
		return string(p), nil
	}
	if id != agent.RuntimeOrca && id != agent.RuntimeOversire {
		return "", errors.New("no such runtime: " + id)
	}
	return id, nil
}

// Book is a fake session book. Set sends the id to the watchers.
type Book struct {
	mu   sync.Mutex
	byID map[string]session.DaemonSession
	subs []chan string
}

func NewBook() *Book { return &Book{byID: map[string]session.DaemonSession{}} }

func (b *Book) Get(id string) (session.DaemonSession, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.byID[id]
	return s, ok
}

func (b *Book) ByKey(rt, key string) (session.DaemonSession, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.byID {
		if s.Key == key && s.Runtime == rt {
			return s, true
		}
	}
	return session.DaemonSession{}, false
}

func (b *Book) Watch() (<-chan string, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := make(chan string, 16)
	b.subs = append(b.subs, c)
	return c, func() {}
}

func (b *Book) Set(s session.DaemonSession) {
	b.mu.Lock()
	b.byID[s.ID] = s
	subs := b.subs
	b.mu.Unlock()
	for _, c := range subs {
		c <- s.ID
	}
}

func (b *Book) Drop(id string) {
	b.mu.Lock()
	delete(b.byID, id)
	b.mu.Unlock()
}

// Clock is a clock that a test moves.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

func NewClock(t time.Time) *Clock { return &Clock{t: t} }

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *Clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}
