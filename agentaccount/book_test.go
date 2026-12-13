package agentaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/wire"
)

const (
	claudeID = "claude-0a1b2c3d4e5f60718293"
	codexID  = "codex-0a1b2c3d4e5f60718293"
	tokenID  = "claude-ffeeddccbbaa99887766"
)

// fakeLogins is a Logins with fixed logins, accounts and errors.
type fakeLogins struct {
	mu     sync.Mutex
	list   []Login
	cached map[string]agentwire.Account // by Login.key
	reads  map[string]agentwire.Account
	errs   map[string]error
	calls  []string
}

func (f *fakeLogins) Logins(context.Context) ([]Login, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Login(nil), f.list...), nil
}

func (f *fakeLogins) Cached(_ context.Context, l Login) (agentwire.Account, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.cached[l.key()]
	return a, ok
}

func (f *fakeLogins) Read(_ context.Context, l Login) (agentwire.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, l.key())
	if err := f.errs[l.key()]; err != nil {
		return agentwire.Account{}, err
	}
	return f.reads[l.key()], nil
}

func (f *fakeLogins) Binary(context.Context, string) (string, bool) { return "", false }

func (f *fakeLogins) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

type fakeSessions []wire.DaemonSession

func (f fakeSessions) All() []wire.DaemonSession { return f }

type testBook struct {
	*Book
	logins *fakeLogins
	now    time.Time
}

func newTestBook(t *testing.T, logins *fakeLogins, s Sessions) *testBook {
	t.Helper()
	tb := &testBook{logins: logins, now: t0}
	tb.Book = NewBook(BookOptions{
		Machine: "mbp", Logins: logins, Sessions: s,
		Clock:   func() time.Time { return tb.now },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Environ: func() []string { return []string{"ANTHROPIC_API_KEY=sk-ant-secret-value-1234", "HOME=/Users/someone"} },
	})
	return tb
}

func claudeLogin() Login { return Login{Harness: "claude", Home: wire.OriginHomeUser, Ready: true} }

func account(id string, used float64, resetsAt time.Time) agentwire.Account {
	return agentwire.Account{
		ID: id, Harness: agentwire.Claude, Login: agentwire.LoginSubscription, Plan: "max", ReadAt: t0,
		Limits: &agentwire.Limits{Windows: []agentwire.LimitWindow{{Key: "five_hour", Minutes: 300, UsedPercent: used, ResetsAt: resetsAt}}},
	}
}

func oneClaude(a agentwire.Account) *fakeLogins {
	return &fakeLogins{list: []Login{claudeLogin()}, reads: map[string]agentwire.Account{claudeLogin().key(): a}}
}

