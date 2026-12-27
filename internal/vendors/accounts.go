package vendors

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/settings"
)

// Service is the Keychain service of the tokens. The account is Record.Name.
const Service = "oversire.vendor"

const maxListBody = 1 << 20

// Origin tells who added an account.
type Origin string

// A list of an older version also has accounts of an app.
const FromDaemon Origin = "daemon"

// Record is one account with no token.
type Record struct {
	Account  AccountID         `json:"account"`
	Values   map[string]string `json:"values"`
	Origin   Origin            `json:"origin"`
	HasToken bool              `json:"hasToken"` // the vault has one
}

// Name is <provider>:<id>, as in the CLI.
func (r Record) Name() string { return r.Account.Provider + ":" + r.Account.ID }

var ErrNoToken = errors.New("The account has no token.") //nolint:staticcheck // a person reads the text

// Options are the parts that Accounts uses. All but Builtin and OnChange are necessary.
// Peers is necessary only for TakeHome.
type Options struct {
	Vault secret.Vault
	DB    *store.DB   // core.db: it keeps the account list
	Home  func() bool // this machine is home
	Plan  func() Plan
	Peers settings.Peers // reads the old home
	Log   *slog.Logger
	// Builtin are the accounts that always exist. They have no record in the list and no token.
	Builtin []AccountID
	// OnChange gets the accounts whose record or token changed, after each good Save, Remove and TakeHome.
	OnChange func(changed []AccountID)
}

// Plan is what the settings and the catalog say about the accounts.
type Plan struct {
	Links  []VendorProjectLink // project → tracker account
	Owners map[string][]string // GitHub owner → repos; an owner with no repo too
}

// row is one account of the stored list.
type row struct {
	Record
	// Stale: an older version changed the values and got no token, so the stored token is not for them.
	Stale bool `json:"stale,omitempty"`
}

type index struct {
	Accounts map[string]row `json:"accounts"` // by Record.Name
}

// Accounts is the store of the vendor accounts of this machine and of their tokens (OVERSIRE-1236, OVERSIRE-1283).
// The home daemon owns them: Desk adds and removes them. A token goes only to the secret store of the machine: no log
// line, error or database row holds one.
type Accounts struct {
	o    Options
	docs *store.Docs

	mu     sync.Mutex
	idx    index
	tokens map[string]string
}

// NewAccounts reads the account list when there is one.
func NewAccounts(ctx context.Context, o Options) (*Accounts, error) {
	a := &Accounts{o: o, docs: o.DB.Docs(accountsKind), tokens: map[string]string{}}
	if _, err := a.docs.Get(ctx, accountsID, &a.idx); err != nil {
		return nil, fmt.Errorf("vendors: read the account list: %w", err)
	}
	return a, nil
}

// TakeHome takes the tracker accounts of the old home (fleet.HomeTaker). A token does not move: an account that this
// machine has with the same values keeps its token. It removes no account. An old daemon has no list.
func (a *Accounts) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var raw json.RawMessage
	err = a.o.Peers.Do(ctx, "GET", base+"/v1/vendor-accounts", token, nil, &raw)
	remote, answered := errors.AsType[*app.RemoteError](err)
	switch {
	case errors.Is(err, app.ErrDown):
		return 0, true, nil
	case answered && (remote.Code == 404 || remote.Code == 405): // an old daemon has no list
		return 0, false, nil
	case answered:
		return 0, false, fmt.Errorf("vendors: the old home answered %s", remote.Status)
	case errors.Is(err, app.ErrBadAnswer):
		return 0, false, badList(cause(err))
	case err != nil:
		return 0, false, err
	}
	var in []Record
	if err := json.NewDecoder(io.LimitReader(bytes.NewReader(raw), maxListBody)).Decode(&in); err != nil {
		return 0, false, badList(err)
	}
	records, err = a.take(ctx, in)
	return records, false, err
}

func badList(err error) error { return fmt.Errorf("vendors: the answer of the old home: %w", err) }

// cause drops the URL that Peers adds to a bad answer: the last wrapped error is the cause.
func cause(err error) error {
	if wrapped, ok := err.(interface{ Unwrap() []error }); ok {
		all := wrapped.Unwrap()
		return all[len(all)-1]
	}
	return err
}

