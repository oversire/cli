package agentaccount

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/oversire/cli/internal/agent"

	agentwire "github.com/trebi-ai/agent-wire"
)

// openCodeZAIProviders are the OpenCode provider ids of the z.ai Coding Plan, in the order of the read.
var openCodeZAIProviders = []string{"zai-coding-plan", "zhipuai-coding-plan"} //nolint:gochecknoglobals // a fixed list

// OpenCodeAuthFile gives the auth.json of OpenCode for the user: $XDG_DATA_HOME/opencode, else ~/.local/share/opencode.
func OpenCodeAuthFile() string {
	dir := os.Getenv("XDG_DATA_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dir, "opencode", "auth.json")
}

// ZAILogins adds the z.ai quota to the user's OpenCode login. OpenCode keeps the key of a z.ai Coding Plan
// in its auth.json, and agent-wire reads no OpenCode limits.
type ZAILogins struct {
	inner    Logins
	quotas   KeyQuotas
	authFile string

	mu   sync.Mutex
	last map[string]agentwire.Account // the last quota of each login, by Login.key
}

func NewZAILogins(l Logins, q KeyQuotas, authFile string) *ZAILogins {
	return &ZAILogins{inner: l, quotas: q, authFile: authFile, last: map[string]agentwire.Account{}}
}

var _ Logins = (*ZAILogins)(nil)

func (z *ZAILogins) Logins(ctx context.Context) ([]Login, error) { return z.inner.Logins(ctx) }

func (z *ZAILogins) Binary(ctx context.Context, harness string) (string, bool) {
	return z.inner.Binary(ctx, harness)
}

// Read reads the login, then the z.ai quota of the user's OpenCode login. The quota replaces an answer with no numbers.
func (z *ZAILogins) Read(ctx context.Context, lg Login) (agentwire.Account, error) {
	a, err := z.inner.Read(ctx, lg)
	if !z.reads(lg) {
		return a, err
	}
	provider, key, ok := z.authKey()
	if !ok {
		return a, err
	}
	q, ok, qerr := z.quotas.Quota(ctx, provider, "", key)
	switch {
	case !ok:
		return a, err
	case qerr != nil:
		return a, qerr
	}
	z.mu.Lock()
	z.last[lg.key()] = q
	z.mu.Unlock()
	return withQuota(a, q), nil
}

// Cached gives the cached account with the last quota, so that a cached read keeps the numbers.
func (z *ZAILogins) Cached(ctx context.Context, lg Login) (agentwire.Account, bool) {
	a, ok := z.inner.Cached(ctx, lg)
	if !ok {
		return a, false
	}
	z.mu.Lock()
	q, has := z.last[lg.key()]
	z.mu.Unlock()
	if has {
		a = withQuota(a, q)
	}
	return a, true
}

func (z *ZAILogins) reads(lg Login) bool {
	return z.quotas != nil && z.authFile != "" && lg.base() == string(agentwire.OpenCode) && lg.Home == agent.OriginHomeUser
}

// authKey gives the first z.ai Coding Plan key of auth.json.
func (z *ZAILogins) authKey() (provider, key string, ok bool) {
	b, err := os.ReadFile(z.authFile)
	if err != nil {
		return "", "", false
	}
	var auth map[string]struct {
		Type string `json:"type"`
		Key  string `json:"key"`
	}
	if json.Unmarshal(b, &auth) != nil {
		return "", "", false
	}
	for _, p := range openCodeZAIProviders {
		if e := auth[p]; e.Type == "api" && e.Key != "" {
			return p, e.Key, true
		}
	}
	return "", "", false
}

func withQuota(a, q agentwire.Account) agentwire.Account {
	a.Plan, a.Limits, a.ReadAt = q.Plan, q.Limits, q.ReadAt
	return a
}
