package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/vendors"
)

const vendorAccountUsage = `usage:
  oversire vendor account ls [--json]
  oversire vendor account add PROVIDER [--workspace W] [--host URL] [--server URL] [--field KEY=VALUE]... [--replace] [--json]
  oversire vendor account check ACCOUNT [--json]
  oversire vendor account rm ACCOUNT [--json]
PROVIDER is plane or bigtimer. The token of add comes on stdin, never in the command line. A terminal gets a prompt with no echo.
Plane takes --workspace W and an optional --host URL. Big Timer takes --server URL. --field sets any other field of the provider.
add tests the token, and then saves the account. A failed test saves nothing. An account that exists needs --replace.
ACCOUNT is <provider>:<id> or <id>, for example plane:acme. ls and check also show the GitHub accounts.
Only a person runs add and rm, on the home machine. An agent cannot run them. GitHub accounts follow the repo picker of the settings.
Exit codes: 0 ok, 1 failed or refused, 2 usage, 3 no daemon.`

// fieldFlag is a repeatable --field KEY=VALUE.
type fieldFlag map[string]string

func (f fieldFlag) String() string { return "" }

func (f fieldFlag) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	k = strings.TrimSpace(k)
	if !ok || k == "" {
		return errors.New("--field needs KEY=VALUE")
	}
	return f.put(k, v)
}

func (f fieldFlag) put(k, v string) error {
	if old, ok := f[k]; ok && old != v {
		return fmt.Errorf("the field %s has two values", k)
	}
	f[k] = v
	return nil
}

// secretFields are the field names that must not carry a token in the command line.
var secretFields = []string{"token", "api-key", "api_key", "apikey", "secret", "password"} //nolint:gochecknoglobals // a constant table

const msgTokenOnStdin = "Do not put the token in the command line. Give it on stdin."

// vendorAccount runs `oversire vendor account ls|add|check|rm`.
func (c *cli) vendorAccount(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(vendorAccountUsage)}
	}
	switch args[0] {
	case "ls":
		return c.vendorAccountList(ctx, args[1:])
	case "add":
		return c.vendorAccountAdd(ctx, args[1:])
	case "check":
		return c.vendorAccountCheck(ctx, args[1:])
	case "rm":
		return c.vendorAccountRemove(ctx, args[1:])
	}
	return &exitError{2, errors.New(vendorAccountUsage)}
}

func (c *cli) vendorAccountList(ctx context.Context, args []string) error {
	f := c.newAppFlags("vendor account ls")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(vendorAccountUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(vendorAccountUsage, nil)
	}
	return c.runAction(ctx, f, "vendorAccount.list", map[string]any{}, c.printVendorAccounts)
}

// vendorAccountAdd reads the token from stdin. The token never goes in the command line, a log or the output.
func (c *cli) vendorAccountAdd(ctx context.Context, args []string) error {
	f := c.newAppFlags("vendor account add")
	workspace := f.fs.String("workspace", "", "the Plane workspace")
	host := f.fs.String("host", "", "the Plane host URL")
	server := f.fs.String("server", "", "the Big Timer server URL")
	replace := f.fs.Bool("replace", false, "change an account that exists")
	token := f.fs.String("token", "", "refused: the token comes on stdin")
	apiKey := f.fs.String("api-key", "", "refused: the token comes on stdin")
	fields := fieldFlag{}
	f.fs.Var(fields, "field", "a field of the provider, KEY=VALUE")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(vendorAccountUsage, err)
	}
	if *token != "" || *apiKey != "" {
		return &exitError{2, errors.New(msgTokenOnStdin)}
	}
	if len(pos) != 1 || pos[0] == "" {
		return f.usage(vendorAccountUsage, errors.New("give one provider, plane or bigtimer"))
	}
	for k, v := range map[string]string{"workspace": *workspace, "host": *host, "server": *server} {
		if v == "" {
			continue
		}
		if err := fields.put(k, v); err != nil {
			return f.usage(vendorAccountUsage, err)
		}
	}
	for k := range fields {
		if slices.Contains(secretFields, strings.ToLower(k)) {
			return &exitError{2, errors.New(msgTokenOnStdin)}
		}
	}
	if f.agent() != "" {
		return &exitError{1, errors.New(msgAgentVendorAccount("add"))}
	}
	tok, err := c.secretValue("the token")
	if err != nil {
		return err
	}
	call := vendors.VendorAccountAddArgs{Provider: strings.ToLower(pos[0]), Values: fields, Token: tok, Replace: *replace}
	return c.runAction(ctx, f, "vendorAccount.add", map[string]any{
		"provider": call.Provider, "values": call.Values, "token": call.Token, "replace": call.Replace,
	}, nil)
}

func (c *cli) vendorAccountCheck(ctx context.Context, args []string) error {
	return c.vendorAccountOne(ctx, "check", "vendorAccount.check", args)
}

// vendorAccountRemove asks no confirm. The app runs the action for a person only.
func (c *cli) vendorAccountRemove(ctx context.Context, args []string) error {
	return c.vendorAccountOne(ctx, "rm", "vendorAccount.remove", args)
}

func (c *cli) vendorAccountOne(ctx context.Context, word, action string, args []string) error {
	f := c.newAppFlags("vendor account " + word)
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(vendorAccountUsage, err)
	}
	if len(pos) != 1 || pos[0] == "" {
		return f.usage(vendorAccountUsage, errors.New("give one account, for example plane:acme"))
	}
	if word == "rm" && f.agent() != "" {
		return &exitError{1, errors.New(msgAgentVendorAccount(word))}
	}
	return c.runAction(ctx, f, action, map[string]any{"account": pos[0]}, nil)
}

func msgAgentVendorAccount(word string) string {
	return "An agent cannot run oversire vendor account " + word + ". Ask the user to run it."
}

func (c *cli) printVendorAccounts(data json.RawMessage) error {
	var rows []vendors.VendorAccountRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ACCOUNT\tPROVIDER\tSTATE\tUSER\tPROJECTS\tDETAIL")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Provider, r.State, dash(r.User), dash(strings.Join(r.Projects, ",")), dash(vendorAccountDetail(r)))
	}
	return tw.Flush()
}

// vendorAccountDetail is the error of a failed check, else the fields, a missing token and the live state.
func vendorAccountDetail(r vendors.VendorAccountRow) string {
	if r.Error != "" {
		return r.Error
	}
	keys := make([]string, 0, len(r.Values))
	for k, v := range r.Values {
		if v != "" && v != r.ID[strings.Index(r.ID, ":")+1:] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+"="+r.Values[k])
	}
	if r.Secret == "missing" {
		parts = append(parts, "no token")
	}
	if r.Live != "" {
		parts = append(parts, "feed "+r.Live)
	}
	return strings.Join(parts, " ")
}
