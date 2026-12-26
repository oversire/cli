package agentaccount

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent/agentsecret"
)

// fakeQuotas answers for the provider zai only.
type fakeQuotas struct {
	keys []string
	acc  agentwire.Account
	err  error
}

func (f *fakeQuotas) Quota(_ context.Context, provider, _, key string) (agentwire.Account, bool, error) {
	if !strings.HasPrefix(provider, "zai") {
		return agentwire.Account{}, false, nil
	}
	f.keys = append(f.keys, key)
	return f.acc, true, f.err
}

var zaiReset = time.UnixMilli(1797827027657).UTC()

func zaiQuota() *fakeQuotas {
	return &fakeQuotas{acc: agentwire.Account{Login: agentwire.LoginAPIKey, Plan: "GLM Coding Max", ReadAt: t0,
		Limits: &agentwire.Limits{Plan: "GLM Coding Max", Windows: []agentwire.LimitWindow{{Key: "five_hour", Minutes: 300, UsedPercent: 30, ResetsAt: zaiReset}}}}}
}

func zaiKeyDef() agent.AgentAccountDef {
	return agent.AgentAccountDef{ID: "claude:btd", Harness: "claude", Provider: agent.ProviderZAI, Login: agent.AccountLoginAPIKey,
		SecretKey: "ANTHROPIC_AUTH_TOKEN", BaseURL: "https://api.z.ai/api/anthropic"}
}

func TestCheckZAIReadsTheQuota(t *testing.T) {
	f, sr := checkFixture(t, zaiKeyDef())
	sr.secrets.values = map[string]string{"account/claude:btd/ANTHROPIC_AUTH_TOKEN": checkToken}
	q := zaiQuota()
	sr.WithQuotas(q)
	res, err := f.defs.Check(context.Background(), "claude:btd", "")
	if err != nil {
		t.Fatal(err)
	}
	if sr.prober.count() != 0 || len(q.keys) != 1 || q.keys[0] != checkToken {
		t.Fatalf("probes = %d, keys = %d", sr.prober.count(), len(q.keys))
	}
	o := res.Observed
	if !res.OK || o == nil || o.Error != nil || o.Plan != "GLM Coding Max" || o.Login != agent.AgentLoginAPIKey || o.ID == "" ||
		o.Limits == nil || len(o.Limits.Windows) != 1 || o.Limits.Windows[0].UsedPercent != 30 {
		t.Fatalf("res = %+v", res)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), checkToken) {
		t.Fatalf("the value leaked: %s", b)
	}

	q.err = errors.New("z.ai refused the key (HTTP 401).")
	res, _ = f.defs.Check(context.Background(), "claude:btd", "")
	if res.OK || res.Error == nil || res.Error.Code != agent.AccountErrFailed || !strings.Contains(res.Error.Message, "HTTP 401") {
		t.Fatalf("res = %+v", res)
	}
}

func TestSecretReaderReadsTheZAIQuota(t *testing.T) {
	sec := agentsecret.SecretAccount{
		Key: agent.AgentSecretKey{Scope: agent.AgentSecretAccount, Agent: "claude:btd", Key: "ANTHROPIC_AUTH_TOKEN", SetAt: t0},
		ID:  srID, Harness: "claude", Login: agent.AgentLoginAPIKey,
	}
	f := newSecretReader(t, visorClaude(), sec)
	q := zaiQuota()
	f.WithDefs(srDefs{"claude:btd": zaiKeyDef()}).WithQuotas(q)
	f.Tick(context.Background())
	rows := f.Rows()
	if f.prober.count() != 0 || len(q.keys) != 1 || q.keys[0] != srValue || len(rows) != 1 {
		t.Fatalf("probes = %d, keys = %d, rows = %d", f.prober.count(), len(q.keys), len(rows))
	}
	r := rows[0]
	if r.ID != srID || r.Error != nil || r.Plan != "GLM Coding Max" || r.Login != agent.AgentLoginAPIKey || r.Limits == nil || r.Level != agent.AgentLevelOK {
		t.Fatalf("row = %+v", r)
	}

	// A failed read keeps the last numbers and holds no value.
	q.err = errors.New("bad " + srValue)
	f.ReadNow(context.Background())
	r = f.Rows()[0]
	if r.Error == nil || r.Error.Code != agent.AccountErrFailed || r.Limits == nil {
		t.Fatalf("row = %+v", r)
	}
	f.noSecretValue(t)

	// Another provider gets no numbers.
	g := newSecretReader(t, visorClaude(), sec)
	def := zaiKeyDef()
	def.Provider, def.BaseURL = agent.ProviderAnthropic, ""
	g.WithDefs(srDefs{"claude:btd": def}).WithQuotas(zaiQuota())
	g.Tick(context.Background())
	if r := g.Rows()[0]; r.Error == nil || r.Error.Code != agent.AccountErrUnavailable || g.prober.count() != 0 {
		t.Fatalf("row = %+v", r)
	}
}

