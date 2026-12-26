//go:build !windows

package agentaccount

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
)

type fakeVisor struct {
	mu        sync.Mutex
	harnesses []agentvisor.Harness
	sessions  map[string]agentvisor.Session
	calls     []string
}

func (f *fakeVisor) note(c string) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
}

func (f *fakeVisor) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if len(c) >= len(prefix) && c[:len(prefix)] == prefix {
			n++
		}
	}
	return n
}

func (f *fakeVisor) Harnesses(context.Context) ([]agentvisor.Harness, error) {
	return slices.Clone(f.harnesses), nil
}

func (f *fakeVisor) Harness(_ context.Context, name string) (agentvisor.Harness, error) {
	f.note("harness " + name)
	for _, h := range f.harnesses {
		if h.Name == name {
			return h, nil
		}
	}
	return agentvisor.Harness{}, fmt.Errorf("%w: %s", agentvisor.ErrNotFound, name)
}

func (f *fakeVisor) HarnessAccount(_ context.Context, name string) (agentvisor.Account, error) {
	f.note("account " + name)
	h, err := f.Harness(context.Background(), name)
	if err != nil || h.Account == nil {
		return agentvisor.Account{}, fmt.Errorf("%w: no account", agentvisor.ErrUnsupported)
	}
	return *h.Account, nil
}

func (f *fakeVisor) Session(_ context.Context, id string) (agentvisor.Session, error) {
	s, ok := f.sessions[id]
	if !ok {
		return agentvisor.Session{}, agentvisor.ErrNotFound
	}
	return s, nil
}

func (f *fakeVisor) SessionAccount(_ context.Context, id string) (agentvisor.Account, error) {
	f.note("session-account " + id)
	s, ok := f.sessions[id]
	if !ok || s.Account == nil {
		return agentvisor.Account{}, agentvisor.ErrUnsupported
	}
	return *s.Account, nil
}

type fakeUser struct{ calls []agentwire.Harness }

func (u *fakeUser) Account(_ context.Context, h agentwire.Harness, _ agentwire.ModelQuery) (agentwire.Account, error) {
	u.calls = append(u.calls, h)
	return agentwire.Account{ID: string(h) + "-user", Harness: h}, nil
}

