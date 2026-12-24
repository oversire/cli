// Package vendors keeps the vendor accounts of this machine and their tokens (OVERSIRE-1236, OVERSIRE-1283).
// The home daemon owns them: Desk adds and removes them. An app of release 1 sends its list only while it holds the
// automations lease. A token goes only to the secret store of the machine: no log line, error or index file holds one.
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
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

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
	errOwns    = errors.New("The daemon owns the accounts.")
)

// Options are the parts that Accounts uses. All are necessary.
type Options struct {
	Vault agentsecret.Vault
	Path  string      // the index file
	Home  func() bool // this machine is home
	Owns  func() bool // (*lease.Keeper).Owns: no app sends its list
	Plan  func() Plan
	Log   *slog.Logger
	// OnChange gets the accounts whose record or token changed, after each good Sync, Save, Remove and TakeHome. It can be nil.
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
	// Stale: the last list changed the values and gave no token, so the stored token is not for them.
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

// Sync makes the tracker accounts the same as the list of an app of release 1 and writes only the differences. It
// takes the list only while the daemon does not own the accounts. One call runs at a time.
func (a *Accounts) Sync(ctx context.Context, in wire.VendorAccountsSync) (res wire.VendorAccountsSyncResult, err error) {
	var changed []wire.AccountID
	// The first defer runs last: OnChange reads the accounts, so it comes after the unlock.
	defer func() {
		if err == nil {
			a.changed(changed)
		}
	}()
	res = wire.VendorAccountsSyncResult{Refused: []wire.VendorAccountRefusal{}}
	switch {
	case !a.o.Home():
		return res, ErrNotHome
	case a.o.Owns():
		return res, errOwns
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	next := index{Accounts: map[string]row{}}
	for _, s := range in.Accounts {
		if repoVendor(s.Account.Provider) {
			continue // Plan gives them
		}
		rec := Record{Account: s.Account, Values: s.Values, Origin: FromApp}
		name := rec.Name()
		old, known := a.idx.Accounts[name]
		if s.Token == "" && old.HasToken && !maps.Equal(old.Values, s.Values) {
			res.Refused = append(res.Refused, wire.VendorAccountRefusal{Account: s.Account, Reason: "needsToken"})
			old.Stale = true
			next.Accounts[name] = old
			continue
		}
		wrote := false
		if s.Token != "" {
			var err error
			if wrote, err = a.keepLocked(ctx, name, old.HasToken, s.Token); err != nil {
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
		if err := a.writeLocked(next); err != nil {
			return res, err
		}
	}
	// After the index: a row never names a token that is gone.
	for _, name := range gone {
		a.o.Vault.Delete(ctx, name)
		delete(a.tokens, name)
	}
	res.Accounts = len(next.Accounts)
	return res, nil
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
	case http.StatusNotFound, http.StatusMethodNotAllowed: // an old daemon has only the PUT
		return 0, false, nil
	default:
		return 0, false, fmt.Errorf("vendors: the old home answered %s", resp.Status)
	}
	var in []Record
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSyncBody)).Decode(&in); err != nil {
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
	if _, err := a.keepLocked(ctx, name, a.idx.Accounts[name].HasToken, token); err != nil {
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

// List gives the accounts, sorted by name: the stored tracker accounts, and one GitHub and one GitHub Actions
// account for each owner of the plan.
func (a *Accounts) List() []Record {
	out := a.stored()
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

// Routes gives the list of an app of release 1 and the read of a new home.
func (a *Accounts) Routes() []server.Route {
	return []server.Route{
		{Pattern: "PUT /v1/vendor-accounts", Access: server.HostOnly, Handle: a.put},
		{Pattern: "GET /v1/vendor-accounts", Access: server.Member, Handle: a.get},
	}
}

func (a *Accounts) get(w http.ResponseWriter, _ *http.Request) {
	server.WriteJSON(w, http.StatusOK, a.stored())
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
	// Not 409: after a 409 an app of release 1 stops for good.
	case errors.Is(err, errOwns):
		server.WriteError(w, http.StatusServiceUnavailable, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, res)
	}
}
