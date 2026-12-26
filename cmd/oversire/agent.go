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

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
)

// agentCmd is one command of the family `agent`.
type agentCmd struct {
	path  string // the words after "agent", for example "usage" or "account usage"
	order int    // the place of its usage lines
	usage string // the usage lines, with a new line at the end
	human bool   // an agent session must not run it
	run   func(c *cli, ctx context.Context, args []string) error
}

// agentTable is a list of agent commands.
type agentTable []agentCmd

// agentCmds lists the commands of the family `agent` by order.
func agentCmds() agentTable {
	return agentTable{
		{path: "ls", order: 10, usage: agentLsLine, run: (*cli).agentLs},
		{path: "show", order: 11, usage: agentShowLine, run: (*cli).agentShow},
		{path: "set", order: 12, usage: agentSetLine, run: (*cli).agentSet},
		{path: "rm", order: 13, usage: agentRmLine, human: true, run: (*cli).agentRm},
		{path: "test", order: 14, usage: agentTestLine, run: (*cli).agentTest},
		{path: "usage", order: 20, usage: agentUsageLine, run: (*cli).agentUsage},
		{path: "account ls", order: 30, usage: accountLsLine, run: (*cli).accountLs},
		{path: "account show", order: 31, usage: accountShowLine, run: (*cli).accountShow},
		{path: "account set", order: 32, usage: accountSetLine, run: (*cli).accountSet},
		{path: "account rm", order: 33, usage: accountRmLine, human: true, run: (*cli).accountRm},
		{path: "account check", order: 34, usage: accountCheckLine, run: (*cli).accountCheck},
		{path: "account import", order: 35, usage: accountImportLine, run: (*cli).accountImport},
		{path: "account price", order: 40, usage: accountPriceLine, run: (*cli).accountPrice},
		{path: "account limits", order: 41, usage: accountLimitsLine, run: (*cli).limits},
		{path: "account limits ack", order: 42, usage: accountAckLine, run: (*cli).limitsAck},
		{path: "account limits levels", order: 43, usage: accountLevelsLine, run: (*cli).limitsLevels},
		{path: "account usage", order: 50, usage: agentAccountUsageLine, run: (*cli).agentAccountUsage},
		{path: "prices ls", order: 60, usage: pricesLsLine, run: (*cli).pricesLs},
		{path: "prices show", order: 61, usage: pricesShowLine, run: (*cli).pricesShow},
		{path: "prices set", order: 62, usage: pricesSetLine, run: (*cli).pricesSet},
		{path: "prices rm", order: 63, usage: pricesRmLine, run: (*cli).pricesRm},
		{path: "prices import", order: 64, usage: pricesImportLine, run: (*cli).pricesImport},
		{path: "prices export", order: 65, usage: pricesExportLine, run: (*cli).pricesExport},
		{path: "prices card add", order: 66, usage: cardAddLine, run: (*cli).cardAdd},
		{path: "prices card set", order: 67, usage: cardSetLine, run: (*cli).cardSet},
		{path: "prices card rm", order: 68, usage: cardRmLine, human: true, run: (*cli).cardRm},
		{path: "secret ls", order: 70, usage: secretLsLine, run: (*cli).secretsLs},
		{path: "secret set", order: 71, usage: secretSetLine, human: true, run: (*cli).secretsSet},
		{path: "secret rm", order: 72, usage: secretRmLine, human: true, run: (*cli).secretsRm},
	}
}

// usage joins the usage lines of the commands by order.
func (t agentTable) usage() string {
	list := slices.Clone(t)
	slices.SortFunc(list, func(a, b agentCmd) int { return cmp.Compare(a.order, b.order) })
	var b strings.Builder
	for _, a := range list {
		b.WriteString(a.usage)
	}
	return b.String()
}

// run runs `oversire agent <path> ...` with the longest path of the table.
func (t agentTable) run(ctx context.Context, c *cli, args []string) error {
	for n := len(args); n > 0; n-- {
		path := strings.Join(args[:n], " ")
		i := slices.IndexFunc(t, func(a agentCmd) bool { return a.path == path })
		if i < 0 {
			continue
		}
		if t[i].human && c.agentCaller() != "" {
			return errors.New("An agent cannot run oversire agent " + path + ". Ask the user to run it.")
		}
		return t[i].run(c, ctx, args[n:])
	}
	return &exitError{2, errors.New("usage:\n" + t.usage() + "Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.")}
}

// agent runs `oversire agent <path> ...`.
func (c *cli) agent(ctx context.Context, args []string) error {
	return agentCmds().run(ctx, c, args)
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
	if errors.Is(err, session.ErrNoDaemon) {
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
func setEnvRows(rows []agent.AgentEnvVar, plain, secret, unset []string) ([]agent.AgentEnvVar, error) {
	rows = slices.Clone(rows)
	drop := func(key string) {
		rows = slices.DeleteFunc(rows, func(r agent.AgentEnvVar) bool { return r.Key == key })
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
		rows = append(rows, agent.AgentEnvVar{Key: k, Value: &v})
	}
	for _, k := range secret {
		drop(k)
		rows = append(rows, agent.AgentEnvVar{Key: k, Secret: true})
	}
	if rows == nil {
		rows = []agent.AgentEnvVar{}
	}
	return rows, nil
}
