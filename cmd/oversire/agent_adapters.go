package main

import (
	"context"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
)

// The adapters between the old tree and the agent modules.

// launchEnv fills the secret env of a launch (orders.Env).
type launchEnv struct{ env *agentsecret.Env }

func (a launchEnv) Fill(ctx context.Context, order string, r wire.LaunchRequest) (wire.LaunchRequest, error) {
	env, err := a.env.Fill(ctx, agentsecret.Launch{Order: order, Account: r.DefinedAccount, Agent: r.AgentName(), Env: r.Env, Secrets: r.EnvSecrets})
	if err != nil {
		return r, err
	}
	r.Env, r.EnvSecrets = env, nil
	return r, nil
}

// agentSessions gives the session book to the agent modules (agentaccount.SessionBook).
type agentSessions struct{ book *session.Book }

func (a agentSessions) SetAccount(id, account string) bool { return a.book.SetAccount(id, account) }

func (a agentSessions) All() []agent.Session {
	all := a.book.All()
	out := make([]agent.Session, len(all))
	for i, s := range all {
		out[i] = agentSession(s)
	}
	return out
}

func agentSession(s wire.DaemonSession) agent.Session {
	return agent.Session{ID: s.ID, Key: s.Key, Runtime: s.Runtime, Harness: s.Harness, Profile: s.Profile,
		Account: s.Account, DefinedAccount: s.DefinedAccount, Model: s.Model, LastMessage: s.LastMessage,
		Closed: s.State == wire.PhaseDone || s.State == wire.PhaseFailed}
}
