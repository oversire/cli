package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/wire"
)

// Actions gives the actions of the shared agents. self gives the machine of this daemon.
func (c *Catalog) Actions(self func() string) []action.Spec {
	name := action.Arg{Name: "name", Type: action.String, Help: "The agent name."}
	specs := []action.Spec{
		{ID: "agent.list", Title: "Agents", Help: "Lists the agents: harness, account, model, effort, mode, flags, machines and the start command.",
			Kind: action.Read, Command: "agent ls", Run: c.listAction},
		{ID: "agent.get", Title: "Agent", Help: "Reads one agent with its start command and its account.",
			Kind: action.Read, Command: "agent show", Args: []action.Arg{name}, Run: c.getAction},
		{ID: "agent.save", Title: "Save agent", Help: "Makes or changes an agent. Only the fields that you give change. An empty text clears a field. No secret value goes here.",
			Kind: action.Settings, Command: "agent set", Run: c.saveAction, Args: []action.Arg{name,
				{Name: "cli", Type: action.String, Help: "The harness: claude, codex and so on. Empty: terminal only."},
				{Name: "command", Type: action.String, Help: "A start command. Empty: the command derived from the harness, the mode and the flags."},
				{Name: "account", Type: action.String, Help: "The account id of the harness. Empty: the login of the Mac."},
				{Name: "model", Type: action.String, Help: "The model. Empty: Auto."},
				{Name: "effort", Type: action.String, Help: "The effort. Empty: Auto."},
				{Name: "mode", Type: action.String, Help: "ask, plan, acceptEdits or skip. Empty: the default of the harness."},
				{Name: "flags", Type: action.Strings, Help: "Extra flags of the derived command."},
				{Name: "runsOn", Type: action.Strings, Help: "The machines. Empty: any machine."},
				{Name: "env", Type: action.Object, Help: "Plain env rows, key to value. It replaces the plain rows. Secret rows stay."},
			}},
		{ID: "agent.remove", Title: "Remove agent", Help: "Removes an agent. The sessions that run now go on.",
			Kind: action.Settings, Command: "agent rm", Args: []action.Arg{name}, HumanOnly: true, Run: c.removeAction},
		{ID: "agent.test", Title: "Test agent", Help: "Runs one short turn with the account of the agent on the home machine, and tells if it answers.",
			Kind: action.Change, Command: "agent test", Run: c.testAction(self), Args: []action.Arg{name,
				{Name: "machine", Type: action.String, Help: "The machine of the daemon that runs the test. Empty: the home machine."},
				{Name: "prompt", Type: action.String, Help: "A short prompt. Empty: the default."},
			}},
	}
	for i := range specs {
		specs[i].Run = noLocal(specs[i].Run)
	}
	return specs
}

// noLocal refuses the scope of an old caller: an agent of one Mac.
func noLocal(run func(context.Context, action.Call) (action.Answer, error)) func(context.Context, action.Call) (action.Answer, error) {
	return func(ctx context.Context, call action.Call) (action.Answer, error) {
		var in struct{ Scope string }
		if err := call.Decode(&in); err != nil {
			return action.Answer{}, err
		}
		if in.Scope == "local" {
			return action.Answer{}, action.NotAllowed("Each agent is on the home machine now.")
		}
		return run(ctx, call)
	}
}

// refused makes a check of the catalog a refusal of the action. Each other error stays a failure.
func refused(err error) error { return action.Refuse(err, ErrInvalid, ErrNotFound, ErrStale) }

func (c *Catalog) listAction(context.Context, action.Call) (action.Answer, error) {
	l, err := c.List()
	if err != nil {
		return action.Answer{}, err
	}
	s := "s"
	if len(l) == 1 {
		s = ""
	}
	return action.Answer{Summary: fmt.Sprintf("%d agent%s.", len(l), s), Data: l}, nil
}

type nameArgs struct{ Name string }

// named reads the name arg. The record of the env of all agents is not an agent.
func named(call action.Call) (string, error) {
	var in nameArgs
	if err := call.Decode(&in); err != nil {
		return "", err
	}
	if in.Name == wire.AllAgents {
		return "", action.NotAllowed("No agent %s.", in.Name)
	}
	return in.Name, nil
}

func (c *Catalog) getAction(_ context.Context, call action.Call) (action.Answer, error) {
	name, err := named(call)
	if err != nil {
		return action.Answer{}, err
	}
	v, err := c.Get(name)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	return action.Answer{Summary: "Agent " + name + ".", Data: v}, nil
}

// saveAction changes only the given fields.
func (c *Catalog) saveAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct {
		Name    string
		CLI     *string
		Command *string
		Account *string
		Model   *string
		Effort  *string
		Mode    *wire.AgentMode
		Flags   *[]string
		RunsOn  *[]string
		Env     map[string]string
	}
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.Name == "" || in.Name == wire.AllAgents {
		return action.Answer{}, action.NotAllowed("Give the name of the agent.")
	}
	d, had, err := c.read(in.Name)
	if err != nil {
		return action.Answer{}, err
	}
	d.Name = in.Name
	action.Set(&d.CLI, in.CLI)
	action.Set(&d.Command, in.Command)
	action.Set(&d.Account, in.Account)
	action.Set(&d.Model, in.Model)
	action.Set(&d.Effort, in.Effort)
	action.Set(&d.Mode, in.Mode)
	action.Set(&d.Flags, in.Flags)
	action.Set(&d.RunsOn, in.RunsOn)
	if in.Env != nil {
		d.Env = wire.WithPlainRows(d.Env, in.Env)
	}
	v, err := c.Put(ctx, d, call.Who)
	if err != nil {
		return action.Answer{}, refused(err)
	}
	verb := "saved"
	if !had {
		verb = "created"
	}
	return action.Answer{Summary: "Agent " + in.Name + " " + verb + ".", Data: v}, nil
}

func (c *Catalog) removeAction(ctx context.Context, call action.Call) (action.Answer, error) {
	name, err := named(call)
	if err != nil {
		return action.Answer{}, err
	}
	if err := c.Remove(ctx, name, call.Who); err != nil {
		return action.Answer{}, refused(err)
	}
	return action.Answer{Summary: "Agent " + name + " removed."}, nil
}

func (c *Catalog) testAction(self func() string) func(context.Context, action.Call) (action.Answer, error) {
	return func(ctx context.Context, call action.Call) (action.Answer, error) {
		var in struct {
			nameArgs
			wire.AgentTestRequest
		}
		if err := call.Decode(&in); err != nil {
			return action.Answer{}, err
		}
		res, err := c.testHere(ctx, in.Name, in.AgentTestRequest, self())
		if err != nil {
			if errors.Is(err, errElsewhere) || errors.Is(err, errNoStarter) {
				return action.Answer{}, action.NotAllowed("%s", err)
			}
			return action.Answer{}, refused(err)
		}
		if !res.OK {
			reason := strings.TrimSuffix(cmp.Or(res.Error, "no answer"), ".")
			return action.Answer{}, fmt.Errorf("Agent %s failed on %s: %s.", res.Agent, res.Machine, reason)
		}
		return action.Answer{Summary: fmt.Sprintf("Agent %s answered on %s in %d ms.", res.Agent, res.Machine, res.MS), Data: res}, nil
	}
}
