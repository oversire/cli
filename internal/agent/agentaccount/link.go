package agentaccount

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/oversire/cli/internal/agent"
)

// SessionBook is the session list of this machine (the session book through cmd).
type SessionBook interface {
	Sessions
	SetAccount(id, account string) bool
}

// VisorSessions gives the own account of an oversire session: a token or an API key (*oversire.Runtime).
// It is nil on Windows.
type VisorSessions interface {
	SessionAccount(ctx context.Context, id string) (string, bool)
}

// Linker gives each session of the session list its agent account.
type Linker struct {
	book     SessionBook
	accounts *Book
	visor    VisorSessions
	log      *slog.Logger
	kick     chan struct{}
}

func NewLinker(book SessionBook, accounts *Book, visor VisorSessions, log *slog.Logger) *Linker {
	if log == nil {
		log = slog.Default()
	}
	return &Linker{book: book, accounts: accounts, visor: visor, log: log, kick: make(chan struct{}, 1)}
}

// Link sets the account of each session with a harness when it changed. It gives the count of changes.
// A session with no known account keeps its old link.
func (l *Linker) Link(ctx context.Context) int {
	n := 0
	for _, s := range l.book.All() {
		if s.Harness == "" {
			continue
		}
		id, ok := l.account(ctx, s)
		if ok && id != s.Account && l.book.SetAccount(s.ID, id) {
			n++
		}
	}
	if n > 0 {
		l.log.DebugContext(ctx, "agentaccount: linked sessions", "count", n)
	}
	return n
}

// account finds the account of one session.
// A session with a defined account that has a secret gets the account of that secret first.
// oversire: its own token, else the visor login of the harness. orca and cli: the user's login.
func (l *Linker) account(ctx context.Context, s agent.Session) (string, bool) {
	if s.DefinedAccount != "" {
		if id, ok := l.accounts.secretAccount(s.DefinedAccount); ok {
			return id, true
		}
	}
	if s.Runtime == agent.RuntimeOversire && l.visor != nil {
		if id, ok := l.visor.SessionAccount(ctx, s.ID); ok {
			return id, true
		}
	}
	return l.accounts.StartAccount(s.Runtime, s.Harness, s.DefinedAccount)
}

// Kick asks Run for one Link. It never blocks.
func (l *Linker) Kick() {
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// Run links at the start, after each Kick, after each change of the accounts, and every PollEvery.
func (l *Linker) Run(ctx context.Context) error {
	changed := l.accounts.Watch()
	t := time.NewTicker(PollEvery)
	defer t.Stop()
	for {
		l.Link(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-l.kick:
		case <-changed:
		case <-t.C:
		}
	}
}

// Watch gives a new channel with one signal after each change of the snapshot. Changed has one reader
// (the outbox), so each other reader takes its own channel.
func (b *Book) Watch() <-chan struct{} {
	c := make(chan struct{}, 1)
	b.mu.Lock()
	b.watchers = append(b.watchers, c)
	b.mu.Unlock()
	return c
}

// secretAccount gives the observed account whose secret origin is a secret of the defined account.
func (b *Book) secretAccount(defined string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(b.secrets)) {
		for _, o := range b.secrets[id] {
			if o.Scope == agent.AgentSecretAccount && o.Agent == defined {
				return id, true
			}
		}
	}
	return "", false
}

// visorLoginAccount gives the account of the visor login of a harness: its own home for a separate
// harness, else the user's login. A harness that the visor does not list has none.
func (b *Book) visorLoginAccount(harness string) (string, bool) {
	b.mu.Lock()
	home := ""
	for _, l := range b.listed {
		if l.Harness == harness {
			home = l.Home
			break
		}
	}
	b.mu.Unlock()
	if home == "" {
		return "", false
	}
	return b.LoginAccount(harness, home)
}

// StartAccount gives the account that a new start on a runtime uses. defined is the defined account of the start, as
// agent.Session.DefinedAccount. It follows the rules of Linker.account for a session that has no token of its own:
// the secret of the defined account, else the visor login of the harness (oversire), or the user's login (orca and cli).
func (b *Book) StartAccount(runtime, harness, defined string) (string, bool) {
	if defined != "" {
		if id, ok := b.secretAccount(defined); ok {
			return id, true
		}
	}
	switch runtime {
	case agent.RuntimeOversire:
		return b.visorLoginAccount(harness)
	case agent.RuntimeOrca, agent.RuntimeCLI:
		return b.LoginAccount(harness, agent.OriginHomeUser)
	}
	return "", false
}
