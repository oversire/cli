// Package agentsecret keeps the secret env values of the agents on the home daemon (OVERSIRE-401).
// A value goes to the Keychain on stdin, never in argv. It leaves home only for a daemon of the group, at a launch,
// and the runner keeps it in memory only. No log line, event or error holds a value.
package agentsecret

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/secret"
	"github.com/oversire/cli/wire"
)

// Service is the Keychain service of the values. The account is <scope>/<agent>/<KEY>.
const Service = "oversire.agent-env"

// Keychain keeps one value for each account in the Keychain (secret.Store), with a 0600 file for each account as the fallback.
// The value is base64 in the item, because secret.Store refuses quotes, backslashes and new lines.
type Keychain struct {
	run     secret.Runner
	goos    string
	service string
	dir     string
	look    func(string) (string, error)
}

// NewKeychain makes the Keychain of one service. dir holds the fallback files. goos "" uses the files only.
func NewKeychain(run secret.Runner, goos, service, dir string, look func(string) (string, error)) *Keychain {
	return &Keychain{run: run, goos: goos, service: service, dir: dir, look: look}
}

func (k *Keychain) item(account string) *secret.Store {
	sum := sha256.Sum256([]byte(account))
	return secret.New(k.run, k.goos, k.service, filepath.Join(k.dir, hex.EncodeToString(sum[:16])), k.look)
}

func (k *Keychain) Set(ctx context.Context, account, value string) error {
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return err
	}
	return k.item(account).Set(ctx, account, base64.StdEncoding.EncodeToString([]byte(value)))
}

func (k *Keychain) Get(ctx context.Context, account string) (string, error) {
	v, err := k.item(account).Get(ctx, account)
	if err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return "", errors.New("agentsecret: the stored value is not valid")
	}
	return string(b), nil
}

func (k *Keychain) Delete(ctx context.Context, account string) { k.item(account).Delete(ctx, account) }

// Vault keeps one value for each account (*Keychain).
type Vault interface {
	Set(ctx context.Context, account, value string) error
	Get(ctx context.Context, account string) (string, error)
	Delete(ctx context.Context, account string)
}

// tokenAccount is the agent account of a login token (OVERSIRE-851). It holds the id, never the value.
type tokenAccount struct {
	ID      string          `json:"id"`
	Harness string          `json:"harness"`
	Login   wire.AgentLogin `json:"login"`
}

// indexRow is one row of the index file. The account is not in the GET answer.
type indexRow struct {
	wire.AgentSecretKey
	Account *tokenAccount `json:"account,omitempty"`
}

type indexFile struct {
	Secrets []indexRow `json:"secrets"`
}

// SecretAccount is a secret that holds a login token, with the agent-wire id of the token.
type SecretAccount struct {
	Key     wire.AgentSecretKey
	ID      string
	Harness string
	Login   wire.AgentLogin
}

// accountOf gives the token account of the first harness that knows key as a login key.
func accountOf(key, value string, harnesses []string) *tokenAccount {
	env := map[string]string{key: value}
	for _, h := range harnesses {
		if a, ok := agentwire.TokenAccount(agentwire.Harness(h), env); ok {
			return &tokenAccount{ID: a.ID, Harness: h, Login: wire.AgentLogin(a.Login)}
		}
	}
	return nil
}

// Store is the values in the vault plus an index of the keys, their set times and their token accounts. GET reads the index only.
type Store struct {
	vault Vault
	path  string
	clock func() time.Time

	mu   sync.Mutex
	keys []indexRow
}

