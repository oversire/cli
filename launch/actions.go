package launch

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/action"
)

// Actions are the starts of sessions and the talk to them.
func (d *Desk) Actions() []action.Spec {
	return append([]action.Spec{
		{ID: "session.start", Title: "Start session", Kind: action.Outward, Command: "session start", HumanOnly: true, Run: d.start,
			Help: "Starts a coding agent session for the item on the sessions machine. `in` tab (the default of the project) opens a pane of the " +
				"tab of its epic in the main workspace, `in` workspace opens an own Orca workspace. `root` is the workspace path; without it the " +
				"saved workspace of the project is used. `agent` is an OverSire agent, or `orca:<id>` for an agent kind of Orca; `model` is the " +
				"model of that agent.",
			Args: []action.Arg{
				{Name: "key", Type: action.String, Help: "The item key, for example OVERSIRE-12.", Required: true},
				arg("agent", "The agent: a CLI such as claude, an added agent, or orca:<id> for an agent kind of Orca. Empty: the project default."),
				arg("model", "The model of the agent, for example a model of an Orca agent. Empty: the model of the agent or of the project."),
				arg("root", "The Orca workspace path."),
				arg("in", "tab or workspace. Empty: the project setting."),
				arg("note", "Text that the prompt of the agent gets at its end, for example what to fix."),
				arg("machine", "Another machine of the group. Use order.start for it."),
			}},
		{ID: "session.plan", Title: "Plan items together", Kind: action.Outward, Command: "session plan", HumanOnly: true, Run: d.plan,
			Help: "Starts one Plan session for many items of one project, in the given order (at most 20). The agent of step 1 of the Plan " +
				"runbook of the project plans each item, and each plan comes to Work › Review.",
			Args: []action.Arg{
				{Name: "keys", Type: action.Strings, Help: "The item keys, 1 to 20, in the order of the plan. They belong to one project.", Required: true},
				arg("why", "One sentence in the prompt, for example why the items are one chain."),
			}},
		{ID: "session.new", Title: "New session", Kind: action.Change, Command: "session new", HumanOnly: true, Run: d.newSession,
			Help: "Starts a coding agent session with no item in the folder of the project. With `intake`, OverSire first makes an " +
				"intake item with the prompt and the files.",
			Args: []action.Arg{
				{Name: "project", Type: action.String, Help: "The project identifier, for example OVERSIRE.", Required: true},
				arg("prompt", "What the agent must do."),
				arg("title", "The title of the intake item. Empty: the first line of the prompt."),
				arg("agent", "The agent: a CLI such as claude, an added agent, or orca:<id> for an agent kind of Orca. Empty: the project default."),
				arg("machine", "The machine of the group that runs the session. Empty: the sessions machine."),
				{Name: "files", Type: action.Strings, Help: "The paths that POST /v1/files of this daemon gave."},
				{Name: "intake", Type: action.Bool, Help: "True makes an intake item first."},
			}},
		{ID: "session.options", Title: "Session options", Kind: action.Read, Command: "session options", Run: d.options,
			Help: "Gives the projects, agents and machines that a new session can have, and the defaults."},
	}, d.talk()...)
}

func arg(name, help string) action.Arg {
	return action.Arg{Name: name, Type: action.String, Help: help}
}

func (d *Desk) start(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Key, Agent, Model, Root, In, Note, Machine string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.Machine != "" && in.Machine != d.Machine() {
		return action.Answer{}, action.NotAllowed("session.start runs on this Mac. Use order.start for %s.", in.Machine)
	}
	return d.finish(ctx, "session.start", c, func(ctx context.Context) (Started, string, error) {
		s, err := d.Start(ctx, c.Who, in.Key, Ask{Agent: in.Agent, Model: in.Model, Root: in.Root, In: in.In, Note: in.Note})
		return s, "A session for " + strings.ToUpper(strings.TrimSpace(in.Key)), err
	})
}

func (d *Desk) plan(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Keys []string
		Why  string
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	return d.finish(ctx, "session.plan", c, func(ctx context.Context) (Started, string, error) {
		s, err := d.Plan(ctx, c.Who, in.Keys, in.Why)
		return s, "One Plan session for " + and(planKeys(in.Keys)), err
	})
}

// finish runs a start to its end, also when the caller leaves. A repeat of the call waits for the first one. run gives
// the head of the summary.
func (d *Desk) finish(ctx context.Context, id string, c action.Call, run func(context.Context) (Started, string, error)) (action.Answer, error) {
	return d.o.Board.Finish(ctx, id+" "+string(c.Args), func(ctx context.Context) (action.Answer, error) {
		s, head, err := run(ctx)
		if err != nil {
			return action.Answer{}, err
		}
		summary := fmt.Sprintf("%s starts in %s.", head, filepath.Base(s.Folder))
		return action.Answer{Summary: strings.TrimSpace(summary + " " + s.Note), Data: s}, nil
	})
}
