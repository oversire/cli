package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/oversire/cli/wire"
)

const secretsUsage = `usage:
  oversire secrets ls [--agent A] [--json]
  oversire secrets set KEY --agent A [--scope S]    (the value comes on stdin)
  oversire secrets rm KEY --agent A [--scope S]
A scope is "shared" (the default) or the scope of one machine. The agent "*" is the env of all agents.
The home daemon keeps the values. A command never prints a value.`

// agentSecrets sets, lists and removes the agent secrets on the home daemon.
func (c *cli) agentSecrets(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(secretsUsage)}
	}
	switch args[0] {
	case "ls":
		return c.secretsLs(ctx, args[1:])
	case "set":
		return c.secretsSet(ctx, args[1:])
	case "rm":
		return c.secretsRm(ctx, args[1:])
	}
	return &exitError{2, errors.New(secretsUsage)}
}

// secretsKey parses the flags of a command with a KEY, which stands before or after the flags.
func secretsKey(fs *flag.FlagSet, args []string) (key string, err error) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		key, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return "", &exitError{2, err}
	}
	if key == "" && fs.NArg() == 1 {
		key = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return "", &exitError{2, errors.New(secretsUsage)}
	}
	return key, nil
}

// secretsPath is the route of one secret. It needs a valid KEY and a non-empty scope and agent.
func secretsPath(scope, agent, key string) (string, error) {
	if scope == "" || agent == "" {
		return "", &exitError{2, errors.New("The flag --agent needs a name, and --scope needs a value.\n" + secretsUsage)}
	}
	if err := wire.CheckEnvKey(key); err != nil {
		return "", &exitError{2, err}
	}
	return "/v1/agent-secrets/" + url.PathEscape(scope) + "/" + url.PathEscape(agent) + "/" + url.PathEscape(key), nil
}

func (c *cli) secretsLs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("secrets ls", flag.ContinueOnError)
	fs.SetOutput(c.out)
	agent := fs.String("agent", "", "show only the keys of this agent")
	asJSON := fs.Bool("json", false, "print the raw answer as JSON")
	if err := fs.Parse(args); err != nil {
		return &exitError{2, err}
	}
	if fs.NArg() > 0 {
		return &exitError{2, errors.New(secretsUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var list wire.AgentSecretList
	if err := d.call(ctx, http.MethodGet, "/v1/agent-secrets", nil, &list); err != nil {
		return err
	}
	rows := []wire.AgentSecretKey{}
	for _, s := range list.Secrets {
		if *agent == "" || s.Agent == *agent {
			rows = append(rows, s)
		}
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(wire.AgentSecretList{Secrets: rows})
	}
	noun := "secrets"
	if len(rows) == 1 {
		noun = "secret"
	}
	fmt.Fprintf(c.out, "%d %s.\n", len(rows), noun)
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tSCOPE\tKEY\tSET")
	for _, s := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Agent, s.Scope, s.Key, s.SetAt.Local().Format(time.DateTime))
	}
	return tw.Flush()
}

func (c *cli) secretsSet(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("secrets set", flag.ContinueOnError)
	fs.SetOutput(c.out)
	agent := fs.String("agent", "", "the agent name, or * for all agents")
	scope := fs.String("scope", wire.AgentSecretShared, "shared, or the scope of one machine")
	key, err := secretsKey(fs, args)
	if err != nil {
		return err
	}
	path, err := secretsPath(*scope, *agent, key)
	if err != nil {
		return err
	}
	value, err := c.secretValue(key)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodPut, path, wire.AgentSecretSet{Value: value}, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Secret %s of %s is set (scope %s).\n", key, *agent, *scope)
	return nil
}

// secretValue reads the value from stdin. A terminal gets one line with no echo.
// It drops one new line at the end. An error never holds the value.
func (c *cli) secretValue(key string) (string, error) {
	var value string
	if f, ok := c.in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprintf(c.stderr(), "Value of %s (no echo): ", key)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(c.stderr())
		if err != nil {
			return "", fmt.Errorf("The value is not readable: %w", err)
		}
		value = string(b)
	} else {
		b, err := io.ReadAll(io.LimitReader(c.in, 4*wire.MaxEnvValue))
		if err != nil {
			return "", fmt.Errorf("The value is not readable: %w", err)
		}
		value = strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	}
	switch n := utf8.RuneCountInString(value); {
	case n == 0:
		return "", &exitError{2, errors.New("The value is empty. Send it on stdin.")}
	case n > wire.MaxEnvValue:
		return "", &exitError{2, fmt.Errorf("The value has more than %d characters.", wire.MaxEnvValue)}
	}
	return value, nil
}

func (c *cli) secretsRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("secrets rm", flag.ContinueOnError)
	fs.SetOutput(c.out)
	agent := fs.String("agent", "", "the agent name, or * for all agents")
	scope := fs.String("scope", wire.AgentSecretShared, "shared, or the scope of one machine")
	key, err := secretsKey(fs, args)
	if err != nil {
		return err
	}
	path, err := secretsPath(*scope, *agent, key)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodDelete, path, nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Secret %s of %s is removed (scope %s).\n", key, *agent, *scope)
	return nil
}

// secretsHelp is the part of the main usage text for secrets.
const secretsHelp = `  oversire secrets ls [--agent A] [--json]             list the agent secrets (keys only, never a value)
  oversire secrets set KEY --agent A [--scope S]       set a secret; the value comes on stdin
  oversire secrets rm KEY --agent A [--scope S]        remove a secret
`

func init() {
	addFamily(family{name: "secrets", order: 335, usage: secretsHelp, run: (*cli).agentSecrets})
}
