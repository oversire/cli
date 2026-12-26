package agentaccount

import (
	"testing"

	"github.com/oversire/cli/internal/agent"
)

func TestLinkDefined(t *testing.T) {
	defs := []agent.AgentAccountDef{
		{ID: "claude:btd", Harness: "claude", Login: agent.AccountLoginOAuth},
		{ID: "claude:zai", Harness: "claude", Login: agent.AccountLoginAPIKey},
		{ID: "claude:personal", Harness: "claude", Login: agent.AccountLoginSubscription, Machines: []string{"mbp", "mini"}},
		{ID: "codex:personal", Harness: "codex", Login: agent.AccountLoginSubscription},
	}
	agents := []agent.AgentDef{
		{Name: "reviewer", CLI: "claude", Account: "claude:zai"},
		{Name: "plain", CLI: "claude"},
		{Name: "lost", CLI: "claude", Account: "claude:gone"},
	}
	secret := func(id, scope, name string) agent.AgentAccount {
		return agent.AgentAccount{ID: id, Harness: "claude", Origins: []agent.AgentAccountOrigin{{Kind: agent.OriginSecret, Scope: scope, Agent: name, Key: "K"}}}
	}
	login := func(id, harness string, machines ...string) agent.AgentAccount {
		a := agent.AgentAccount{ID: id, Harness: harness}
		for _, m := range machines {
			a.Origins = append(a.Origins, agent.AgentAccountOrigin{Kind: agent.OriginLogin, Machine: m, Home: agent.OriginHomeUser})
		}
		return a
	}
	observed := []agent.AgentAccount{
		secret("o-account", "account", "claude:btd"),
		secret("o-account-gone", "account", "claude:gone"),
		secret("o-shared", "shared", "reviewer"),
		secret("o-shared-none", "shared", "plain"),
		secret("o-shared-lost", "shared", "lost"),
		secret("o-shared-star", "shared", "*"),
		login("o-login", "claude", "mini"),
		login("o-login-two", "claude", "mbp", "mini"),
		login("o-login-off", "claude", "mba"),
		login("o-login-codex", "codex", "mba"),
	}
	want := map[string]string{
		"o-account":     "claude:btd",
		"o-shared":      "claude:zai",
		"o-login":       "claude:personal",
		"o-login-two":   "claude:personal",
		"o-login-codex": "codex:personal",
	}
	got := LinkDefined(defs, agents, observed)
	if len(got) != len(want) {
		t.Fatalf("links = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s -> %q, want %q", k, got[k], v)
		}
	}

	// Two subscription accounts on one machine give no link.
	defs = append(defs, agent.AgentAccountDef{ID: "claude:work", Harness: "claude", Login: agent.AccountLoginSubscription, Machines: []string{"mini"}})
	got = LinkDefined(defs, agents, observed)
	if _, ok := got["o-login"]; ok {
		t.Errorf("two matches linked: %v", got)
	}
	if got["o-login-two"] != "" || got["o-account"] != "claude:btd" {
		t.Errorf("links = %v", got)
	}
}
