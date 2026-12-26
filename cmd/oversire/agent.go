package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/cli/ticket"
	"github.com/oversire/cli/wire"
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

// The orders of the agent commands: ls 10 to test 14, usage 20, account ls 30 to account import 35, account price 40 (OVERSIRE-901),
// account limits 41 to 43, account usage 50, prices ls 60 to prices card rm 68 (OVERSIRE-901), secret ls 70 to secret rm 72.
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
		if a.human && c.agentCaller() != "" {
			return errors.New("An agent cannot run oversire agent " + a.path + ". Ask the user to run it.")
		}
		return a.run(c, ctx, args[n:])
	}
	return &exitError{2, errors.New("usage:\n" + agentUsageLines() + "Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.")}
}

// agentCaller names the agent session that runs the command, as harness/session. A person gets "".
func (c *cli) agentCaller() string {
	if s := c.agentSession(); s.id != "" {
		return s.harness + "/" + s.id
	}
	if s := c.env("OVERSIRE_SESSION"); s != "" {
		return "agent/" + s
	}
	return ""
}

// agentClient is the daemon client of the agent commands. It sends the agent header when an agent runs the command.
func (c *cli) agentClient() (daemonClient, error) {
	d, err := c.daemonClient()
	return d.withAgent(c.agentCaller()), err
}

// withAgent makes each call send X-OverSire-Agent. An empty name sends none.
func (d daemonClient) withAgent(agent string) daemonClient {
	d.agent = agent
	return d
}

// agentErr maps a failed call: exit 3 without a daemon, exit 2 for a refused value, a hint for an old daemon.
func agentErr(err error) error {
	if _, ok := errors.AsType[*exitError](err); ok {
		return err
	}
	if errors.Is(err, ticket.ErrNoDaemon) {
		return &exitError{3, err}
	}
	if de, ok := errors.AsType[*daemonError](err); ok {
		switch {
		case de.Status == http.StatusNotFound && de.Plain:
			return errors.New("The daemon does not keep agents. Update it: oversire update")
		case de.Status == http.StatusBadRequest:
			return &exitError{2, err}
		}
	}
	return err
}

// agentUsageError is exit 2 with the usage text of one command.
func agentUsageError(usage string) error {
	return &exitError{2, errors.New("usage:\n" + usage + "Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.")}
}

// parseMixed parses flags that stand before, between or after the words. It gives the words.
func parseMixed(fs *flag.FlagSet, args []string, usage string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var words []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, &exitError{2, fmt.Errorf("%w\n%s", err, usage)}
		}
		if fs.NArg() == 0 {
			return words, nil
		}
		words, args = append(words, fs.Arg(0)), fs.Args()[1:]
	}
}

// listFlag is a flag that can stand many times.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// changedFlags gives the names of the flags that the command line set.
func changedFlags(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

// splitList reads a comma list. An empty text gives no item.
func splitList(v string) []string {
	var out []string
	for _, w := range strings.Split(v, ",") {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// setEnvRows changes the env rows: it drops the unset keys, then sets the plain rows and the secret rows.
func setEnvRows(rows []wire.AgentEnvVar, plain, secret, unset []string) ([]wire.AgentEnvVar, error) {
	rows = slices.Clone(rows)
	drop := func(key string) {
		rows = slices.DeleteFunc(rows, func(r wire.AgentEnvVar) bool { return r.Key == key })
	}
	for _, k := range unset {
		drop(k)
	}
	for _, kv := range plain {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, &exitError{2, fmt.Errorf("Give --env as KEY=VALUE, not %q.", kv)}
		}
		drop(k)
		rows = append(rows, wire.AgentEnvVar{Key: k, Value: &v})
	}
	for _, k := range secret {
		drop(k)
		rows = append(rows, wire.AgentEnvVar{Key: k, Secret: true})
	}
	if rows == nil {
		rows = []wire.AgentEnvVar{}
	}
	return rows, nil
}
