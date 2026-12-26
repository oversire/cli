package agentaccount

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"

	agentwire "github.com/trebi-ai/agent-wire"
)

// fakeSessionBook is a SessionBook that keeps the SetAccount calls.
type fakeSessionBook struct {
	mu    sync.Mutex
	list  []agent.Session
	calls []string // "id=account"
}

func (f *fakeSessionBook) All() []agent.Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.list)
}

func (f *fakeSessionBook) SetAccount(id, account string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.list {
		if f.list[i].ID == id && f.list[i].Account != account {
			f.list[i].Account = account
			f.calls = append(f.calls, id+"="+account)
			return true
		}
	}
	return false
}

func (f *fakeSessionBook) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

// fakeVisorSessions gives the own account of each session id.
type fakeVisorSessions map[string]string

func (f fakeVisorSessions) SessionAccount(_ context.Context, id string) (string, bool) {
	a, ok := f[id]
	return a, ok
}

var (
	sharedClaude  = Login{Harness: "claude", Home: agent.OriginHomeUser, Ready: true}
	separateCodex = Login{Harness: "codex", Home: "codex", Ready: true}
	userCodex     = Login{Harness: "codex", Home: agent.OriginHomeUser, Ready: true}
	userCodexID   = "codex-11111111111111111111"
)

// linkFixture reads the logins once, then gives a linker on the sessions.
func linkFixture(t *testing.T, sessions []agent.Session, visor VisorSessions) (*Linker, *fakeSessionBook) {
	t.Helper()
	sb := &fakeSessionBook{list: sessions}
	f := &fakeLogins{list: []Login{sharedClaude, separateCodex}, reads: map[string]agentwire.Account{
		sharedClaude.key():  {ID: claudeID, Harness: agentwire.Claude},
		separateCodex.key(): {ID: codexID, Harness: agentwire.Codex},
		userCodex.key():     {ID: userCodexID, Harness: agentwire.Codex},
	}}
	tb := newTestBook(t, f, sb)
	tb.Tick(context.Background())
	return NewLinker(sb, tb.Book, visor, slog.New(slog.DiscardHandler)), sb
}

func session(id, runtime, harness string) agent.Session {
	return agent.Session{ID: id, Runtime: runtime, Harness: harness}
}

func wantCalls(t *testing.T, sb *fakeSessionBook, want ...string) {
	t.Helper()
	if got := sb.takeCalls(); !slices.Equal(got, want) {
		t.Fatalf("calls %v, want %v", got, want)
	}
}

func TestLinkVisorSessionWithToken(t *testing.T) {
	l, sb := linkFixture(t, []agent.Session{session("s-01", agent.RuntimeOversire, "claude")}, fakeVisorSessions{"s-01": tokenID})
	if n := l.Link(context.Background()); n != 1 {
		t.Fatalf("count %d", n)
	}
	wantCalls(t, sb, "s-01="+tokenID)
	if n := l.Link(context.Background()); n != 0 {
		t.Fatalf("a second link changed %d", n)
	}
	wantCalls(t, sb)
}

func TestLinkVisorSessionSharedLogin(t *testing.T) {
	l, sb := linkFixture(t, []agent.Session{session("s-01", agent.RuntimeOversire, "claude")}, fakeVisorSessions{})
	l.Link(context.Background())
	wantCalls(t, sb, "s-01="+claudeID)
}

func TestLinkVisorSessionSeparateLogin(t *testing.T) {
	l, sb := linkFixture(t, []agent.Session{session("s-01", agent.RuntimeOversire, "codex")}, nil)
	l.Link(context.Background())
	wantCalls(t, sb, "s-01="+codexID)
}

func TestLinkOrcaSessionUsesUserLogin(t *testing.T) {
	l, sb := linkFixture(t, []agent.Session{session("orca:1", agent.RuntimeOrca, "codex")}, nil)
	l.Link(context.Background())
	wantCalls(t, sb, "orca:1="+userCodexID)
}

func TestLinkCLISession(t *testing.T) {
	l, sb := linkFixture(t, []agent.Session{session("cli:1", agent.RuntimeCLI, "claude")}, nil)
	l.Link(context.Background())
	wantCalls(t, sb, "cli:1="+claudeID)
}

