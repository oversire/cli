package agentaccount

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent/agentsecret"
)

const (
	srValue = "sk-ant-oat01-THE-SECRET-TOKEN-VALUE"
	srID    = "claude-5e5e5e5e5e5e5e5e5e5e"
)

type srSecrets struct {
	mu       sync.Mutex
	accounts []agentsecret.SecretAccount
	values   map[string]string
}

func (f *srSecrets) Accounts() []agentsecret.SecretAccount {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agentsecret.SecretAccount(nil), f.accounts...)
}

func (f *srSecrets) Value(_ context.Context, scope, agent, key string) (string, bool) {
	v, ok := f.values[scope+"/"+agent+"/"+key]
	return v, ok
}

type srProbe struct {
	harness agentwire.Harness
	query   agentwire.ModelQuery
}

type srProber struct {
	mu    sync.Mutex
	calls []srProbe
	acc   agentwire.Account
	err   error
}

func (f *srProber) Account(_ context.Context, h agentwire.Harness, q agentwire.ModelQuery) (agentwire.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, srProbe{h, q})
	return f.acc, f.err
}

func (f *srProber) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type srBins map[string]string

func (b srBins) Binary(_ context.Context, harness string) (string, bool) {
	p, ok := b[harness]
	return p, ok
}

type srHome struct{ self bool }

func (h srHome) HomeEndpoint() (string, string, bool) { return "http://mini:7690", "t", h.self }

// srLedger records SetSecrets.
type srLedger struct {
	set chan []agent.AgentAccount
}

func (l *srLedger) SetSecrets(_ context.Context, rows []agent.AgentAccount) { l.set <- rows }
func (l *srLedger) Page() agent.AgentAccountsPage {
	return agent.AgentAccountsPage{Levels: agent.DefaultAgentLimitLevels, Home: self}
}

type srFixture struct {
	*SecretReader
	secrets *srSecrets
	prober  *srProber
	probe   string
	log     *strings.Builder
	now     time.Time
}

func oauthSecret(name string) agentsecret.SecretAccount {
	return agentsecret.SecretAccount{
		Key: agent.AgentSecretKey{Scope: agent.AgentSecretShared, Agent: name, Key: "CLAUDE_CODE_OAUTH_TOKEN", SetAt: t0},
		ID:  srID, Harness: "claude", Login: agent.AgentLoginToken,
	}
}

