// Package vendors keeps the vendor accounts of this machine and their tokens (OVERSIRE-1236).
// The app of the machine gives the list. With no app, Desk adds and removes them. A token goes only to the secret store of the machine:
// no log line, error or index file holds one.
package vendors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/oversire/cli/agentsecret"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Service is the Keychain service of the tokens. The account is Record.Name.
const Service = "oversire.vendor"

const maxSyncBody = 1 << 20

// Origin tells who added an account.
type Origin string

const (
	FromApp    Origin = "app"
	FromDaemon Origin = "daemon"
)

// Record is one account with no token.
type Record struct {
	Account  wire.AccountID    `json:"account"`
	Values   map[string]string `json:"values"`
	Origin   Origin            `json:"origin"`
	HasToken bool              `json:"hasToken"` // the vault has one
}

// Name is <provider>:<id>, as in the CLI.
func (r Record) Name() string { return r.Account.Provider + ":" + r.Account.ID }

var (
	ErrNoToken = errors.New("The account has no token.")
	ErrNotHome = errors.New("This machine is not home.")
)

// Options are the parts that Accounts uses. All are necessary.
type Options struct {
	Vault   agentsecret.Vault
	Path    string        // the index file
	Joins   func() uint64 // server.Server.Joins
	AppHere func() bool   // this machine has an app
	Home    func() bool   // this machine is home
	Log     *slog.Logger
	// OnChange gets the accounts whose record or token changed, after each good Sync, Save and Remove. It can be nil.
	OnChange func(changed []wire.AccountID)
}

// row is one account of the index file.
type row struct {
	Record
	// Stale: the last list changed the values and gave no token, so the stored token is not for them.
	Stale bool `json:"stale,omitempty"`
}

type index struct {
	Listed   bool                      `json:"listed"`   // a list is stored, and the home role did not change after it
	Accounts map[string]row            `json:"accounts"` // by Record.Name
	Projects *[]wire.VendorProjectLink `json:"projects,omitempty"`
}

// Accounts is the store of the vendor accounts of this machine.
type Accounts struct {
	o       Options
	expects atomic.Uint64 // calls of Expect

	mu       sync.Mutex
	idx      index
	home     bool
	joins    uint64 // Joins at the start of the last Sync
	expected uint64 // expects at the start of the last Sync
	tokens   map[string]string
}

// NewAccounts reads the index file when it exists.
func NewAccounts(o Options) (*Accounts, error) {
	a := &Accounts{o: o, home: o.Home(), tokens: map[string]string{}}
	data, err := os.ReadFile(o.Path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &a.idx); err != nil {
		return nil, fmt.Errorf("vendors: read %s: %w", o.Path, err)
	}
	if !a.home {
		a.dropListLocked()
	}
	return a, nil
}