// take adds the records of the old home that are new or have other values.
func (a *Accounts) take(ctx context.Context, in []Record) (records int, err error) {
	var changed []AccountID
	defer func() {
		if err == nil {
			a.changed(changed)
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cloneLocked()
	for _, rec := range in {
		if old, ok := next.Accounts[rec.Name()]; ok && maps.Equal(old.Values, rec.Values) {
			continue
		}
		rec.HasToken = false
		next.Accounts[rec.Name()] = row{Record: rec}
		changed = append(changed, rec.Account)
	}
	if len(changed) > 0 {
		if err := a.writeLocked(ctx, next); err != nil {
			return 0, err
		}
	}
	return len(in), nil
}

// Save writes the token and then the record of an account that the daemon adds. The token is not empty.
func (a *Accounts) Save(ctx context.Context, id AccountID, values map[string]string, token string) (err error) {
	defer func() {
		if err == nil {
			a.changed([]AccountID{id})
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	rec := Record{Account: id, Values: maps.Clone(values), Origin: FromDaemon, HasToken: true}
	name := rec.Name()
	if err := a.keepLocked(ctx, name, a.idx.Accounts[name].HasToken, token); err != nil {
		// Not the cause: the text of a child process can hold the value.
		return fmt.Errorf("The secret store did not keep the token of %s.", name) //nolint:staticcheck // a person reads the text
	}
	next := a.cloneLocked()
	next.Accounts[name] = row{Record: rec}
	return a.writeLocked(ctx, next)
}

// Remove deletes the record, its token and the value in memory. false: there is no record.
func (a *Accounts) Remove(ctx context.Context, id AccountID) (removed bool, err error) {
	defer func() {
		if removed {
			a.changed([]AccountID{id})
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	name := Record{Account: id}.Name()
	if _, ok := a.idx.Accounts[name]; !ok {
		return false, nil
	}
	next := a.cloneLocked()
	delete(next.Accounts, name)
	// The record goes first: Vault.Delete gives no error.
	if err := a.writeLocked(ctx, next); err != nil {
		return false, err
	}
	a.o.Vault.Delete(ctx, name)
	delete(a.tokens, name)
	return true, nil
}

func (a *Accounts) cloneLocked() index {
	next := index{Accounts: map[string]row{}}
	maps.Copy(next.Accounts, a.idx.Accounts)
	return next
}

// writeLocked saves the list, also when the caller stops: the vault has the token of it.
func (a *Accounts) writeLocked(ctx context.Context, next index) error {
	if err := a.docs.Put(context.WithoutCancel(ctx), accountsID, next); err != nil {
		a.o.Log.ErrorContext(ctx, "vendors: save the account list", "err", err)
		return errors.New("The daemon did not save the account list.") //nolint:staticcheck // a person reads the text
	}
	a.idx = next
	return nil
}

func (a *Accounts) changed(ids []AccountID) {
	if a.o.OnChange != nil {
		a.o.OnChange(ids)
	}
}

// keepLocked gives the token to the vault when it is not the stored one.
func (a *Accounts) keepLocked(ctx context.Context, name string, stored bool, token string) error {
	if stored {
		if v, err := a.readLocked(ctx, name); err == nil && v == token {
			return nil
		}
	}
	delete(a.tokens, name)
	if err := a.o.Vault.Set(ctx, name, token); err != nil {
		return err
	}
	a.tokens[name] = token
	return nil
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

// List gives the accounts, sorted by name: the stored tracker accounts, and one GitHub and one GitHub Actions
// account for each owner of the plan.
func (a *Accounts) List() []Record {
	out := a.Stored()
	for _, id := range a.o.Builtin {
		out = append(out, Record{Account: id, Values: map[string]string{}, Origin: FromDaemon})
	}
	for owner, repos := range a.o.Plan().Owners {
		for _, vendor := range []string{"github", "github-actions"} {
			out = append(out, Record{Account: AccountID{Provider: vendor, ID: owner},
				Values: map[string]string{"owner": owner, "repos": strings.Join(repos, ",")}, Origin: FromDaemon})
		}
	}
	slices.SortFunc(out, func(x, y Record) int { return cmp.Compare(x.Name(), y.Name()) })
	return out
}

// Stored gives the tracker accounts of the stored list, for a new home. It skips the GitHub accounts of an old list.
func (a *Accounts) Stored() []Record {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Record, 0, len(a.idx.Accounts))
	for _, stored := range a.idx.Accounts {
		if r := stored.Record; !repoVendor(r.Account.Provider) {
			r.Values = maps.Clone(r.Values)
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(x, y Record) int { return cmp.Compare(x.Name(), y.Name()) })
	return out
}

// Projects gives the project links of the plan.
func (a *Accounts) Projects() []VendorProjectLink { return a.o.Plan().Links }

// Token gives the token of an account.
func (a *Accounts) Token(ctx context.Context, id AccountID) (string, error) {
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

// Current tells if the daemon can use its accounts: the home has them.
func (a *Accounts) Current() bool { return a.o.Home() }

// repoVendor tells that the accounts of the vendor follow the repos of the plan.
func repoVendor(id string) bool { return id == "github" || id == "github-actions" }
