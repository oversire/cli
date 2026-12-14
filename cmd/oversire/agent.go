package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// agentCmd is one command of the family `agent`. Each ticket registers its own commands with addAgentCmd from init().
type agentCmd struct {
	path  string // the words after "agent", for example "usage" or "account usage"
	order int    // the place of its usage lines
	usage string // the usage lines, with a new line at the end
	human bool   // an agent session must not run it
	run   func(c *cli, ctx context.Context, args []string) error
}

var agentCmds = map[string]agentCmd{}

// addAgentCmd registers a command. It panics when the path or the order is taken.
func addAgentCmd(a agentCmd) {
	if _, ok := agentCmds[a.path]; ok {
		panic("oversire: the agent command " + a.path + " is registered twice")
	}
	for _, o := range agentCmds {
		if o.order == a.order {
			panic(fmt.Sprintf("oversire: the agent commands %s and %s have the order %d", o.path, a.path, a.order))
		}
	}
	agentCmds[a.path] = a
}

// The orders of the agent commands: usage 20, account usage 50. The accounts and prices tickets take the rest.
func init() {
	addFamily(family{name: "agent", order: 334, usageFn: agentUsageLines, run: (*cli).agent})
}

// agentUsageLines joins the usage of the agent commands by order.
func agentUsageLines() string {
	list := make([]agentCmd, 0, len(agentCmds))
	for _, a := range agentCmds {
		list = append(list, a)
	}
	slices.SortFunc(list, func(a, b agentCmd) int { return cmp.Compare(a.order, b.order) })
	var b strings.Builder
	for _, a := range list {
		b.WriteString(a.usage)
	}
	return b.String()
}

// agent runs `oversire agent <path> ...` with the longest registered path.
func (c *cli) agent(ctx context.Context, args []string) error {
	for n := len(args); n > 0; n-- {
		a, ok := agentCmds[strings.Join(args[:n], " ")]
		if !ok {
			continue
		}
		if a.human && (c.env("CLAUDE_CODE_SESSION_ID") != "" || c.env("OVERSIRE_SESSION") != "") {
			return errors.New("An agent cannot run oversire agent " + a.path + ". Ask the user.")
		}
		return a.run(c, ctx, args[n:])
	}
	return &exitError{2, errors.New("usage:\n" + agentUsageLines() + "Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.")}
}
