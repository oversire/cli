package main

import (
	"cmp"
	"context"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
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

// trialRunner runs the orders of the daemon itself (*orders.Runner).
type trialRunner interface {
	Launch(ctx context.Context, rt string, o runtime.Order, r wire.LaunchRequest) (runtime.Started, error)
	Stop(ctx context.Context, rt string, o runtime.Order, s wire.SessionRef) error
}

// trialBook follows the sessions of this machine (*session.Book).
type trialBook interface {
	Get(id string) (wire.DaemonSession, bool)
	Watch() (<-chan string, func())
}

// agentStarter runs the test session of an agent on the oversire runtime of this machine (agents.Starter).
type agentStarter struct {
	runner trialRunner
	book   trialBook
}

func (a agentStarter) Start(ctx context.Context, t agents.Trial) (agents.Started, error) {
	st, err := a.runner.Launch(ctx, wire.RuntimeOversire, trialOrder("start"), wire.LaunchRequest{Repo: t.Dir, InPlace: true,
		Name: t.Name, Title: t.Title, Key: t.Key, Agent: t.CLI, Model: t.Model, Effort: t.Effort, Profile: t.Profile,
		DefinedAccount: t.Account, Mode: t.Mode, Prompt: t.Prompt, Env: t.Env, EnvSecrets: t.Secrets})
	if err != nil {
		return agents.Started{}, err
	}
	return agents.Started{ID: cmp.Or(st.PaneKey, st.Session.ID), Reused: st.Reused, Stop: func(ctx context.Context) error {
		return a.runner.Stop(ctx, wire.RuntimeOversire, trialOrder("stop"), st.Session)
	}}, nil
}

func (a agentStarter) Session(id string) (agent.Session, bool) {
	s, ok := a.book.Get(id)
	return agentSession(s), ok
}

func (a agentStarter) Watch() (<-chan string, func()) { return a.book.Watch() }

// trialOrder is a new order of a test session.
func trialOrder(kind string) runtime.Order {
	return runtime.Order{ID: "agent-test-" + kind + "-" + wire.RandomHex(8), ExpiresAt: time.Now().Add(2 * time.Minute)}
}

// agentSessions gives the session book to the agent modules (agentaccount.SessionBook, agents.Sessions).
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
	out := agent.Session{ID: s.ID, Key: s.Key, Runtime: s.Runtime, Harness: s.Harness, Profile: s.Profile,
		Account: s.Account, DefinedAccount: s.DefinedAccount, Model: s.Model, LastMessage: s.LastMessage,
		Closed: s.State == wire.PhaseDone || s.State == wire.PhaseFailed}
	switch {
	case s.State == wire.PhaseFailed:
		out.Turn = agent.TurnFailed
	case s.State == wire.PhaseLimited:
		out.Turn = agent.TurnLimited
		if s.Limit != nil {
			out.ResetsAt = s.Limit.ResetsAt
		}
	case s.State == wire.PhaseWaiting && (s.Reason == wire.ReasonPermission || s.Reason == wire.ReasonQuestion):
		out.Turn = agent.TurnBlocked
	case s.State == wire.PhaseDone || s.State == wire.PhaseWaiting && s.Reason == wire.ReasonTurnEnd:
		out.Turn = agent.TurnEnded
	}
	return out
}
