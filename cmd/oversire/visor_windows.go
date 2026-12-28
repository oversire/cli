package main

import (
	"context"
	"errors"

	agentvisor "github.com/trebi-ai/agent-visor"

	"github.com/oversire/cli/internal/adapter/orca"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/cli/hook"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/usage/transcript"
)

// agent-visor does not run on Windows. The daemon there has no oversire runtime.
var errNoVisor = errors.New("The agent sessions of the daemon are not available on Windows.")

func visorCLI([]string) error { return errNoVisor }

type localSessions struct{}

func (dm *daemon) openSessions(context.Context, config.Config, string, *reports) (*localSessions, error) {
	return &localSessions{}, nil
}

func (*localSessions) Runtime() runtime.Runtime             { return nil }
func (*localSessions) Boot(context.Context, *reports) error { return nil }
func (*localSessions) Serve(ctx context.Context) error      { <-ctx.Done(); return nil }
func (*localSessions) Close(context.Context)                {}
func (*localSessions) useOrca(*orca.Orca)                   {}
func (*localSessions) OnOrcaPoll(func())                    {}
func (*localSessions) Gate() *orca.PollGate                 { return nil }

// The agent accounts have no visor logins and no visor sessions on Windows.
func (*localSessions) AccountLogins(agentaccount.Prober) agentaccount.MachineLogins { return nil }
func (*localSessions) OnVisorEvent(func(agentvisor.Event))                          {}
func (*localSessions) SessionAccounts() agentaccount.VisorSessions                  { return nil }

func (*localSessions) OnUsage(session.UsageSink)                 {}
func (*localSessions) SessionUsage() transcript.VisorUsageReader { return nil }

func idleRuntime() runtime.Runtime { return nil }

// visorHook: Windows has no visor.
func visorHook(func(string) string, string) hook.Forwarder { return nil }
