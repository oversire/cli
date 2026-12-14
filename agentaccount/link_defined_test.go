package agentaccount

import (
	"testing"

	"github.com/oversire/cli/wire"
)

func TestLinkDefined(t *testing.T) {
	defs := []wire.AgentAccountDef{
		{ID: "claude:btd", Harness: "claude", Login: wire.AccountLoginOAuth},
		{ID: "claude:zai", Harness: "claude", Login: wire.AccountLoginAPIKey},
		{ID: "claude:personal", Harness: "claude", Login: wire.AccountLoginSubscription, Machines: []string{"mbp", "mini"}},
		{ID: "codex:personal", Harness: "codex", Login: wire.AccountLoginSubscription},
	}
	agents := []wire.AgentDef{
		{Name: "reviewer", CLI: "claude", Account: "claude:zai"},
		{Name: "plain", CLI: "claude"},
		{Name: "lost", CLI: "claude", Account: "claude:gone"},
	}
	secret := func(id, scope, agent string) wire.AgentAccount {
		return wire.AgentAccount{ID: id, Harness: "claude", Origins: []wire.AgentAccountOrigin{{Kind: wire.OriginSecret, Scope: scope, Agent: agent, Key: "K"}}}
	}
	login := func(id, harness string, machines ...string) wire.AgentAccount {
		a := wire.AgentAccount{ID: id, Harness: harness}
		for _, m := range machines {
			a.Origins = append(a.Origins, wire.AgentAccountOrigin{Kind: wire.OriginLogin, Machine: m, Home: wire.OriginHomeUser})
		}
		return a
	}
	observed := []wire.AgentAccount{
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
	defs = append(defs, wire.AgentAccountDef{ID: "claude:work", Harness: "claude", Login: wire.AccountLoginSubscription, Machines: []string{"mini"}})
	got = LinkDefined(defs, agents, observed)
	if _, ok := got["o-login"]; ok {
		t.Errorf("two matches linked: %v", got)
	}
	if got["o-login-two"] != "" || got["o-account"] != "claude:btd" {
		t.Errorf("links = %v", got)
	}
}
