package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/session"
)

const machineUsage = `usage:
  oversire machine sessions M [--json]
  oversire machine read M SESSION [--lines N] [--json]
  oversire machine order M ID [--json]
  oversire machine ask M SESSION "<text>" [--timeout SEC] [--write] [--json]
  oversire machine start M KEY --repo PATH [--agent A] [--json]
  oversire machine answer M QUESTION ("<text>" | --choice LABEL...) --item I [--note N] [--json]
M is a machine of the group. SESSION is a session id from machine sessions. ID is an order id from machine start.
read shows the state of a session and its last screen lines (1 to 200, default 40).
ask types the text into the session and prints the reply. The agent answers only and changes no files, unless you give --write.
The call ends after 60 s, so --timeout takes 10 to 55 s (default 50).
start starts an agent for the item KEY on M. PATH is the repo path on M. The default agent is the project default.
answer is the same as question answer --machine M.
The ask and start commands run only when a human calls them. The daemon runs each command, with no app.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

func machineUsageErr(err error) error {
	if err == nil {
		return &exitError{2, errors.New(machineUsage)}
	}
	return &exitError{2, fmt.Errorf("%w\n%s", err, machineUsage)}
}

// machineCmd runs `oversire machine <sessions|read|order|ask|start|answer>`.
func (c *cli) machineCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return machineUsageErr(nil)
	}
	f := c.newAppFlags("machine " + args[0])
	var run func(pos []string) error
	switch args[0] {
	case "sessions":
		run = func(pos []string) error {
			if len(pos) != 1 {
				return machineUsageErr(nil)
			}
			return c.runAction(ctx, f, "machine.sessions", map[string]any{"machine": pos[0]}, c.printMachineSessions)
		}
	case "read":
		run = c.machineRead(ctx, f)
	case "order":
		run = func(pos []string) error {
			if len(pos) != 2 {
				return machineUsageErr(nil)
			}
			return c.runAction(ctx, f, "order.get", map[string]any{"machine": pos[0], "id": pos[1]}, c.printMachineOrder)
		}
	case "ask":
		run = c.machineAsk(ctx, f)
	case "start":
		run = c.machineStart(ctx, f)
	case "answer":
		if len(args) < 2 {
			return machineUsageErr(nil)
		}
		return c.questionAnswer(ctx, append([]string{"--machine", args[1]}, args[2:]...))
	default:
		return machineUsageErr(fmt.Errorf("unknown machine command %q", args[0]))
	}
	pos, err := f.parse(args[1:])
	if err != nil {
		return machineUsageErr(err)
	}
	return run(pos)
}

// machineRead registers the flags of `machine read` and returns the run step.
func (c *cli) machineRead(ctx context.Context, f *appFlags) func(pos []string) error {
	lines := f.fs.Int("lines", 0, "screen lines to show, 1 to 200")
	return func(pos []string) error {
		if len(pos) != 2 || *lines < 0 || *lines > 200 {
			return machineUsageErr(nil)
		}
		a := map[string]any{"machine": pos[0], "session": pos[1]}
		if *lines > 0 {
			a["lines"] = *lines
		}
		return c.runAction(ctx, f, "session.read", a, c.printMachineScreen)
	}
}

// machineAsk registers the flags of `machine ask` and returns the run step.
func (c *cli) machineAsk(ctx context.Context, f *appFlags) func(pos []string) error {
	timeout := f.fs.Int("timeout", 50, "the longest wait for the reply, 10 to 55 s")
	write := f.fs.Bool("write", false, "let the agent change files")
	return func(pos []string) error {
		if len(pos) != 3 || strings.TrimSpace(pos[2]) == "" || *timeout < 10 || *timeout > 55 {
			return machineUsageErr(nil)
		}
		a := map[string]any{"machine": pos[0], "session": pos[1], "text": pos[2], "timeoutSec": *timeout, "readOnly": !*write}
		return c.runAction(ctx, f, "session.ask", a, nil)
	}
}

// machineStart registers the flags of `machine start` and returns the run step.
func (c *cli) machineStart(ctx context.Context, f *appFlags) func(pos []string) error {
	repo := f.fs.String("repo", "", "the repo path on the machine")
	agent := f.fs.String("agent", "", "the agent name; the default is the project default")
	return func(pos []string) error {
		if len(pos) != 2 || *repo == "" {
			return machineUsageErr(errors.New("give the machine, the key and --repo"))
		}
		a := map[string]any{"machine": pos[0], "key": pos[1], "repo": *repo}
		if *agent != "" {
			a["agent"] = *agent
		}
		return c.runAction(ctx, f, "order.start", a, nil)
	}
}

// printMachineSessions prints the sessions of machine.sessions. An offline machine has no rows.
func (c *cli) printMachineSessions(data json.RawMessage) error {
	var list []session.DaemonSession
	if json.Unmarshal(data, &list) != nil || len(list) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tAGENT\tSTATE\tREPO\tBRANCH\tLAST MESSAGE")
	for _, s := range list {
		msg := oneLineText(s.LastMessage)
		if r := []rune(msg); len(r) > 60 {
			msg = string(r[:59]) + "…"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Harness, sessionState(s), dash(s.Repo), dash(s.Branch), dash(msg))
	}
	return tw.Flush()
}

// printMachineScreen prints the last screen lines of session.read.
func (c *cli) printMachineScreen(data json.RawMessage) error {
	var d struct {
		Session session.DaemonSession
		Screen  []string
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if d.Session.Prompt != "" {
		fmt.Fprintf(c.out, "Prompt: %s\n", oneLineText(d.Session.Prompt))
	}
	for _, l := range d.Screen {
		fmt.Fprintln(c.out, l)
	}
	return nil
}

// printMachineOrder prints the result of order.get.
func (c *cli) printMachineOrder(data json.RawMessage) error {
	var d struct {
		State  string
		Result *session.WorkOrderResult
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if d.Result == nil {
		return nil
	}
	if d.Result.PaneKey != "" {
		fmt.Fprintf(c.out, "Session: %s\n", d.Result.PaneKey)
	}
	for _, l := range d.Result.Lines {
		fmt.Fprintln(c.out, l)
	}
	return nil
}

// questionAnswerRemote answers a question on another machine through the app action question.answerRemote.
func (c *cli) questionAnswerRemote(ctx context.Context, f *appFlags, machine, id, item string, v any, note string) error {
	if item == "" {
		return questionUsageErr(errors.New("--machine needs --item: give the id of the item to answer"))
	}
	a := map[string]any{"machine": machine, "id": id, "answers": map[string]any{item: v}}
	if note != "" {
		a["note"] = note
	}
	return c.runAction(ctx, f, "question.answerRemote", a, nil)
}

// machineHelp is the part of the main usage text for machine.
const machineHelp = `  oversire machine sessions M [--json]                 list the agent sessions on a machine of the group
  oversire machine read M SESSION [--lines N] [--json]  show the state and the last screen lines of a session
  oversire machine order M ID [--json]                 show the state of a work order on a machine
  oversire machine ask M SESSION "<text>" [--timeout SEC] [--write] [--json]
                                                       ask a session on a machine (a human only)
  oversire machine start M KEY --repo PATH [--agent A] [--json]
                                                       start an agent for an item on a machine (a human only)
  oversire machine answer M QUESTION ("<text>" | --choice LABEL...) --item I [--note N]
                                                       answer an agent question on a machine
`