func TestLinkUnknownKeepsOld(t *testing.T) {
	old := session("cli:1", agent.RuntimeCLI, "gemini")
	old.Account = "gemini-00000000000000000000"
	l, sb := linkFixture(t, []agent.Session{
		old,
		session("s-01", agent.RuntimeOversire, "gemini"),
		session("x:1", "conductor", "claude"),
		{ID: "orca:2", Runtime: agent.RuntimeOrca},
	}, fakeVisorSessions{})
	if n := l.Link(context.Background()); n != 0 {
		t.Fatalf("count %d", n)
	}
	wantCalls(t, sb)
	if got := sb.All()[0].Account; got != old.Account {
		t.Fatalf("the old link changed to %q", got)
	}
}

func TestLinkKickNeverBlocks(t *testing.T) {
	l, _ := linkFixture(t, nil, nil)
	done := make(chan struct{})
	go func() {
		for range 10 {
			l.Kick()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Kick blocked")
	}
}

func TestLinkRunLinksAfterAKick(t *testing.T) {
	l, sb := linkFixture(t, []agent.Session{session("cli:1", agent.RuntimeCLI, "claude")}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- l.Run(ctx) }()
	waitCalls(t, sb, "cli:1="+claudeID)

	sb.mu.Lock()
	sb.list = append(sb.list, session("s-01", agent.RuntimeOversire, "codex"))
	sb.mu.Unlock()
	l.Kick()
	waitCalls(t, sb, "s-01="+codexID)
	cancel()
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
}

func TestBookWatchDoesNotTakeChanged(t *testing.T) {
	tb := newTestBook(t, oneClaude(account(claudeID, 10, time.Time{})), nil)
	w := tb.Watch()
	tb.Tick(context.Background())
	for name, c := range map[string]<-chan struct{}{"Changed": tb.Changed(), "Watch": w} {
		select {
		case <-c:
		default:
			t.Fatalf("%s got no signal", name)
		}
	}
}

func waitCalls(t *testing.T, sb *fakeSessionBook, want ...string) {
	t.Helper()
	var got []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		got = append(got, sb.takeCalls()...)
		if len(got) >= len(want) {
			break
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("calls %v, want %v", got, want)
	}
}

func TestLinkerPrefersDefinedAccount(t *testing.T) {
	s := session("s-01", agent.RuntimeOversire, "claude")
	s.DefinedAccount = "claude:btd"
	other := session("s-02", agent.RuntimeOversire, "claude")
	other.DefinedAccount = "claude:zai"
	l, sb := linkFixture(t, []agent.Session{s, other}, fakeVisorSessions{})
	l.accounts.UsePage(agent.AgentAccountsPage{Accounts: []agent.AgentAccount{{ID: tokenID, Origins: []agent.AgentAccountOrigin{
		{Kind: agent.OriginSecret, Scope: agent.AgentSecretAccount, Agent: "claude:btd", Key: "CLAUDE_CODE_OAUTH_TOKEN"},
	}}}, Levels: agent.DefaultAgentLimitLevels})
	l.Link(context.Background())
	// The account with a secret links to its token. An account with no secret keeps the login of the harness.
	wantCalls(t, sb, "s-01="+tokenID, "s-02="+claudeID)
}

func TestStartAccountFollowsTheLinkerRules(t *testing.T) {
	// An orca or cli session of each harness makes the book read the user's login of that harness.
	l, _ := linkFixture(t, []agent.Session{session("orca:1", agent.RuntimeOrca, "codex"), session("cli:1", agent.RuntimeCLI, "claude")}, nil)
	l.accounts.UsePage(agent.AgentAccountsPage{Accounts: []agent.AgentAccount{{ID: tokenID, Origins: []agent.AgentAccountOrigin{
		{Kind: agent.OriginSecret, Scope: agent.AgentSecretAccount, Agent: "claude:btd", Key: "CLAUDE_CODE_OAUTH_TOKEN"},
	}}}, Levels: agent.DefaultAgentLimitLevels})
	for _, c := range []struct{ runtime, harness, defined, want string }{
		{agent.RuntimeOversire, "claude", "claude:btd", tokenID},  // the secret of the defined account
		{agent.RuntimeOversire, "claude", "claude:zai", claudeID}, // a defined account with no secret: the visor login
		{agent.RuntimeOversire, "codex", "", codexID},             // the separate login of the visor
		{agent.RuntimeOrca, "codex", "", userCodexID},             // the user's login
		{agent.RuntimeCLI, "claude", "", claudeID},
		{agent.RuntimeOversire, "gemini", "", ""}, // the visor does not list the harness
		{"conductor", "claude", "", ""},
	} {
		got, ok := l.accounts.StartAccount(c.runtime, c.harness, c.defined)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("StartAccount(%s, %s, %s) = %q, %v; want %q", c.runtime, c.harness, c.defined, got, ok, c.want)
		}
	}
}