func (tb *testBook) row(t *testing.T, id string) wire.AgentAccount {
	t.Helper()
	for _, a := range tb.Report().Accounts {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("no row %s in %+v", id, tb.Report().Accounts)
	return wire.AgentAccount{}
}

func TestBookReadsOnlyReadyLogins(t *testing.T) {
	f := &fakeLogins{
		list: []Login{
			claudeLogin(),
			{Harness: "codex", Home: wire.OriginHomeUser},
			{Harness: "gemini", Home: wire.OriginHomeUser},
		},
		reads: map[string]agentwire.Account{claudeLogin().key(): account(claudeID, 10, time.Time{})},
	}
	tb := newTestBook(t, f, nil)
	if n := tb.Tick(context.Background()); n != 1 {
		t.Fatalf("reads %d", n)
	}
	if c := f.takeCalls(); len(c) != 1 || c[0] != "claude/user" {
		t.Fatalf("calls %v", c)
	}
	if got := tb.Report().Accounts; len(got) != 1 || got[0].ID != claudeID || got[0].Source != wire.AgentSourceProbe {
		t.Fatalf("report %+v", got)
	}
}

func TestBookStartUsesTheCache(t *testing.T) {
	f := oneClaude(account(claudeID, 10, time.Time{}))
	f.cached = map[string]agentwire.Account{claudeLogin().key(): account(claudeID, 20, time.Time{})}
	tb := newTestBook(t, f, nil)
	tb.Start(context.Background())
	if c := f.takeCalls(); len(c) != 0 {
		t.Fatalf("calls %v", c)
	}
	r := tb.row(t, claudeID)
	if r.Limits.Windows[0].UsedPercent != 20 || r.Origins[0] != (wire.AgentAccountOrigin{Kind: wire.OriginLogin, Machine: "mbp", Home: "user"}) {
		t.Fatalf("row %+v", r)
	}
}

func TestBookPollsEvery10Minutes(t *testing.T) {
	tb := newTestBook(t, oneClaude(account(claudeID, 10, time.Time{})), nil)
	if n := tb.Tick(context.Background()); n != 1 {
		t.Fatalf("first tick %d", n)
	}
	tb.now = t0.Add(9 * time.Minute)
	if n := tb.Tick(context.Background()); n != 0 {
		t.Fatalf("+9 min %d", n)
	}
	tb.now = t0.Add(10 * time.Minute)
	if n := tb.Tick(context.Background()); n != 1 {
		t.Fatalf("+10 min %d", n)
	}
}

func TestBookPollsEvery2MinutesAtWarn(t *testing.T) {
	tb := newTestBook(t, oneClaude(account(claudeID, 10, time.Time{})), nil)
	tb.Tick(context.Background())
	tb.UsePage(wire.AgentAccountsPage{Accounts: []wire.AgentAccount{{ID: claudeID, Level: wire.AgentLevelWarn}}, Levels: wire.DefaultAgentLimitLevels})
	tb.now = t0.Add(time.Minute)
	if n := tb.Tick(context.Background()); n != 0 {
		t.Fatalf("+1 min %d", n)
	}
	tb.now = t0.Add(2 * time.Minute)
	if n := tb.Tick(context.Background()); n != 1 {
		t.Fatalf("+2 min %d", n)
	}
}

func TestBookReadsAfterAReset(t *testing.T) {
	reset := t0.Add(30 * time.Second)
	tb := newTestBook(t, oneClaude(account(claudeID, 95, reset)), nil)
	tb.Tick(context.Background())
	if l := tb.row(t, claudeID).Level; l != wire.AgentLevelHigh {
		t.Fatalf("level %s", l)
	}
	// The cadence at High is 2 min. The reset read comes first, 1 min after the reset.
	tb.now = reset.Add(30 * time.Second)
	if n := tb.Tick(context.Background()); n != 0 {
		t.Fatalf("before reset+1 min %d", n)
	}
	tb.now = reset.Add(time.Minute)
	if n := tb.Tick(context.Background()); n != 1 {
		t.Fatalf("at reset+1 min %d", n)
	}
	tb.now = reset.Add(70 * time.Second)
	if n := tb.Tick(context.Background()); n != 0 {
		t.Fatalf("a second reset read %d", n)
	}
}

func TestBookHarnessChangedReadsTheCache(t *testing.T) {
	f := oneClaude(account(claudeID, 10, time.Time{}))
	tb := newTestBook(t, f, nil)
	tb.Tick(context.Background())
	f.takeCalls()
	drain(tb.Book)
	f.cached = map[string]agentwire.Account{claudeLogin().key(): account(claudeID, 40, time.Time{})}
	tb.HarnessChanged(context.Background(), "claude")
	if c := f.takeCalls(); len(c) != 0 {
		t.Fatalf("calls %v", c)
	}
	if u := tb.row(t, claudeID).Limits.Windows[0].UsedPercent; u != 40 {
		t.Fatalf("used %v", u)
	}
	select {
	case <-tb.Changed():
	default:
		t.Fatal("no signal")
	}
}

func drain(b *Book) {
	select {
	case <-b.Changed():
	default:
	}
}

func TestBookUserLoginOfASeparateHarness(t *testing.T) {
	sep := Login{Harness: "codex", Home: "codex", Ready: true}
	user := Login{Harness: "codex", Home: wire.OriginHomeUser, Ready: true}
	f := &fakeLogins{list: []Login{sep}, reads: map[string]agentwire.Account{
		sep.key():  {ID: codexID, Harness: agentwire.Codex},
		user.key(): {ID: "codex-11111111111111111111", Harness: agentwire.Codex},
	}}
	live := fakeSessions{{ID: "orca:1", Runtime: wire.RuntimeOrca, Harness: "codex", State: wire.PhaseWorking}}
	tb := newTestBook(t, f, live)
	if n := tb.Tick(context.Background()); n != 2 {
		t.Fatalf("reads %d", n)
	}
	if id, ok := tb.LoginAccount("codex", wire.OriginHomeUser); !ok || id != "codex-11111111111111111111" {
		t.Fatalf("user login %q %v", id, ok)
	}

	done := fakeSessions{{ID: "orca:1", Runtime: wire.RuntimeOrca, Harness: "codex", State: wire.PhaseDone}}
	tb2 := newTestBook(t, &fakeLogins{list: []Login{sep}, reads: f.reads}, done)
	if n := tb2.Tick(context.Background()); n != 1 {
		t.Fatalf("reads with no live session %d", n)
	}
	if _, ok := tb2.LoginAccount("codex", wire.OriginHomeUser); ok {
		t.Fatal("a user login with no live session")
	}
}

func TestBookMapsReadErrors(t *testing.T) {
	cases := []struct {
		err  error
		code string
	}{
		{fmt.Errorf("%w: gemini reads no account", agentwire.ErrUnsupported), wire.AccountErrUnsupported},
		{agentwire.ErrLimitsUnavailable, wire.AccountErrUnavailable},
		{errors.New("claude: token sk-ant-api03-abcdefghijkl for a@b.com failed\nstack"), wire.AccountErrFailed},
	}
	for _, c := range cases {
		f := oneClaude(account(claudeID, 50, time.Time{}))
		tb := newTestBook(t, f, nil)
		tb.Tick(context.Background())
		f.errs = map[string]error{claudeLogin().key(): c.err}
		tb.now = t0.Add(PollEvery)
		tb.Tick(context.Background())
		r := tb.row(t, claudeID)
		if r.Error == nil || r.Error.Code != c.code {
			t.Fatalf("%v: row %+v", c.err, r)
		}
		if c.code != wire.AccountErrFailed {
			continue
		}
		if r.Limits == nil || r.Limits.Windows[0].UsedPercent != 50 {
			t.Fatalf("the old limits went: %+v", r.Limits)
		}
		if m := r.Error.Message; strings.Contains(m, "sk-ant") || strings.Contains(m, "a@b.com") || strings.Contains(m, "stack") {
			t.Fatalf("message %q", m)
		}
	}
}

func TestBookScrubsEnvValues(t *testing.T) {
	s := newScrubber([]string{"ANTHROPIC_API_KEY=abc123secretvalue", "HOME=/Users/someone", "X=1"})
	got := s.line("read /Users/someone/.claude with abc123secretvalue as me@example.org; CLAUDE_CODE_OAUTH_TOKEN=xyz")
	for _, bad := range []string{"someone", "abc123secretvalue", "me@example.org", "xyz"} {
		if strings.Contains(got, bad) {
			t.Fatalf("%q has %q", got, bad)
		}
	}
	if !strings.Contains(got, "$HOME/.claude") {
		t.Fatalf("%q", got)
	}
}

func TestBookNoNumbersIsNotAnError(t *testing.T) {
	tb := newTestBook(t, oneClaude(agentwire.Account{ID: claudeID, Harness: agentwire.Claude, Login: agentwire.LoginAPIKey}), nil)
	tb.Tick(context.Background())
	r := tb.row(t, claudeID)
	if r.Limits != nil || r.Error != nil || r.Level != wire.AgentLevelUnknown || r.Login != wire.AgentLoginAPIKey {
		t.Fatalf("row %+v", r)
	}
}

func TestBookFallbackID(t *testing.T) {
	grok := Login{Harness: "grok", Home: wire.OriginHomeUser, Ready: true}
	f := &fakeLogins{list: []Login{grok}, reads: map[string]agentwire.Account{grok.key(): {Harness: agentwire.Grok}}}
	tb := newTestBook(t, f, nil)
	tb.Tick(context.Background())
	got := tb.Report().Accounts
	if len(got) != 1 || !regexp.MustCompile(`^m-[0-9a-f]{16}$`).MatchString(got[0].ID) {
		t.Fatalf("report %+v", got)
	}
	tb.now = t0.Add(PollEvery)
	tb.Tick(context.Background())
	if again := tb.Report().Accounts; len(again) != 1 || again[0].ID != got[0].ID {
		t.Fatalf("second id %+v", again)
	}
}

func TestBookSessionRowNeedsAnOrigin(t *testing.T) {
	tb := newTestBook(t, &fakeLogins{}, nil)
	a := account(tokenID, 30, time.Time{})
	a.Login = agentwire.LoginToken
	tb.SessionRead(a, nil)
	if got := tb.Report().Accounts; len(got) != 0 {
		t.Fatalf("report %+v", got)
	}
	origin := wire.AgentAccountOrigin{Kind: wire.OriginSecret, Scope: "global", Agent: "claude", Key: "CLAUDE_CODE_OAUTH_TOKEN"}
	tb.UsePage(wire.AgentAccountsPage{Accounts: []wire.AgentAccount{{ID: tokenID, Origins: []wire.AgentAccountOrigin{origin}}}, Levels: wire.DefaultAgentLimitLevels})
	r := tb.row(t, tokenID)
	if r.Source != wire.AgentSourceSession || len(r.Origins) != 1 || r.Origins[0] != origin || r.Machines[0] != "mbp" {
		t.Fatalf("row %+v", r)
	}
	tb.now = t0.Add(sessionKeep)
	tb.Tick(context.Background())
	if got := tb.Report().Accounts; len(got) != 0 {
		t.Fatalf("an old session row stays: %+v", got)
	}
}

func TestBookReportMachinesNotNil(t *testing.T) {
	tb := newTestBook(t, oneClaude(account(claudeID, 10, time.Time{})), nil)
	tb.Tick(context.Background())
	b, err := json.Marshal(tb.Report())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"machines":["mbp"]`) || !strings.Contains(string(b), `"machine":"mbp"`) {
		t.Fatalf("%s", b)
	}
}

func TestBookWithNoLogins(t *testing.T) {
	b := NewBook(BookOptions{Machine: "win"})
	b.Start(context.Background())
	if n := b.Tick(context.Background()); n != 0 {
		t.Fatalf("reads %d", n)
	}
	if r := b.ReadNow(context.Background()); r.Accounts == nil || len(r.Accounts) != 0 {
		t.Fatalf("report %+v", r)
	}
}
