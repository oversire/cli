package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/wire"
)

const accountImportLine = `  oversire agent account import [--from PATH]... [--dry-run] [--agents] [--name SCRIPT=ID]... [--agent-name SCRIPT=NAME]... [--json]
                                                       read the wrapper scripts and make accounts; --dry-run shows the plan (a person imports)
`

const accountImportNote = `Without --from, it reads the programs of the agent commands and each file in ~/.local/bin that exports env and starts a harness.
The secret values go to the home daemon. A dry run shows keys, never a value. The import does not change a script.
--agents also makes an agent for each script. --name sets the account id, --agent-name the agent name.
`

func init() {
	addAgentCmd(agentCmd{path: "account import", order: 35, usage: accountImportLine, run: (*cli).accountImport})
}

// splitPair reads SCRIPT=VALUE flags into a map.
func splitPair(flagName string, pairs []string) (map[string]string, error) {
	var out map[string]string
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" || v == "" {
			return nil, &exitError{2, fmt.Errorf("Give --%s as SCRIPT=VALUE, not %q.", flagName, p)}
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out, nil
}

func (c *cli) accountImport(ctx context.Context, args []string) error {
	usage := accountImportLine + accountImportNote
	fs := flag.NewFlagSet("agent account import", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "show the plan and change nothing")
	agents := fs.Bool("agents", false, "also make an agent for each script")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	var from, names, agentNames listFlag
	fs.Var(&from, "from", "a script name or a file")
	fs.Var(&names, "name", "SCRIPT=ID")
	fs.Var(&agentNames, "agent-name", "SCRIPT=NAME")
	words, err := parseMixed(fs, args, usage)
	if err != nil {
		return err
	}
	if len(words) > 0 {
		return agentUsageError(usage)
	}
	if !*dryRun && c.agentCaller() != "" {
		return errors.New("An agent cannot run oversire agent account import. Ask the user to run it, or add --dry-run.")
	}
	req := wire.AgentAccountImportRequest{From: from, DryRun: *dryRun, Agents: *agents}
	if req.Names, err = splitPair("name", names); err != nil {
		return err
	}
	for _, id := range req.Names {
		if !wire.ValidAccountID(id) {
			return &exitError{2, fmt.Errorf("The account id is <harness>:<name>, for example claude:btd, not %q.", id)}
		}
	}
	if req.AgentNames, err = splitPair("agent-name", agentNames); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	d.maxBody = 8 << 20
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodPost, "/v1/agent-accounts/import", req, &raw); err != nil {
		return agentErr(err)
	}
	if *asJSON {
		if err := c.printRaw(raw); err != nil {
			return err
		}
	}
	var res wire.AgentAccountImportResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	if *dryRun {
		if !*asJSON {
			c.printImportPlan(res.Plan)
		}
		return nil
	}
	if !*asJSON {
		c.printImported(res)
	}
	if len(res.Failed) > 0 {
		return &exitError{1, fmt.Errorf("%d of the scripts failed.", len(res.Failed))}
	}
	return nil
}

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil && p.Hostname() != "" {
		return p.Hostname()
	}
	return "-"
}

func (c *cli) printImportPlan(p wire.AgentAccountImportPlan) {
	if len(p.Scripts) == 0 {
		fmt.Fprintln(c.out, "No wrapper scripts found.")
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SCRIPT\tACCOUNT\tPROVIDER\tLOGIN\tSECRET KEY\tBASE URL\tMODELS\tENV KEYS\tAGENT")
	for _, s := range p.Scripts {
		account := s.Account
		if s.Exists {
			account += " (exists)"
		}
		if s.Skipped != "" {
			fmt.Fprintf(tw, "%s\t%s\t-\t-\t-\t-\t-\t-\tskipped: %s\n", s.Script, account, s.Skipped)
			continue
		}
		var models []string
		for _, alias := range wire.ModelAliases {
			if _, ok := s.Models[alias]; ok {
				models = append(models, alias)
			}
		}
		agent := dash(s.Agent)
		if len(s.UsedBy) > 0 {
			agent = strings.Join(s.UsedBy, ",") + " (existing)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Script, account, s.Provider, s.Login, dash(s.SecretKey), hostOf(s.BaseURL),
			dash(strings.Join(models, ",")), dash(strings.Join(s.EnvKeys, ",")), agent)
	}
	tw.Flush()
	fmt.Fprintln(c.out, "Secret values are not shown. Run again without --dry-run to import.")
}

func (c *cli) printImported(r wire.AgentAccountImportResult) {
	fmt.Fprintf(c.out, "Imported %d account%s, %d agent%s and %d secret%s.\n", len(r.Accounts), plural(len(r.Accounts)), len(r.Agents), plural(len(r.Agents)), len(r.Secrets), plural(len(r.Secrets)))
	if len(r.Accounts) > 0 {
		fmt.Fprintln(c.out, "  accounts: "+strings.Join(r.Accounts, ", "))
	}
	if len(r.Agents) > 0 {
		fmt.Fprintln(c.out, "  agents: "+strings.Join(r.Agents, ", "))
	}
	failed := map[string]bool{}
	for _, f := range r.Failed {
		failed[f.Script] = true
		fmt.Fprintf(c.out, "Failed: %s: %s\n", f.Script, f.Error)
	}
	var left []string
	for _, s := range r.Plan.Scripts {
		if s.Skipped != "" && !strings.HasPrefix(s.Skipped, "Same file") {
			fmt.Fprintf(c.out, "Skipped: %s: %s\n", s.Script, s.Skipped)
		}
		if len(s.SecretEnvKeys) > 0 && slices.Contains(r.Accounts, s.Account) && !failed[s.Script] {
			left = append(left, s.Script)
		}
	}
	if len(left) > 0 {
		fmt.Fprintln(c.out, "These scripts still hold a secret. The import does not change them. Delete them when you no longer use them: "+strings.Join(left, ", "))
	}
}
