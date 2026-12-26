package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// AccountTTL is how long an explicit record of a session account stays.
const AccountTTL = 30 * 24 * time.Hour

// EventAdder takes the event rows (capture.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, session string, d wire.EventDraft)
}

// Accounts keeps the Claude account of each harness session. An explicit record of the CLI
// wins over the defined account of the launch that OverSire started (the book). Only the
// explicit records go in the file.
type Accounts struct {
	mu      sync.Mutex
	path    string
	records map[string]wire.SessionAccount
	book    *Book
	clock   func() time.Time
	events  EventAdder
}

// NewAccounts reads the explicit records of path and drops the records older than 30 days.
// book gives the defined account of a launch; clock is the time of a record.
func NewAccounts(path string, book *Book, clock func() time.Time) *Accounts {
	if clock == nil {
		clock = time.Now
	}
	a := &Accounts{path: path, book: book, clock: clock, records: map[string]wire.SessionAccount{}}
	a.load()
	return a
}

// WithEvents writes a session.account_set row for each record that the daemon keeps.
func (a *Accounts) WithEvents(w EventAdder) *Accounts {
	a.events = w
	return a
}

type accountsFile struct {
	Records []wire.SessionAccount `json:"records"`
}

func (a *Accounts) load() {
	b, err := os.ReadFile(a.path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		return
	}
	var f accountsFile
	if json.Unmarshal(b, &f) != nil {
		return
	}
	cutoff := a.clock().Add(-AccountTTL)
	for _, r := range f.Records {
		if r.Session != "" && !r.At.Before(cutoff) {
			a.records[r.Session] = r
		}
	}
}

// Record keeps the explicit account of a session: source cli, at the time of the clock.
// It writes the file and a session.account_set row. An empty session or a bad account is
// a refusal.
func (a *Accounts) Record(ctx context.Context, harnessSession, account string) (wire.SessionAccount, error) {
	if harnessSession == "" {
		return wire.SessionAccount{}, server.Refuse(server.Invalid, "The session id is empty.")
	}
	if err := wire.CheckAccountName(account); err != nil {
		return wire.SessionAccount{}, server.Refuse(server.Invalid, "%s", err)
	}
	rec := wire.SessionAccount{Session: harnessSession, Account: account, Source: "cli", At: a.clock()}
	a.mu.Lock()
	defer a.mu.Unlock()
	next := make(map[string]wire.SessionAccount, len(a.records)+1)
	cutoff := a.clock().Add(-AccountTTL)
	for k, r := range a.records {
		if !r.At.Before(cutoff) {
			next[k] = r
		}
	}
	next[harnessSession] = rec
	if err := a.write(next); err != nil {
		return wire.SessionAccount{}, err
	}
	a.records = next
	if a.events != nil {
		payload, _ := json.Marshal(map[string]string{"account": account, "source": "cli"})
		a.events.AddSession(ctx, harnessSession, wire.EventDraft{ID: "session:" + harnessSession + ":account", At: rec.At,
			Kind: wire.KindSessionAccountSet, ActorType: wire.ActorHuman, Via: "cli",
			Summary: fmt.Sprintf("Session %s now holds the Claude account %s (recorded).", shortSession(harnessSession), account),
			Payload: payload})
	}
	return rec, nil
}

func (a *Accounts) write(records map[string]wire.SessionAccount) error {
	list := make([]wire.SessionAccount, 0, len(records))
	for _, r := range records {
		list = append(list, r)
	}
	slices.SortFunc(list, func(x, y wire.SessionAccount) int { return strings.Compare(x.Session, y.Session) })
	return config.WriteJSON(a.path, accountsFile{Records: list})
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
	if !isClaude || wire.CheckAccountName(name) != nil {
		return "", "", false
	}
	return name, "defined", true
}

// Get gives the record of a session: the explicit record, else a record of the defined
// account of the launch. An unknown session is a NotFound refusal.
func (a *Accounts) Get(harnessSession string) (wire.SessionAccount, error) {
	if harnessSession != "" {
		a.mu.Lock()
		rec, found := a.records[harnessSession]
		a.mu.Unlock()
		if found && a.clock().Before(rec.At.Add(AccountTTL)) {
			return rec, nil
		}
		if s, inBook := a.book.ByHarness(harnessSession); inBook {
			if name, isClaude := strings.CutPrefix(s.DefinedAccount, "claude:"); isClaude && wire.CheckAccountName(name) == nil {
				return wire.SessionAccount{Session: harnessSession, Account: name, Source: "defined", At: s.UpdatedAt}, nil
			}
		}
	}
	return wire.SessionAccount{}, server.Refuse(server.NotFound, "No account is recorded for %s.", harnessSession)
}

// Routes gives the routes of the session accounts. Both read and write the records of this
// Mac, so they are loopback only.
func (a *Accounts) Routes() []server.Route {
	return []server.Route{
		{Pattern: "PUT /v1/session-accounts/{session}", Access: server.LoopbackOnly, Handle: a.putRoute},
		{Pattern: "GET /v1/session-accounts/{session}", Access: server.LoopbackOnly, Handle: a.getRoute},
	}
}

const maxAccountBody = 4 << 10

func (a *Accounts) putRoute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Account string `json:"account"`
	}
	if !server.Decode(w, r, maxAccountBody, "session account", &in) {
		return
	}
	rec, err := a.Record(r.Context(), r.PathValue("session"), in.Account)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, rec)
}

func (a *Accounts) getRoute(w http.ResponseWriter, r *http.Request) {
	rec, err := a.Get(r.PathValue("session"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, rec)
}

// shortSession names a session by the first 8 characters of its id, as the event summaries do.
func shortSession(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
