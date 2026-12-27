// Package agentsecret keeps the secret env values of the agents on the home daemon (OVERSIRE-401).
// A value goes to the Keychain on stdin, never in argv. It leaves home only for a daemon of the group, at a launch,
// and the runner keeps it in memory only. No log line, event or error holds a value.
package agentsecret

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/core/store"
)

// Service is the Keychain service of the values. The account is <scope>/<agent>/<KEY>.
const Service = "oversire.agent-env"

// tokenAccount is the agent account of a login token (OVERSIRE-851). It holds the id, never the value.
type tokenAccount struct {
	ID      string           `json:"id"`
	Harness string           `json:"harness"`
	Login   agent.AgentLogin `json:"login"`
}

// indexRow is one row of the index file. The account is not in the GET answer.
type indexRow struct {
	agent.AgentSecretKey
	Account *tokenAccount `json:"account,omitempty"`
}

type indexFile struct {
	Secrets []indexRow `json:"secrets"`
}

// SecretAccount is a secret that holds a login token, with the agent-wire id of the token.
type SecretAccount struct {
	Key     agent.AgentSecretKey
	ID      string
	Harness string
	Login   agent.AgentLogin
}

// accountOf gives the token account of the first harness that knows key as a login key.
func accountOf(key, value string, harnesses []string) *tokenAccount {
	env := map[string]string{key: value}
	for _, h := range harnesses {
		if a, ok := agentwire.TokenAccount(agentwire.Harness(h), env); ok {
			return &tokenAccount{ID: a.ID, Harness: h, Login: agent.AgentLogin(a.Login)}
		}
	}
	return nil
}

// The index is one document in core.db, with the id of the old file.
const secretsKind, indexID = "agent.secrets", "agent-secrets"

// MoveState copies <data>/agent-secrets.json into core.db, one time. It holds names, no value. A bad file is an
// error and is not copied, so the next start reads the repaired file.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	return db.CopyOnce(ctx, data, indexID+".json", func(tx *store.Tx, body []byte) error {
		var f indexFile
		if err := json.Unmarshal(body, &f); err != nil {
			return fmt.Errorf("agentsecret: read the index: %w", err)
		}
		return db.Docs(secretsKind).PutTx(tx, indexID, f)
	})
}

// Store is the values in the vault plus an index of the keys, their set times and their token accounts. GET reads the index only.
type Store struct {
	vault secret.Vault
	docs  *store.Docs
	clock func() time.Time

	mu   sync.Mutex
	keys []indexRow
}

// NewStore reads the index of db when there is one.
func NewStore(ctx context.Context, vault secret.Vault, db *store.DB, clock func() time.Time) (*Store, error) {
	if clock == nil {
		clock = time.Now
	}
	s := &Store{vault: vault, docs: db.Docs(secretsKind), clock: clock, keys: []indexRow{}}
	var f indexFile
	if _, err := s.docs.Get(ctx, indexID, &f); err != nil {
		return nil, fmt.Errorf("agentsecret: read the index: %w", err)
	}
	if f.Secrets != nil {
		s.keys = f.Secrets
	}
	return s, nil
}

func account(scope, name, key string) string { return scope + "/" + name + "/" + key }

func (r indexRow) is(scope, name, key string) bool {
	return r.Scope == scope && r.Agent == name && r.Key == key
}

// Set keeps the value and gives its index row. The first of harnesses that knows key as a login key gives the token account.
func (s *Store) Set(ctx context.Context, scope, name, key, value string, harnesses []string) (agent.AgentSecretKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.vault.Set(ctx, account(scope, name, key), value); err != nil {
		return agent.AgentSecretKey{}, fmt.Errorf("The secret store did not keep %s.", key) //nolint:staticcheck // a person reads the text
	}
	row := indexRow{
		AgentSecretKey: agent.AgentSecretKey{Scope: scope, Agent: name, Key: key, SetAt: s.clock().UTC().Truncate(time.Second)},
		Account:        accountOf(key, value, harnesses),
	}
	s.keys = slices.DeleteFunc(s.keys, func(k indexRow) bool { return k.is(scope, name, key) })
	s.keys = append(s.keys, row)
	return row.AgentSecretKey, s.saveLocked(ctx)
}

// Backfill gives a token account to each row of an older index that has none. It reads the value from the vault
// once, and only for a key that harnesses knows. A vault error skips the row. It gives the count of new accounts.
func (s *Store) Backfill(ctx context.Context, harnesses func(scope, name, key string) []string) (int, error) {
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
	return n, s.saveLocked(ctx)
}

// Delete removes the value. ok is false when the index had no such key.
func (s *Store) Delete(ctx context.Context, scope, name, key string) (ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.keys)
	s.keys = slices.DeleteFunc(s.keys, func(k indexRow) bool { return k.is(scope, name, key) })
	s.vault.Delete(ctx, account(scope, name, key))
	if len(s.keys) == n {
		return false, nil
	}
	return true, s.saveLocked(ctx)
}

// DropAgent removes each value of scope and agent, and gives the removed rows.
func (s *Store) DropAgent(ctx context.Context, scope, name string) ([]agent.AgentSecretKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var gone []agent.AgentSecretKey
	s.keys = slices.DeleteFunc(s.keys, func(k indexRow) bool {
		if k.Scope == scope && k.Agent == name {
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
	return gone, s.saveLocked(ctx)
}

// List gives the index with no token accounts, sorted by scope, agent and key.
func (s *Store) List() []agent.AgentSecretKey {
	s.mu.Lock()
	out := make([]agent.AgentSecretKey, 0, len(s.keys))
	for _, k := range s.keys {
		out = append(out, k.AgentSecretKey)
	}
	s.mu.Unlock()
	sortKeys(out, func(k agent.AgentSecretKey) agent.AgentSecretKey { return k })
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
	sortKeys(out, func(a SecretAccount) agent.AgentSecretKey { return a.Key })
	return out
}

func sortKeys[T any](rows []T, key func(T) agent.AgentSecretKey) {
	slices.SortFunc(rows, func(a, b T) int {
		ka, kb := key(a), key(b)
		return strings.Compare(account(ka.Scope, ka.Agent, ka.Key), account(kb.Scope, kb.Agent, kb.Key))
	})
}

// Value gives the value of one secret. ok is false when the index or the vault has none.
func (s *Store) Value(ctx context.Context, scope, name, key string) (value string, ok bool) {
	s.mu.Lock()
	known := slices.ContainsFunc(s.keys, func(k indexRow) bool { return k.is(scope, name, key) })
	s.mu.Unlock()
	if !known {
		return "", false
	}
	v, err := s.vault.Get(ctx, account(scope, name, key))
	return v, err == nil
}

func (s *Store) saveLocked(ctx context.Context) error {
	// The save ends also when the caller stops the wait: the vault has the change.
	return s.docs.Put(context.WithoutCancel(ctx), indexID, indexFile{Secrets: s.keys})
}