func TestVisorLoginsAuthModes(t *testing.T) {
	v := &fakeVisor{harnesses: []agentvisor.Harness{
		{Name: "claude", Installed: true, AuthMode: agentvisor.AuthShared, Auth: agentvisor.AuthOK},
		{Name: "codex", Installed: true, AuthMode: agentvisor.AuthSeparate, Auth: agentvisor.AuthOK},
		{Name: "claude-work", Base: "claude", Installed: true, AuthMode: agentvisor.AuthSeparate, Auth: agentvisor.AuthExpired},
		{Name: "gemini", AuthMode: agentvisor.AuthShared, Auth: agentvisor.AuthOK},
	}}
	got, err := NewVisorLogins(v, &fakeUser{}, nil).Logins(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Login{
		{Harness: "claude", Home: agent.OriginHomeUser, Ready: true},
		{Harness: "codex", Home: "codex", Ready: true},
		{Harness: "claude-work", Base: "claude", Home: "claude-work"},
		{Harness: "gemini", Home: agent.OriginHomeUser},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("logins\n%+v\nwant\n%+v", got, want)
	}
}

func TestVisorLoginsReadAndCache(t *testing.T) {
	reset := t0.Add(time.Hour)
	acct := &agentvisor.Account{ID: claudeID, Harness: "claude-work", Login: agentwire.LoginSubscription, Plan: "max", ReadAt: t0,
		Limits: &agentvisor.Limits{Windows: []agentvisor.LimitWindow{{Key: "five_hour", Minutes: 300, UsedPercent: 42, ResetsAt: reset}}}}
	v := &fakeVisor{harnesses: []agentvisor.Harness{
		{Name: "claude-work", Base: "claude", Installed: true, AuthMode: agentvisor.AuthSeparate, Auth: agentvisor.AuthOK, Account: acct, Path: "/bin/claude"},
	}}
	u := &fakeUser{}
	l := NewVisorLogins(v, u, nil)
	own := Login{Harness: "claude-work", Base: "claude", Home: "claude-work", Ready: true}
	a, ok := l.Cached(context.Background(), own)
	if !ok || a.ID != claudeID || a.Harness != agentwire.Claude || a.Limits.Windows[0].UsedPercent != 42 || !a.Limits.Windows[0].ResetsAt.Equal(reset) {
		t.Fatalf("cached %+v %v", a, ok)
	}
	user := Login{Harness: "claude-work", Base: "claude", Home: agent.OriginHomeUser, Ready: true}
	if _, ok := l.Cached(context.Background(), user); ok {
		t.Fatal("the user login of a separate harness has no cache")
	}
	if a, err := l.Read(context.Background(), own); err != nil || a.ID != claudeID || v.count("account ") != 1 {
		t.Fatalf("read %+v %v", a, err)
	}
	if a, err := l.Read(context.Background(), user); err != nil || a.ID != "claude-user" || len(u.calls) != 1 {
		t.Fatalf("user read %+v %v %v", a, err, u.calls)
	}
	if p, ok := l.Binary(context.Background(), "claude-work"); !ok || p != "/bin/claude" {
		t.Fatalf("binary %q %v", p, ok)
	}
}

func TestVisorLoginsTapRoutesEvents(t *testing.T) {
	token := &agentvisor.Account{ID: tokenID, Harness: "claude", Login: agentwire.LoginToken,
		Limits: &agentvisor.Limits{Windows: []agentvisor.LimitWindow{{Key: "five_hour", UsedPercent: 12}}}}
	shared := &agentvisor.Account{ID: claudeID, Harness: "claude", Login: agentwire.LoginSubscription}
	v := &fakeVisor{
		harnesses: []agentvisor.Harness{{Name: "claude", Installed: true, AuthMode: agentvisor.AuthShared, Auth: agentvisor.AuthOK,
			Account: &agentvisor.Account{ID: claudeID, Harness: "claude", Login: agentwire.LoginSubscription, ReadAt: t0}}},
		sessions: map[string]agentvisor.Session{
			"v-token":  {ID: "v-token", Harness: "claude", Account: token},
			"v-shared": {ID: "v-shared", Harness: "claude", Account: shared},
			"v-none":   {ID: "v-none", Harness: "claude"},
		},
	}
	l := NewVisorLogins(v, nil, nil)
	f := &fakeLogins{list: []Login{claudeLogin()}, cached: map[string]agentwire.Account{claudeLogin().key(): account(claudeID, 33, time.Time{})}}
	tb := newTestBook(t, f, nil)
	tb.Tick(context.Background())
	f.takeCalls()

	ctx := context.Background()
	l.apply(ctx, tb.Book, agentvisor.Event{Type: agentvisor.EventHarnessChanged, Harness: "claude"})
	if u := tb.row(t, claudeID).Limits.Windows[0].UsedPercent; u != 33 || len(f.takeCalls()) != 0 {
		t.Fatalf("harness.changed: used %v", u)
	}
	for _, id := range []string{"v-token", "v-shared", "v-none"} {
		l.apply(ctx, tb.Book, agentvisor.Event{Type: agentvisor.EventLimits, Session: id})
	}
	tb.UsePage(agent.AgentAccountsPage{Accounts: []agent.AgentAccount{{ID: tokenID, Origins: []agent.AgentAccountOrigin{{Kind: agent.OriginSecret, Scope: "global", Agent: "claude", Key: "CLAUDE_CODE_OAUTH_TOKEN"}}}}, Levels: agent.DefaultAgentLimitLevels})
	r := tb.row(t, tokenID)
	if r.Source != agent.AgentSourceSession || r.Limits.Windows[0].UsedPercent != 12 || r.Login != agent.AgentLoginToken {
		t.Fatalf("token row %+v", r)
	}
	if n := len(tb.Report().Accounts); n != 2 {
		t.Fatalf("rows %d", n)
	}
	// The visor keeps the limits of the event on the session: no second read.
	if n := v.count("session-account "); n != 0 {
		t.Fatalf("session reads %d", n)
	}
}

func TestVisorLoginsTapNeverBlocks(t *testing.T) {
	l := NewVisorLogins(&fakeVisor{}, nil, nil)
	done := make(chan struct{})
	go func() {
		for i := range 100 {
			l.Tap(agentvisor.Event{Type: agentvisor.EventLimits, Session: fmt.Sprint("s", i)})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Tap blocked")
	}
	if n := len(l.queue); n != tapQueue {
		t.Fatalf("queue %d", n)
	}
	l.Tap(agentvisor.Event{Type: agentvisor.EventAssistant, Session: "s"})
}
