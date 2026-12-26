package main

import (
	"context"

	"github.com/oversire/cli/internal/agent/agentsecret"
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
