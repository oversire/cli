package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/settings"
)

// AccountTTL is how long an explicit record of a session account stays.
const AccountTTL = 30 * 24 * time.Hour

// EventAdder takes the event rows (Writer).
type EventAdder interface {
	AddSession(ctx context.Context, id string, d event.Draft)
}

// Accounts keeps the Claude account of each harness session. An explicit record of the CLI
// wins over the defined account of the launch that OverSire started (the book). Only the
// explicit records go in core.db.
type Accounts struct {
	saveMu  sync.Mutex // one Record at a time; apart from mu, so a reader does not wait for the disk
	mu      sync.Mutex
	db      *store.DB // nil keeps the records in memory only
	records map[string]SessionAccount
	book    *Book
	clock   func() time.Time
	events  EventAdder
}

// NewAccounts keeps the records in memory only until Keep.
// book gives the defined account of a launch; clock is the time of a record.
func NewAccounts(book *Book, clock func() time.Time) *Accounts {
	if clock == nil {
		clock = time.Now
	}
	return &Accounts{book: book, clock: clock, records: map[string]SessionAccount{}}
}

// Keep loads the explicit records of db. Record writes them there. Call it before the first use.
func (a *Accounts) Keep(ctx context.Context, db *store.DB) error {
	docs, err := db.Docs(accountKind).All(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.db = db
	errs := []error{err}
	for _, d := range docs {
		var r SessionAccount
		if err := json.Unmarshal(d.Body, &r); err != nil {
			errs = append(errs, fmt.Errorf("session account %s: %w", d.ID, err))
			continue
		}
		a.records[r.Session] = r
	}
	return errors.Join(errs...)
}

// WithEvents writes a session.account_set row for each record that the daemon keeps.
func (a *Accounts) WithEvents(w EventAdder) *Accounts {
	a.events = w
	return a
}

// Record keeps the explicit account of a session: source cli, at the time of the clock.
// It writes the record and a session.account_set row. An empty session or a bad account is
// a refusal.
func (a *Accounts) Record(ctx context.Context, harnessSession, account string) (SessionAccount, error) {
	if harnessSession == "" {
		return SessionAccount{}, app.Refuse(app.Invalid, "The session id is empty.")
	}
	if err := settings.CheckAccountName(account); err != nil {
		return SessionAccount{}, app.Refuse(app.Invalid, "%s", err)
	}
	rec := SessionAccount{Session: harnessSession, Account: account, Source: "cli", At: a.clock()}
	if err := a.keep(ctx, rec); err != nil {
		return SessionAccount{}, err
	}
	if a.events != nil {
		payload, _ := json.Marshal(map[string]string{"account": account, "source": "cli"})
		a.events.AddSession(ctx, harnessSession, event.Draft{ID: "session:" + harnessSession + ":account", At: rec.At,
			Kind: KindSessionAccountSet, ActorType: event.ActorHuman, Via: "cli",
			Summary: fmt.Sprintf("Session %s now holds the Claude account %s (recorded).", shortSession(harnessSession), account),
			Payload: payload})
	}
	return rec, nil
}

// keep writes rec and drops the records older than AccountTTL, also when the caller stops.
func (a *Accounts) keep(ctx context.Context, rec SessionAccount) error {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	a.mu.Lock()
	next := map[string]SessionAccount{rec.Session: rec}
	var old []string
	cutoff := a.clock().Add(-AccountTTL)
	for k, r := range a.records {
		switch {
		case k == rec.Session:
		case r.At.Before(cutoff):
			old = append(old, k)
		default:
			next[k] = r
		}
	}
	db := a.db
	a.mu.Unlock()
	if db != nil {
		docs := db.Docs(accountKind)
		if err := db.Tx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
			for _, k := range old {
				if err := docs.DeleteTx(tx, k); err != nil {
					return err
				}
			}
			return docs.PutTx(tx, rec.Session, rec)
		}); err != nil {
			return err
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records = next
	return nil
}

// Account gives the Claude account name of a session: the explicit record first, else the
// defined account of the launch when it is a Claude account. ok is false when the session
// has no Claude account.
func (a *Accounts) Account(harnessSession string) (account, source string, ok bool) {
	if harnessSession == "" {
		return "", "", false
	}
	a.mu.Lock()
	rec, found := a.records[harnessSession]
	a.mu.Unlock()
	if found && a.clock().Before(rec.At.Add(AccountTTL)) {
		return rec.Account, rec.Source, true
	}
	s, inBook := a.book.ByHarness(harnessSession)
	if !inBook {
		return "", "", false
	}
	name, isClaude := strings.CutPrefix(s.DefinedAccount, "claude:")
	if !isClaude || settings.CheckAccountName(name) != nil {
		return "", "", false
	}
	return name, "defined", true
}

// Get gives the record of a session: the explicit record, else a record of the defined
// account of the launch. An unknown session is a NotFound refusal.
func (a *Accounts) Get(harnessSession string) (SessionAccount, error) {
	if harnessSession != "" {
		a.mu.Lock()
		rec, found := a.records[harnessSession]
		a.mu.Unlock()
		if found && a.clock().Before(rec.At.Add(AccountTTL)) {
			return rec, nil
		}
		if s, inBook := a.book.ByHarness(harnessSession); inBook {
			if name, isClaude := strings.CutPrefix(s.DefinedAccount, "claude:"); isClaude && settings.CheckAccountName(name) == nil {
				return SessionAccount{Session: harnessSession, Account: name, Source: "defined", At: s.UpdatedAt}, nil
			}
		}
	}
	return SessionAccount{}, app.Refuse(app.NotFound, "No account is recorded for %s.", harnessSession)
}

// shortSession names a session by the first 8 characters of its id, as the event summaries do.
func shortSession(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