// Sync makes the copy the same as the list of the app and writes only the differences. One call runs at a time.
// After an error the copy is not current.
func (a *Accounts) Sync(ctx context.Context, in wire.VendorAccountsSync) (res wire.VendorAccountsSyncResult, err error) {
	// Read before the work: a connect or an Expect in the middle of the call makes the copy not current.
	joins, expects := a.o.Joins(), a.expects.Load()
	var changed []wire.AccountID
	// The first defer runs last: OnChange reads the accounts, so it comes after the unlock.
	defer func() {
		if err == nil {
			a.changed(changed)
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	res = wire.VendorAccountsSyncResult{Refused: []wire.VendorAccountRefusal{}}
	a.readRoleLocked()
	if !a.home {
		return res, ErrNotHome
	}
	next := index{Listed: true, Accounts: map[string]row{}, Projects: a.idx.Projects}
	if in.Projects != nil {
		next.Projects = in.Projects
	}
	for _, s := range in.Accounts {
		rec := Record{Account: s.Account, Values: s.Values, Origin: FromApp}
		name := rec.Name()
		old, known := a.idx.Accounts[name]
		var reason string
		switch {
		case s.Token != "" && (s.Account.Provider == "github" || s.Account.Provider == "github-actions"):
			reason = "noTokenAllowed" // gh keeps its own login
		case s.Token == "" && old.HasToken && !maps.Equal(old.Values, s.Values):
			reason = "needsToken"
			old.Stale = true
		}
		if reason != "" {
			res.Refused = append(res.Refused, wire.VendorAccountRefusal{Account: s.Account, Reason: reason})
			if known {
				next.Accounts[name] = old
			}
			continue
		}
		wrote := false
		if s.Token != "" {
			var err error
			if wrote, err = a.keepLocked(ctx, name, old.HasToken, s.Token); err != nil {
				a.dropListLocked()
				// Not the cause: the text of a child process can hold the value.
				return res, fmt.Errorf("The secret store did not keep the token of %s.", name)
			}
		}
		rec.HasToken = s.Token != "" || old.HasToken
		next.Accounts[name] = row{Record: rec}
		if wrote || !known || old.Stale || old.HasToken != rec.HasToken || !maps.Equal(old.Values, rec.Values) {
			changed = append(changed, s.Account)
		}
	}
	var gone []string
	for name, r := range a.idx.Accounts {
		if _, ok := next.Accounts[name]; ok {
			continue
		}
		if r.Origin == FromDaemon {
			next.Accounts[name] = r
		} else {
			gone = append(gone, name)
			changed = append(changed, r.Account)
		}
	}
	if !reflect.DeepEqual(a.idx, next) {
		if err := config.WriteJSON(a.o.Path, next); err != nil {
			a.o.Log.Error("vendors: save the account list", "err", err)
			a.dropListLocked()
			return res, errors.New("The daemon did not save the account list.")
		}
	}
	a.idx, a.joins, a.expected = next, joins, expects
	// After the index: a row never names a token that is gone.
	for _, name := range gone {
		a.o.Vault.Delete(ctx, name)
		delete(a.tokens, name)
	}
	res.Accounts = len(next.Accounts)
	return res, nil
}

// Save writes the token and then the record of an account that the daemon adds. The token is not empty.
func (a *Accounts) Save(ctx context.Context, id wire.AccountID, values map[string]string, token string) (err error) {
	defer func() {
		if err == nil {
			a.changed([]wire.AccountID{id})
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	rec := Record{Account: id, Values: maps.Clone(values), Origin: FromDaemon, HasToken: true}
	name := rec.Name()
	if _, err := a.keepLocked(ctx, name, a.idx.Accounts[name].HasToken, token); err != nil {
		// Not the cause: the text of a child process can hold the value.
		return fmt.Errorf("The secret store did not keep the token of %s.", name)
	}
	next := a.idx
	next.Accounts = maps.Clone(a.idx.Accounts)
	if next.Accounts == nil {
		next.Accounts = map[string]row{}
	}
	next.Accounts[name] = row{Record: rec}
	return a.writeLocked(next)
}

// Remove deletes the record, its token and the value in memory. false: there is no record.
func (a *Accounts) Remove(ctx context.Context, id wire.AccountID) (removed bool, err error) {
	defer func() {
		if removed {
			a.changed([]wire.AccountID{id})
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	name := Record{Account: id}.Name()
	if _, ok := a.idx.Accounts[name]; !ok {
		return false, nil
	}
	next := a.idx
	next.Accounts = maps.Clone(a.idx.Accounts)
	delete(next.Accounts, name)
	// The record goes first: Vault.Delete gives no error.
	if err := a.writeLocked(next); err != nil {
		return false, err
	}
	a.o.Vault.Delete(ctx, name)
	delete(a.tokens, name)
	return true, nil
}

func (a *Accounts) writeLocked(next index) error {
	if err := config.WriteJSON(a.o.Path, next); err != nil {
		a.o.Log.Error("vendors: save the account list", "err", err)
		return errors.New("The daemon did not save the account list.")
	}
	a.idx = next
	return nil
}

func (a *Accounts) changed(ids []wire.AccountID) {
	if a.o.OnChange != nil {
		a.o.OnChange(ids)
	}
}

// keepLocked gives the token to the vault when it is not the stored one. wrote tells that it did.
func (a *Accounts) keepLocked(ctx context.Context, name string, stored bool, token string) (wrote bool, err error) {
	if stored {
		if v, err := a.readLocked(ctx, name); err == nil && v == token {
			return false, nil
		}
	}
	delete(a.tokens, name)
	if err := a.o.Vault.Set(ctx, name, token); err != nil {
		return false, err
	}
	a.tokens[name] = token
	return true, nil
}

// readLocked reads the vault one time, then keeps the value in memory.
func (a *Accounts) readLocked(ctx context.Context, name string) (string, error) {
	if v, ok := a.tokens[name]; ok {
		return v, nil
	}
	v, err := a.o.Vault.Get(ctx, name)
	if err == nil {
		a.tokens[name] = v
	}
	return v, err
}

// List gives the accounts, sorted by name.
func (a *Accounts) List() []Record {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Record, 0, len(a.idx.Accounts))
	for _, name := range slices.Sorted(maps.Keys(a.idx.Accounts)) {
		r := a.idx.Accounts[name].Record
		r.Values = maps.Clone(r.Values)
		out = append(out, r)
	}
	return out
}

// Projects gives the project links. known is false until a list had them.
func (a *Accounts) Projects() (links []wire.VendorProjectLink, known bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.idx.Projects == nil {
		return nil, false
	}
	return slices.Clone(*a.idx.Projects), true
}

// Token gives the token of an account.
func (a *Accounts) Token(ctx context.Context, id wire.AccountID) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	name := Record{Account: id}.Name()
	if r := a.idx.Accounts[name]; !r.HasToken || r.Stale {
		return "", ErrNoToken
	}
	v, err := a.readLocked(ctx, name)
	if err != nil {
		return "", ErrNoToken
	}
	return v, nil
}

// Current tells if the daemon can use its copy. With no app here the daemon is the owner. Else the copy needs
// a stored list, with no app connect and no Expect after the start of that list.
func (a *Accounts) Current() bool {
	if !a.o.AppHere() {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.idx.Listed && a.joins == a.o.Joins() && a.expected == a.expects.Load()
}

// Expect makes the copy not current until a Sync that starts after it.
func (a *Accounts) Expect() { a.expects.Add(1) }

// GroupChanged reads the home role again. After a change the stored list does not count until the next Sync.
func (a *Accounts) GroupChanged() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.readRoleLocked()
}

func (a *Accounts) readRoleLocked() {
	if home := a.o.Home(); home != a.home {
		a.home = home
		a.dropListLocked()
	}
}

// dropListLocked makes the stored list not current, also after a restart.
func (a *Accounts) dropListLocked() {
	if !a.idx.Listed {
		return
	}
	a.idx.Listed = false
	if err := config.WriteJSON(a.o.Path, a.idx); err != nil {
		a.o.Log.Error("vendors: save the account list", "err", err)
	}
}

// Routes gives the route of the app of this machine.
func (a *Accounts) Routes() []server.Route {
	return []server.Route{{Pattern: "PUT /v1/vendor-accounts", Access: server.HostOnly, Handle: a.put}}
}

func (a *Accounts) put(w http.ResponseWriter, r *http.Request) {
	// Not server.ReadJSON: its error can hold a part of the body, and the access log keeps the error text.
	var in wire.VendorAccountsSync
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSyncBody))
	// An absent list is not an empty list: an empty list removes the accounts.
	if err != nil || wire.Decode(body, &in) != nil || in.Accounts == nil ||
		slices.ContainsFunc(in.Accounts, func(s wire.VendorAccountSecret) bool { return s.Account.Provider == "" || s.Account.ID == "" }) {
		server.WriteError(w, http.StatusBadRequest, "The account list is not valid.")
		return
	}
	res, err := a.Sync(r.Context(), in)
	switch {
	case errors.Is(err, ErrNotHome):
		server.WriteError(w, http.StatusConflict, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, res)
	}
}
