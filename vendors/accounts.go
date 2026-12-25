// Package vendors keeps the vendor accounts of this machine and their tokens (OVERSIRE-1236, OVERSIRE-1283).
// The home daemon owns them: Desk adds and removes them. A token goes only to the secret store of the machine: no log line, error or index file holds one.
package vendors

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Service is the Keychain service of the tokens. The account is Record.Name.
const Service = "oversire.vendor"

const maxListBody = 1 << 20

// Origin tells who added an account.
type Origin string

// An index of an older version also has accounts of an app.
const FromDaemon Origin = "daemon"

// Record is one account with no token.
type Record struct {
	Account  wire.AccountID    `json:"account"`
	Values   map[string]string `json:"values"`
	Origin   Origin            `json:"origin"`
	HasToken bool              `json:"hasToken"` // the vault has one
}

// Name is <provider>:<id>, as in the CLI.
func (r Record) Name() string { return r.Account.Provider + ":" + r.Account.ID }

var ErrNoToken = errors.New("The account has no token.")

// Options are the parts that Accounts uses. All but Builtin and OnChange are necessary.
type Options struct {
	Vault secret.Vault
	Path  string      // the index file
	Home  func() bool // this machine is home
	Plan  func() Plan
	Log   *slog.Logger
	// Builtin are the accounts that always exist. They have no record in the index and no token.
	Builtin []wire.AccountID
	// OnChange gets the accounts whose record or token changed, after each good Save, Remove and TakeHome.
	OnChange func(changed []wire.AccountID)
}

// Plan is what the settings and the catalog say about the accounts.
type Plan struct {
	Links  []wire.VendorProjectLink // project → tracker account
	Owners map[string][]string      // GitHub owner → repos; an owner with no repo too
}

// row is one account of the index file.
type row struct {
	Record
	// Stale: an older version changed the values and got no token, so the stored token is not for them.
	Stale bool `json:"stale,omitempty"`
}

type index struct {
	Accounts map[string]row `json:"accounts"` // by Record.Name
}

// Accounts is the store of the vendor accounts of this machine.
type Accounts struct {
	o Options

	mu     sync.Mutex
	idx    index
	tokens map[string]string
}

// NewAccounts reads the index file when it exists.
func NewAccounts(o Options) (*Accounts, error) {
	a := &Accounts{o: o, tokens: map[string]string{}}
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
	return a, nil
}

// TakeHome takes the tracker accounts of the old home (group.HomeTaker). A token does not move: an account that this
// machine has with the same values keeps its token. It removes no account. An old daemon has no list.
func (a *Accounts) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/vendor-accounts", nil)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, true, nil
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed: // an old daemon has no list
		return 0, false, nil
	default:
		return 0, false, fmt.Errorf("vendors: the old home answered %s", resp.Status)
	}
	var in []Record
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxListBody)).Decode(&in); err != nil {
		return 0, false, fmt.Errorf("vendors: the answer of the old home: %w", err)
	}
	var changed []wire.AccountID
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
		if err := a.writeLocked(next); err != nil {
			return 0, false, err
		}
	}
	return len(in), false, nil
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
	if err := a.keepLocked(ctx, name, a.idx.Accounts[name].HasToken, token); err != nil {
		// Not the cause: the text of a child process can hold the value.
		return fmt.Errorf("The secret store did not keep the token of %s.", name)
	}
	next := a.cloneLocked()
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
	next := a.cloneLocked()
	delete(next.Accounts, name)
	// The record goes first: Vault.Delete gives no error.
	if err := a.writeLocked(next); err != nil {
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
	out := a.stored()
	for _, id := range a.o.Builtin {
		out = append(out, Record{Account: id, Values: map[string]string{}, Origin: FromDaemon})
	}
	for owner, repos := range a.o.Plan().Owners {
		for _, vendor := range []string{"github", "github-actions"} {
			out = append(out, Record{Account: wire.AccountID{Provider: vendor, ID: owner},
				Values: map[string]string{"owner": owner, "repos": strings.Join(repos, ",")}, Origin: FromDaemon})
		}
	}
	slices.SortFunc(out, func(x, y Record) int { return cmp.Compare(x.Name(), y.Name()) })
	return out
}

// stored gives the tracker accounts of the index file. It skips the GitHub accounts of an old list.
func (a *Accounts) stored() []Record {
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
func (a *Accounts) Projects() []wire.VendorProjectLink { return a.o.Plan().Links }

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

// Current tells if the daemon can use its accounts: the home has them.
func (a *Accounts) Current() bool { return a.o.Home() }

// Routes gives the read of a new home.
func (a *Accounts) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/vendor-accounts", Access: server.Member, Handle: a.get},
	}
}

func (a *Accounts) get(w http.ResponseWriter, _ *http.Request) {
	server.WriteJSON(w, http.StatusOK, a.stored())
}