func zaiRow(id string, at time.Time, used float64, reset time.Time, origin agent.AgentAccountOrigin) agent.AgentAccount {
	r := reset
	return agent.AgentAccount{ID: id, Harness: "claude", Login: agent.AgentLoginAPIKey, Plan: "GLM Coding Max", Origins: []agent.AgentAccountOrigin{origin},
		Machines: []string{}, ReadAt: at, Source: agent.AgentSourceProbe,
		Limits: &agent.AgentLimits{Windows: []agent.AgentLimitWindow{{Key: "five_hour", Minutes: 300, UsedPercent: used, ResetsAt: &r}}}}
}

func TestLedgerFoldsOneZAIAccount(t *testing.T) {
	tl := newTestLedger(t)
	secret := agent.AgentAccountOrigin{Kind: agent.OriginSecret, Scope: agent.AgentSecretAccount, Agent: "claude:zai", Key: "ANTHROPIC_AUTH_TOKEN"}
	login := agent.AgentAccountOrigin{Kind: agent.OriginLogin, Machine: "mbp", Home: agent.OriginHomeUser}
	tl.SetSecrets(context.Background(), []agent.AgentAccount{zaiRow("claude-zzz", t0, 30, zaiReset, secret)})
	open := zaiRow("opencode-aaa", t0.Add(time.Minute), 31, zaiReset, login)
	open.Harness, open.Machines = "opencode", []string{"mbp"}
	other := zaiRow("opencode-bbb", t0, 5, zaiReset.Add(time.Millisecond), login)
	other.Origins[0].Machine, other.Machines = "mini", []string{"mini"}
	tl.merge("mbp", open)
	p := tl.merge("mini", other)
	if len(p.Accounts) != 2 {
		t.Fatalf("accounts = %+v", p.Accounts)
	}
	i := slices.IndexFunc(p.Accounts, func(a agent.AgentAccount) bool { return a.ID == "claude-zzz" })
	if i < 0 {
		t.Fatalf("the secret row lost its id: %+v", p.Accounts)
	}
	a := p.Accounts[i]
	if len(a.Origins) != 2 || !slices.Equal(a.Machines, []string{"mbp"}) || a.Limits.Windows[0].UsedPercent != 31 || !a.ReadAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("account = %+v", a)
	}
}

type zaiInner struct {
	acc agentwire.Account
	err error
}

func (f zaiInner) Logins(context.Context) ([]Login, error) { return nil, nil }
func (f zaiInner) Cached(context.Context, Login) (agentwire.Account, bool) {
	return agentwire.Account{ID: "opencode-aaa", Harness: agentwire.OpenCode}, true
}
func (f zaiInner) Read(context.Context, Login) (agentwire.Account, error) { return f.acc, f.err }
func (f zaiInner) Binary(context.Context, string) (string, bool)          { return "", false }

func TestZAILoginsAddTheOpenCodeQuota(t *testing.T) {
	auth := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(auth, []byte(`{"anthropic":{"type":"oauth","access":"x"},"zai-coding-plan":{"type":"api","key":"zk.secret"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	q := zaiQuota()
	inner := zaiInner{acc: agentwire.Account{ID: "opencode-aaa", Harness: agentwire.OpenCode}, err: agentwire.ErrUnsupported}
	z := NewZAILogins(inner, q, auth)
	lg := Login{Harness: "opencode", Home: agent.OriginHomeUser, Ready: true}
	ctx := context.Background()

	if c, _ := z.Cached(ctx, lg); c.Limits != nil {
		t.Fatal("a cached read before the first quota has numbers")
	}
	a, err := z.Read(ctx, lg)
	if err != nil || a.ID != "opencode-aaa" || a.Plan != "GLM Coding Max" || a.Limits == nil || len(q.keys) != 1 || q.keys[0] != "zk.secret" {
		t.Fatalf("a = %+v, err = %v", a, err)
	}
	if c, _ := z.Cached(ctx, lg); c.Limits == nil || c.Plan != "GLM Coding Max" {
		t.Fatalf("cached = %+v", c)
	}

	// A quota error replaces the answer with no numbers.
	q.err = errors.New("z.ai answered HTTP 500.")
	if _, err := z.Read(ctx, lg); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("err = %v", err)
	}

	// Other logins and a file with no z.ai key keep the read.
	q.err = nil
	for _, other := range []Login{{Harness: "claude", Home: agent.OriginHomeUser}, {Harness: "opencode", Home: "opencode"}} {
		if _, err := z.Read(ctx, other); !errors.Is(err, agentwire.ErrUnsupported) {
			t.Fatalf("%+v: err = %v", other, err)
		}
	}
	_ = os.WriteFile(auth, []byte(`{"zai":{"type":"api","key":"pay-as-you-go"}}`), 0o600)
	if _, err := z.Read(ctx, lg); !errors.Is(err, agentwire.ErrUnsupported) || len(q.keys) != 2 {
		t.Fatalf("err = %v, keys = %d", err, len(q.keys))
	}
}

func TestOpenCodeAuthFile(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/x/data")
	if got := OpenCodeAuthFile(); got != filepath.Join("/x/data", "opencode", "auth.json") {
		t.Fatalf("got %s", got)
	}
}