// NewStore reads the index at path (<data>/agent-secrets.json) when it exists.
func NewStore(vault Vault, path string, clock func() time.Time) (*Store, error) {
	if clock == nil {
		clock = time.Now
	}
	s := &Store{vault: vault, path: path, clock: clock, keys: []indexRow{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var f indexFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("agentsecret: read %s: %w", path, err)
	}
	if f.Secrets != nil {
		s.keys = f.Secrets
	}
	return s, nil
}

func account(scope, agent, key string) string { return scope + "/" + agent + "/" + key }

func (r indexRow) is(scope, agent, key string) bool {
	return r.Scope == scope && r.Agent == agent && r.Key == key
}

// Set keeps the value and gives its index row. The first of harnesses that knows key as a login key gives the token account.
func (s *Store) Set(ctx context.Context, scope, agent, key, value string, harnesses []string) (wire.AgentSecretKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.vault.Set(ctx, account(scope, agent, key), value); err != nil {
		return wire.AgentSecretKey{}, fmt.Errorf("The secret store did not keep %s.", key)
	}
	row := indexRow{
		AgentSecretKey: wire.AgentSecretKey{Scope: scope, Agent: agent, Key: key, SetAt: s.clock().UTC().Truncate(time.Second)},
		Account:        accountOf(key, value, harnesses),
	}
	s.keys = slices.DeleteFunc(s.keys, func(k indexRow) bool { return k.is(scope, agent, key) })
	s.keys = append(s.keys, row)
	return row.AgentSecretKey, s.saveLocked()
}

// Backfill gives a token account to each row of an older index that has none. It reads the value from the vault
// once, and only for a key that harnesses knows. A vault error skips the row. It gives the count of new accounts.
func (s *Store) Backfill(ctx context.Context, harnesses func(scope, agent, key string) []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for i, k := range s.keys {
		if k.Account != nil {
			continue
		}
		hs := harnesses(k.Scope, k.Agent, k.Key)
		if len(hs) == 0 {
			continue
		}
		v, err := s.vault.Get(ctx, account(k.Scope, k.Agent, k.Key))
		if err != nil {
			continue
		}
		if a := accountOf(k.Key, v, hs); a != nil {
			s.keys[i].Account = a
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	return n, s.saveLocked()
}

// Delete removes the value. ok is false when the index had no such key.
func (s *Store) Delete(ctx context.Context, scope, agent, key string) (ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.keys)
	s.keys = slices.DeleteFunc(s.keys, func(k indexRow) bool { return k.is(scope, agent, key) })
	s.vault.Delete(ctx, account(scope, agent, key))
	if len(s.keys) == n {
		return false, nil
	}
	return true, s.saveLocked()
}

// DropAgent removes each value of scope and agent, and gives the removed rows.
func (s *Store) DropAgent(ctx context.Context, scope, agent string) ([]wire.AgentSecretKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var gone []wire.AgentSecretKey
	s.keys = slices.DeleteFunc(s.keys, func(k indexRow) bool {
		if k.Scope == scope && k.Agent == agent {
			gone = append(gone, k.AgentSecretKey)
			return true
		}
		return false
	})
	for _, k := range gone {
		s.vault.Delete(ctx, account(k.Scope, k.Agent, k.Key))
	}
	if len(gone) == 0 {
		return nil, nil
	}
	return gone, s.saveLocked()
}

// List gives the index with no token accounts, sorted by scope, agent and key.
func (s *Store) List() []wire.AgentSecretKey {
	s.mu.Lock()
	out := make([]wire.AgentSecretKey, 0, len(s.keys))
	for _, k := range s.keys {
		out = append(out, k.AgentSecretKey)
	}
	s.mu.Unlock()
	sortKeys(out, func(k wire.AgentSecretKey) wire.AgentSecretKey { return k })
	return out
}

// Accounts gives the secrets that hold a login token, sorted by scope, agent and key.
func (s *Store) Accounts() []SecretAccount {
	s.mu.Lock()
	var out []SecretAccount
	for _, k := range s.keys {
		if k.Account != nil {
			out = append(out, SecretAccount{Key: k.AgentSecretKey, ID: k.Account.ID, Harness: k.Account.Harness, Login: k.Account.Login})
		}
	}
	s.mu.Unlock()
	sortKeys(out, func(a SecretAccount) wire.AgentSecretKey { return a.Key })
	return out
}

func sortKeys[T any](rows []T, key func(T) wire.AgentSecretKey) {
	slices.SortFunc(rows, func(a, b T) int {
		ka, kb := key(a), key(b)
		return strings.Compare(account(ka.Scope, ka.Agent, ka.Key), account(kb.Scope, kb.Agent, kb.Key))
	})
}

// Value gives the value of one secret. ok is false when the index or the vault has none.
func (s *Store) Value(ctx context.Context, scope, agent, key string) (value string, ok bool) {
	s.mu.Lock()
	known := slices.ContainsFunc(s.keys, func(k indexRow) bool { return k.is(scope, agent, key) })
	s.mu.Unlock()
	if !known {
		return "", false
	}
	v, err := s.vault.Get(ctx, account(scope, agent, key))
	return v, err == nil
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(indexFile{Secrets: s.keys}, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFile(s.path, data, 0o600)
}
