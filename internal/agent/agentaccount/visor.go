//go:build !windows

package agentaccount

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/oversire/cli/internal/agent"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
)

// tapQueue is the length of the queue of Tap. A full queue drops the event.
const tapQueue = 64

// Visor is the part of agent-visor that the logins use (*agentvisor.Visor).
type Visor interface {
	Harnesses(ctx context.Context) ([]agentvisor.Harness, error)
	Harness(ctx context.Context, name string) (agentvisor.Harness, error)
	HarnessAccount(ctx context.Context, name string) (agentvisor.Account, error)
	Session(ctx context.Context, id string) (agentvisor.Session, error)
	SessionAccount(ctx context.Context, id string) (agentvisor.Account, error)
}

// UserReader reads the account of the user's own login of a harness (*agentwire.Runtime).
type UserReader interface {
	Account(ctx context.Context, h agentwire.Harness, q agentwire.ModelQuery) (agentwire.Account, error)
}

// VisorLogins reads the logins and the sessions of the visor of this machine.
type VisorLogins struct {
	v     Visor
	user  UserReader
	log   *slog.Logger
	queue chan agentvisor.Event
}

var _ MachineLogins = (*VisorLogins)(nil)

func NewVisorLogins(v Visor, user UserReader, log *slog.Logger) *VisorLogins {
	if log == nil {
		log = slog.Default()
	}
	return &VisorLogins{v: v, user: user, log: log, queue: make(chan agentvisor.Event, tapQueue)}
}

// Logins gives one login for each visor harness. A shared harness uses the user's login.
func (l *VisorLogins) Logins(ctx context.Context) ([]Login, error) {
	hs, err := l.v.Harnesses(ctx)
	out := make([]Login, 0, len(hs))
	for _, h := range hs {
		if h.Name == "" {
			continue
		}
		out = append(out, harnessLogin(h))
	}
	return out, err
}

func harnessLogin(h agentvisor.Harness) Login {
	home := agent.OriginHomeUser
	if h.AuthMode == agentvisor.AuthSeparate {
		home = h.Name
	}
	return Login{Harness: h.Name, Base: h.Base, Home: home, Ready: h.Installed && h.Auth == agentvisor.AuthOK}
}

// userOfSeparate tells whether lg is the user's login of a separate harness h. The visor keeps no account of it.
func userOfSeparate(lg Login, h agentvisor.Harness) bool {
	return lg.Home == agent.OriginHomeUser && h.AuthMode == agentvisor.AuthSeparate
}

// Cached gives the account that the visor keeps for the login. It starts no process.
func (l *VisorLogins) Cached(ctx context.Context, lg Login) (agentwire.Account, bool) {
	h, err := l.v.Harness(ctx, lg.Harness)
	if err != nil || userOfSeparate(lg, h) {
		return agentwire.Account{}, false
	}
	return accountOf(h.Account, baseOf(h))
}

// Read reads the account of the login now. The user's login of a separate harness goes to agent-wire.
func (l *VisorLogins) Read(ctx context.Context, lg Login) (agentwire.Account, error) {
	h, err := l.v.Harness(ctx, lg.Harness)
	if err != nil {
		return agentwire.Account{}, wireErr(err)
	}
	if userOfSeparate(lg, h) {
		if l.user == nil {
			return agentwire.Account{}, fmt.Errorf("%w: no reader of the user's login", agentwire.ErrUnsupported)
		}
		return l.user.Account(ctx, agentwire.Harness(baseOf(h)), agentwire.ModelQuery{})
	}
	va, err := l.v.HarnessAccount(ctx, lg.Harness)
	if err != nil {
		return agentwire.Account{}, wireErr(err)
	}
	a, _ := accountOf(&va, baseOf(h))
	return a, nil
}

// Binary gives the program of an installed harness.
func (l *VisorLogins) Binary(ctx context.Context, harness string) (string, bool) {
	h, err := l.v.Harness(ctx, harness)
	if err != nil || !h.Installed || h.Path == "" {
		return "", false
	}
	return h.Path, true
}

// SessionAccount reads the account of a visor session.
func (l *VisorLogins) SessionAccount(ctx context.Context, id string) (agentwire.Account, error) {
	va, err := l.v.SessionAccount(ctx, id)
	if err != nil {
		return agentwire.Account{}, wireErr(err)
	}
	a, _ := accountOf(&va, l.base(ctx, va.Harness))
	return a, nil
}

// Tap queues a harness.changed event or a limits event of a session. It never blocks.
func (l *VisorLogins) Tap(e agentvisor.Event) {
	if e.Type != agentvisor.EventHarnessChanged && (e.Type != agentvisor.EventLimits || e.Session == "") {
		return
	}
	select {
	case l.queue <- e:
	default:
	}
}

// Run works through the queue of Tap.
func (l *VisorLogins) Run(ctx context.Context, b *Book) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case e := <-l.queue:
			l.apply(ctx, b, e)
		}
	}
}

// apply tells b of one event. A limits event of a session on the harness login does nothing:
// the visor also sends harness.changed.
func (l *VisorLogins) apply(ctx context.Context, b *Book, e agentvisor.Event) {
	if e.Type == agentvisor.EventHarnessChanged {
		b.HarnessChanged(ctx, e.Harness)
		return
	}
	s, err := l.v.Session(ctx, e.Session)
	if err != nil || s.Account == nil || !tokenLogin(s.Account.Login) {
		return
	}
	// The visor keeps the limits of the event on the session before it sends the event.
	if a, ok := accountOf(s.Account, l.base(ctx, cmp.Or(s.Account.Harness, s.Harness))); ok {
		b.SessionRead(a, nil)
	}
}

// tokenLogin is true for a session with its own token or key.
func tokenLogin(k agentwire.LoginKind) bool {
	return k == agentwire.LoginToken || k == agentwire.LoginAPIKey
}

// base gives the agent-wire harness of a visor harness name.
func (l *VisorLogins) base(ctx context.Context, name string) string {
	if h, err := l.v.Harness(ctx, name); err == nil {
		return baseOf(h)
	}
	return name
}

func baseOf(h agentvisor.Harness) string { return cmp.Or(h.Base, h.Name) }

// accountOf converts a visor account. Nil gives false.
func accountOf(a *agentvisor.Account, base string) (agentwire.Account, bool) {
	if a == nil {
		return agentwire.Account{}, false
	}
	out := agentwire.Account{ID: a.ID, Harness: agentwire.Harness(cmp.Or(base, a.Harness)), Login: a.Login, Plan: a.Plan, ReadAt: a.ReadAt}
	if a.Limits != nil {
		lim := agentwire.Limits{Rejected: a.Limits.Rejected}
		for _, w := range a.Limits.Windows {
			lim.Windows = append(lim.Windows, agentwire.LimitWindow{Key: w.Key, Scope: w.Scope, Minutes: w.Minutes, UsedPercent: w.UsedPercent, Below: w.Below, ResetsAt: w.ResetsAt})
		}
		out.Limits = &lim
	}
	return out, true
}

// wireErr makes a visor "not supported" an agent-wire one, so toRow finds it.
func wireErr(err error) error {
	if errors.Is(err, agentvisor.ErrUnsupported) && !errors.Is(err, agentwire.ErrUnsupported) {
		return fmt.Errorf("%w: %w", agentwire.ErrUnsupported, err)
	}
	return err
}