func newSecretReader(t *testing.T, bins srBins, accounts ...agentsecret.SecretAccount) *srFixture {
	t.Helper()
	values := map[string]string{}
	for _, a := range accounts {
		values[a.Key.Scope+"/"+a.Key.Agent+"/"+a.Key.Key] = srValue
	}
	f := &srFixture{
		secrets: &srSecrets{accounts: accounts, values: values},
		prober: &srProber{acc: agentwire.Account{
			ID: "claude-vendor00000000000000", Harness: agentwire.Claude, Login: agentwire.LoginToken, Plan: "max", ReadAt: t0,
			Limits: &agentwire.Limits{Windows: []agentwire.LimitWindow{{Key: "five_hour", Minutes: 300, UsedPercent: 40}}},
		}},
		probe: filepath.Join(t.TempDir(), "agent-accounts", "probe"),
		log:   &strings.Builder{},
		now:   t0,
	}
	f.SecretReader = NewSecretReader(f.secrets, f.prober, bins, func() string { return self }, f.probe, func() time.Time { return f.now })
	f.Log = slog.New(slog.NewTextHandler(f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return f
}

// noSecretValue checks that the rows and the log hold no part of the value.
func (f *srFixture) noSecretValue(t *testing.T) {
	t.Helper()
	rows, _ := json.Marshal(f.Rows())
	for _, s := range []string{string(rows), f.log.String()} {
		if strings.Contains(s, srValue) || strings.Contains(s, "THE-SECRET") {
			t.Fatalf("the value leaked: %s", s)
		}
	}
}

func visorClaude() srBins { return srBins{"claude": "/data/visor/bin/claude"} }

func TestSecretReaderProbesWithTheToken(t *testing.T) {
	f := newSecretReader(t, visorClaude(), oauthSecret("reviewer"), oauthSecret("writer"))
	if !f.Tick(context.Background()) {
		t.Fatal("the first tick changed no row")
	}
	if f.prober.count() != 1 {
		t.Fatalf("probes = %d, want one for the two secrets of one token", f.prober.count())
	}
	c := f.prober.calls[0]
	if c.harness != agentwire.Claude || c.query.Binary != "/data/visor/bin/claude" || c.query.Home != f.probe ||
		len(c.query.Env) != 1 || c.query.Env["CLAUDE_CODE_OAUTH_TOKEN"] != srValue {
		t.Fatalf("probe = %+v", c)
	}
	if fi, err := os.Stat(f.probe); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("probe folder = %v, %v", fi, err)
	}
	rows := f.Rows()
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	want := []agent.AgentAccountOrigin{
		{Kind: agent.OriginSecret, Scope: agent.AgentSecretShared, Agent: "reviewer", Key: "CLAUDE_CODE_OAUTH_TOKEN"},
		{Kind: agent.OriginSecret, Scope: agent.AgentSecretShared, Agent: "writer", Key: "CLAUDE_CODE_OAUTH_TOKEN"},
	}
	if r.ID != srID || r.Login != agent.AgentLoginToken || r.Plan != "max" || r.Level != agent.AgentLevelOK ||
		r.Machines == nil || len(r.Machines) != 0 || r.Source != agent.AgentSourceProbe || r.Error != nil {
		t.Fatalf("row = %+v", r)
	}
	if got, _ := json.Marshal(r.Origins); string(got) != string(mustJSONOf(want)) {
		t.Fatalf("origins = %s", got)
	}
	f.noSecretValue(t)
}

func mustJSONOf(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func TestSecretReaderScrubsTheValueFromAnError(t *testing.T) {
	f := newSecretReader(t, visorClaude(), oauthSecret("reviewer"))
	f.prober.err = errors.New("claude: the token " + srValue + " is not valid")
	f.Tick(context.Background())
	r := f.Rows()[0]
	if r.Error == nil || r.Error.Code != agent.AccountErrFailed || !strings.Contains(r.Error.Message, "$CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("error = %+v", r.Error)
	}
	f.noSecretValue(t)
}

func TestSecretReaderSkipsAPIKeys(t *testing.T) {
	key := agentsecret.SecretAccount{
		Key: agent.AgentSecretKey{Scope: agent.AgentSecretShared, Agent: agent.AllAgents, Key: "ANTHROPIC_API_KEY", SetAt: t0},
		ID:  srID, Harness: "claude", Login: agent.AgentLoginAPIKey,
	}
	f := newSecretReader(t, visorClaude(), key)
	f.Tick(context.Background())
	if f.prober.count() != 0 {
		t.Fatal("an API key was probed")
	}
	r := f.Rows()[0]
	if r.Level != agent.AgentLevelUnknown || r.Login != agent.AgentLoginAPIKey || r.Error == nil || r.Error.Code != agent.AccountErrUnavailable {
		t.Fatalf("row = %+v", r)
	}
}

func TestSecretReaderNeedsTheHarnessOnHome(t *testing.T) {
	f := newSecretReader(t, srBins{}, oauthSecret("reviewer"))
	f.Tick(context.Background())
	if f.prober.count() != 0 {
		t.Fatal("a probe ran with no harness")
	}
	r := f.Rows()[0]
	if r.Error == nil || r.Error.Code != agent.AccountErrFailed || r.Error.Message != "Install claude on mini (home) to read this account." {
		t.Fatalf("error = %+v", r.Error)
	}
}

func TestSecretReaderCadenceAndRemove(t *testing.T) {
	f := newSecretReader(t, visorClaude(), oauthSecret("reviewer"))
	ctx := context.Background()
	f.Tick(ctx)
	f.now = t0.Add(5 * time.Minute)
	if f.Tick(ctx); f.prober.count() != 1 {
		t.Fatalf("probes after 5 min = %d", f.prober.count())
	}
	f.now = t0.Add(PollEvery)
	if f.Tick(ctx); f.prober.count() != 2 {
		t.Fatalf("probes after 10 min = %d", f.prober.count())
	}
	f.ReadNow(ctx)
	if f.prober.count() != 3 {
		t.Fatalf("probes after ReadNow = %d", f.prober.count())
	}
	f.secrets.mu.Lock()
	f.secrets.accounts = nil
	f.secrets.mu.Unlock()
	if !f.Tick(ctx) || len(f.Rows()) != 0 {
		t.Fatalf("rows after remove = %+v", f.Rows())
	}
}

func TestSecretReaderOnlyOnHome(t *testing.T) {
	for _, home := range []bool{false, true} {
		f := newSecretReader(t, visorClaude(), oauthSecret("reviewer"))
		led := &srLedger{set: make(chan []agent.AgentAccount, 4)}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- f.Run(ctx, srHome{self: home}, led) }()
		if home {
			if rows := <-led.set; len(rows) != 1 || rows[0].ID != srID {
				t.Fatalf("SetSecrets = %+v", rows)
			}
		} else {
			f.Kick()
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{false: 0, true: 1}[home]; f.prober.count() != want {
			t.Fatalf("home=%v: probes = %d, want %d", home, f.prober.count(), want)
		}
	}
}

func TestSecretAndSessionJoin(t *testing.T) {
	f := newSecretReader(t, visorClaude(), oauthSecret("reviewer"))
	f.Tick(context.Background())
	tl := newTestLedger(t)
	tl.SetSecrets(context.Background(), f.Rows())
	// The book of mbp reports the session row of the same token, with the secret origin of the last page.
	session := agent.AgentAccount{
		ID: srID, Harness: "claude", Login: agent.AgentLoginToken,
		Origins:  []agent.AgentAccountOrigin{{Kind: agent.OriginSecret, Scope: agent.AgentSecretShared, Agent: "reviewer", Key: "CLAUDE_CODE_OAUTH_TOKEN"}},
		Machines: []string{"mbp"},
		Limits:   &agent.AgentLimits{Windows: []agent.AgentLimitWindow{fiveHour(55, nil)}},
		ReadAt:   t0.Add(time.Minute), Source: agent.AgentSourceSession,
	}
	page := tl.merge("mbp", session)
	if len(page.Accounts) != 1 {
		t.Fatalf("accounts = %+v", page.Accounts)
	}
	a := page.Accounts[0]
	if a.ID != srID || len(a.Origins) != 1 || a.Origins[0].Kind != agent.OriginSecret || len(a.Machines) != 1 || a.Machines[0] != "mbp" ||
		a.Limits == nil || a.Limits.Windows[0].UsedPercent != 55 {
		t.Fatalf("account = %+v", a)
	}
	docs, err := tl.db.Docs(ledgerKind).All(context.Background())
	if err != nil || len(docs) == 0 || !strings.Contains(string(docs[0].Body), srID) {
		t.Fatalf("the ledger has no account: %v", err)
	}
	for _, d := range docs {
		if strings.Contains(string(d.Body), srValue) {
			t.Fatalf("%s holds the value", d.ID)
		}
	}
}

type srDefs map[string]agent.AgentAccountDef

func (d srDefs) Account(id string) (agent.AgentAccountDef, bool, error) {
	a, ok := d[id]
	return a, ok, nil
}

func TestSecretReaderAccountScope(t *testing.T) {
	sec := oauthSecret("claude:btd")
	sec.Key.Scope = agent.AgentSecretAccount
	f := newSecretReader(t, visorClaude(), sec)
	f.WithDefs(srDefs{"claude:btd": zaiDef()})
	f.Tick(context.Background())
	if f.prober.count() != 1 {
		t.Fatalf("probes = %d", f.prober.count())
	}
	env := f.prober.calls[0].query.Env
	if len(env) != 3 || env["CLAUDE_CODE_OAUTH_TOKEN"] != srValue || env["ANTHROPIC_BASE_URL"] != "https://proxy.example.com/api" ||
		env["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "m-1" {
		t.Fatalf("env keys = %d", len(env))
	}
	if rows := f.Rows(); len(rows) != 1 || rows[0].Error != nil || rows[0].ID != srID {
		t.Fatalf("rows = %+v", rows)
	}
	f.noSecretValue(t)

	// A secret of another scope keeps the token only.
	g := newSecretReader(t, visorClaude(), oauthSecret("reviewer"))
	g.WithDefs(srDefs{"claude:btd": zaiDef()})
	g.Tick(context.Background())
	if env := g.prober.calls[0].query.Env; len(env) != 1 {
		t.Fatalf("env keys = %d", len(env))
	}
}
