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

	agentdef "github.com/oversire/cli/internal/agent"
)

const secretLsLine = `  oversire agent secret ls [--agent A|--account ID] [--json]
                                                       list the secrets (keys only, never a value)
`
const secretSetLine = `  oversire agent secret set KEY (--agent A [--scope S]|--account ID)
                                                       set a secret; the value comes on stdin (a person only)
`
const secretRmLine = `  oversire agent secret rm KEY (--agent A [--scope S]|--account ID)
                                                       remove a secret (a person only)
`

const secretsUsage = `usage:
` + secretLsLine + secretSetLine + secretRmLine + `A scope is "shared" (the default) or the scope of one machine. The agent "*" is the env of all agents.
--account ID is a defined account: the full id (claude:btd) or the name after the colon. The home daemon keeps the values.
A command never prints a value.`

// secretsOld runs the old name oversire secrets. It names the new command, then runs it.
func (c *cli) secretsOld(ctx context.Context, args []string) error {
	fmt.Fprintln(c.stderr(), "oversire secrets is an old name. Use: oversire agent secret")
	return c.agent(ctx, append([]string{"secret"}, args...))
}

// secretTarget reads --agent, --scope and --account. It gives the scope and the agent or the account id of the route.
func (c *cli) secretTarget(ctx context.Context, d daemonClient, agent, scope, account string, set map[string]bool) (string, string, error) {
	switch {
	case account != "" && (set["agent"] || set["scope"]):
		return "", "", &exitError{2, errors.New("Give --account alone, or --agent with --scope.\n" + secretsUsage)}
	case account != "":
		id, err := c.resolveAccount(ctx, d, account, false)
		return agentdef.AgentSecretAccount, id, agentErr(err)
	}
	return scope, agent, nil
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
		return "", &exitError{2, errors.New("The flag --agent or --account needs a name, and --scope needs a value.\n" + secretsUsage)}
	}
	if err := agentdef.CheckEnvKey(key); err != nil {
		return "", &exitError{2, err}
	}
	return "/v1/agent-secrets/" + url.PathEscape(scope) + "/" + url.PathEscape(agent) + "/" + url.PathEscape(key), nil
}

func (c *cli) secretsLs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("secrets ls", flag.ContinueOnError)
	fs.SetOutput(c.out)
	agent := fs.String("agent", "", "show only the keys of this agent")
	account := fs.String("account", "", "show only the keys of this defined account")
	asJSON := fs.Bool("json", false, "print the raw answer as JSON")
	if err := fs.Parse(args); err != nil {
		return &exitError{2, err}
	}
	if fs.NArg() > 0 {
		return &exitError{2, errors.New(secretsUsage)}
	}
	set := changedFlags(fs)
	if set["agent"] && set["account"] {
		return &exitError{2, errors.New("Give only one of --agent and --account.")}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	scope := ""
	if *account != "" {
		if scope, *agent, err = c.secretTarget(ctx, d, "", "", *account, nil); err != nil {
			return err
		}
	}
	var list agentdef.AgentSecretList
	if err := d.call(ctx, http.MethodGet, "/v1/agent-secrets", nil, &list); err != nil {
		return err
	}
	rows := secretRows(list.Secrets, *agent, scope)
	if *asJSON {
		return json.NewEncoder(c.out).Encode(agentdef.AgentSecretList{Secrets: rows})
	}
	return c.printSecrets(rows)
}

// secretRows gives the secrets of an agent and a scope. An empty value is no filter.
func secretRows(secrets []agentdef.AgentSecretKey, agent, scope string) []agentdef.AgentSecretKey {
	rows := []agentdef.AgentSecretKey{}
	for _, s := range secrets {
		if (agent == "" || s.Agent == agent) && (scope == "" || s.Scope == scope) {
			rows = append(rows, s)
		}
	}
	return rows
}

func (c *cli) printSecrets(rows []agentdef.AgentSecretKey) error {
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
	scope := fs.String("scope", agentdef.AgentSecretShared, "shared, or the scope of one machine")
	account := fs.String("account", "", "the defined account")
	key, err := secretsKey(fs, args)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	sc, who, err := c.secretTarget(ctx, d, *agent, *scope, *account, changedFlags(fs))
	if err != nil {
		return err
	}
	path, err := secretsPath(sc, who, key)
	if err != nil {
		return err
	}
	value, err := c.secretValue(key)
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodPut, path, agentdef.AgentSecretSet{Value: value}, nil); err != nil {
		return agentErr(err)
	}
	fmt.Fprintln(c.out, secretText("is set", key, sc, who))
	return nil
}

// stdinIsTerminal tells that a person types on stdin.
func (c *cli) stdinIsTerminal() bool {
	f, ok := c.in.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// secretValue reads the value from stdin. A terminal gets one line with no echo.
// It drops one new line at the end. An error never holds the value.
func (c *cli) secretValue(key string) (string, error) {
	var value string
	if c.stdinIsTerminal() {
		f := c.in.(*os.File)
		fmt.Fprintf(c.stderr(), "Value of %s (no echo): ", key)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(c.stderr())
		if err != nil {
			return "", fmt.Errorf("The value is not readable: %w", err)
		}
		value = string(b)
	} else {
		b, err := io.ReadAll(io.LimitReader(c.in, 4*agentdef.MaxEnvValue))
		if err != nil {
			return "", fmt.Errorf("The value is not readable: %w", err)
		}
		value = strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	}
	switch n := utf8.RuneCountInString(value); {
	case n == 0:
		return "", &exitError{2, errors.New("The value is empty. Send it on stdin.")}
	case n > agentdef.MaxEnvValue:
		return "", &exitError{2, fmt.Errorf("The value has more than %d characters.", agentdef.MaxEnvValue)}
	}
	return value, nil
}

func (c *cli) secretsRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("secrets rm", flag.ContinueOnError)
	fs.SetOutput(c.out)
	agent := fs.String("agent", "", "the agent name, or * for all agents")
	scope := fs.String("scope", agentdef.AgentSecretShared, "shared, or the scope of one machine")
	account := fs.String("account", "", "the defined account")
	key, err := secretsKey(fs, args)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	sc, who, err := c.secretTarget(ctx, d, *agent, *scope, *account, changedFlags(fs))
	if err != nil {
		return err
	}
	path, err := secretsPath(sc, who, key)
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodDelete, path, nil, nil); err != nil {
		return agentErr(err)
	}
	fmt.Fprintln(c.out, secretText("is removed", key, sc, who))
	return nil
}

// secretText says what happened to a secret. It never holds a value.
func secretText(what, key, scope, who string) string {
	if scope == agentdef.AgentSecretAccount {
		return fmt.Sprintf("Secret %s of account %s %s.", key, who, what)
	}
	return fmt.Sprintf("Secret %s of %s %s (scope %s).", key, who, what, scope)
}
