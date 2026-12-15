package main

import (
	"bytes"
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
	"time"

	"github.com/oversire/cli/wire"
)

const (
	agentLsLine = `  oversire agent ls [--json]                           list the agents and their accounts
`
	agentShowLine = `  oversire agent show NAME [--json]                    show an agent, its command and the keys of its env
`
	agentSetLine = `  oversire agent set NAME [--harness H] [--account ID|--no-account] [--model M] [--effort E] [--mode ask|plan|acceptEdits|skip]
                          [--flag F]... [--no-flags] [--command T|--no-command] [--runs-on M,M|--any-machine]
                          [--env KEY=VALUE]... [--env-secret KEY]... [--unset-env KEY]...
                                                       make an agent or change it; only the given flags change
`
	agentRmLine = `  oversire agent rm NAME                               remove an agent (a person only)
`
	agentTestLine = `  oversire agent test NAME [--json]                    run one short turn with the env of the account of an agent
`
	agentNote = `NAME is the name of an agent. ACCOUNT is the full id (claude:btd) or the name after the colon (btd).
The agent * is the env of all agents: only --env, --env-secret and --unset-env apply to it.
--flag adds a flag. --no-flags removes the flags first. --model "" clears a value. A secret value is set with: oversire agent secret set.
`
)

// agentTestWait is the HTTP time limit of a test: the daemon waits up to 90 s for the turn.
const agentTestWait = 2 * time.Minute

func init() {
	addAgentCmd(agentCmd{path: "ls", order: 10, usage: agentLsLine, run: (*cli).agentLs})
	addAgentCmd(agentCmd{path: "show", order: 11, usage: agentShowLine, run: (*cli).agentShow})
	addAgentCmd(agentCmd{path: "set", order: 12, usage: agentSetLine, run: (*cli).agentSet})
	addAgentCmd(agentCmd{path: "rm", order: 13, usage: agentRmLine, human: true, run: (*cli).agentRm})
	addAgentCmd(agentCmd{path: "test", order: 14, usage: agentTestLine, run: (*cli).agentTest})
}

var agentModes = []wire.AgentMode{wire.ModeAsk, wire.ModePlan, wire.ModeAcceptEdits, wire.ModeSkip}

// printRaw writes a daemon answer as it is.
func (c *cli) printRaw(raw []byte) error {
	_, err := c.out.Write(append(bytes.TrimSpace(raw), '\n'))
	return err
}

func (c *cli) agentLs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent ls", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if words, err := parseMixed(fs, args, agentLsLine); err != nil || len(words) > 0 {
		return cmpErr(err, agentLsLine)
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, "/v1/agents", nil, &raw); err != nil {
		return agentErr(err)
	}
	if *asJSON {
		return c.printRaw(raw)
	}
	var list wire.AgentList
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	if len(list.Agents) == 0 {
		fmt.Fprintln(c.out, "No agents.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tHARNESS\tACCOUNT\tMODEL\tEFFORT\tMODE\tRUNS ON\tSESSIONS")
	for _, v := range list.Agents {
		a := v.Def
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\n", a.Name, dash(a.CLI), dash(a.Account), dash(a.Model), dash(a.Effort),
			dash(string(a.Mode)), dash(strings.Join(a.RunsOn, ",")), len(v.UsedBy))
	}
	return tw.Flush()
}

// cmpErr gives the error of a parse, or the usage error when the words are wrong.
func cmpErr(err error, usage string) error {
	if err != nil {
		return err
	}
	return agentUsageError(usage)
}

// oneName reads the one word NAME. A word that starts with a dash is a bad flag.
func oneName(words []string, usage string) (string, error) {
	if len(words) != 1 {
		return "", agentUsageError(usage)
	}
	return words[0], nil
}

func (c *cli) agentShow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	words, err := parseMixed(fs, args, agentShowLine)
	if err != nil {
		return err
	}
	name, err := oneName(words, agentShowLine)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, "/v1/agents/"+url.PathEscape(name), nil, &raw); err != nil {
		return agentErr(err)
	}
	if *asJSON {
		return c.printRaw(raw)
	}
	var v wire.AgentView
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	a := v.Def
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(c.out, "Agent %s\n", a.Name)
	row := func(k, v string) { fmt.Fprintf(tw, "  %s\t%s\n", k, v) }
	row("harness", dash(a.CLI))
	account := dash(a.Account)
	if v.AccountLabel != "" {
		account += " (" + v.AccountLabel + ")"
	}
	row("account", account)
	kind := "derived"
	if a.Command != "" {
		kind = "saved"
	}
	row("command", v.Command+"  ("+kind+")")
	row("model", dash(a.Model))
	row("effort", dash(a.Effort))
	row("mode", dash(string(a.Mode)))
	row("flags", dash(strings.Join(a.Flags, " ")))
	runs := "any machine"
	if len(a.RunsOn) > 0 {
		runs = strings.Join(a.RunsOn, ", ")
	}
	row("runs on", runs)
	row("sessions", fmt.Sprint(len(v.UsedBy)))
	if !a.UpdatedAt.IsZero() {
		row("changed", strings.TrimSpace(a.UpdatedAt.Local().Format(time.DateTime)+" "+a.UpdatedBy))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	return c.printAgentEnv(ctx, d, v)
}

// envRow is one line of the env table of an agent. It never holds a value.
type envRow struct {
	key, origin string
	secret      bool
}

// printAgentEnv shows the env keys of an agent with their origin. Values never show. A call that fails drops only its rows.
func (c *cli) printAgentEnv(ctx context.Context, d daemonClient, v wire.AgentView) error {
	var secrets wire.AgentSecretList
	haveSecrets := d.call(ctx, http.MethodGet, "/v1/agent-secrets", nil, &secrets) == nil
	var rows []envRow
	add := func(r envRow) {
		if i := slices.IndexFunc(rows, func(o envRow) bool { return o.key == r.key }); i >= 0 {
			rows[i] = r
			return
		}
		rows = append(rows, r)
	}
	// The order of the launch: all agents, then the agent, then the account. A later row wins.
	for _, s := range secrets.Secrets {
		if s.Agent == wire.AllAgents && s.Scope != wire.AgentSecretAccount {
			add(envRow{s.Key, "all agents", true})
		}
	}
	for _, e := range v.Def.Env {
		add(envRow{e.Key, "agent", e.Secret})
	}
	if v.Def.Account != "" {
		var av wire.AgentAccountView
		if d.call(ctx, http.MethodGet, "/v1/agent-accounts/"+url.PathEscape(v.Def.Account), nil, &av) == nil {
			for _, e := range av.Env {
				add(envRow{e.Key, "account", e.Secret})
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	order := map[string]int{"account": 0, "all agents": 1, "agent": 2}
	slices.SortStableFunc(rows, func(a, b envRow) int { return order[a.origin] - order[b.origin] })
	fmt.Fprintln(c.out, "Env (keys only)")
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  KEY\tFROM\tKIND")
	for _, r := range rows {
		kind := "plain"
		if r.secret {
			kind = "secret, missing"
			if !haveSecrets {
				kind = "secret"
			} else if slices.ContainsFunc(secrets.Secrets, func(s wire.AgentSecretKey) bool { return s.Key == r.key && secretOf(s, r, v) }) {
				kind = "secret, set"
			}
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", r.key, r.origin, kind)
	}
	return tw.Flush()
}

// secretOf tells if the secret s is the value of the env row r of the agent v.
func secretOf(s wire.AgentSecretKey, r envRow, v wire.AgentView) bool {
	switch r.origin {
	case "all agents":
		return s.Agent == wire.AllAgents
	case "account":
		return s.Scope == wire.AgentSecretAccount && s.Agent == v.Def.Account
	}
	return s.Agent == v.Def.Name
}

func (c *cli) agentSet(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent set", flag.ContinueOnError)
	harness := fs.String("harness", "", "the harness CLI, for example claude")
	account := fs.String("account", "", "the account of the agent")
	noAccount := fs.Bool("no-account", false, "use the login of the Mac")
	model := fs.String("model", "", "the model")
	effort := fs.String("effort", "", "the effort")
	mode := fs.String("mode", "", "the permission mode")
	command := fs.String("command", "", "the start command")
	noCommand := fs.Bool("no-command", false, "use the derived command")
	runsOn := fs.String("runs-on", "", "the machines, as a comma list")
	anyMachine := fs.Bool("any-machine", false, "run on any machine")
	noFlags := fs.Bool("no-flags", false, "remove the flags first")
	var flags, env, envSecret, unsetEnv listFlag
	fs.Var(&flags, "flag", "add a flag")
	fs.Var(&env, "env", "set a plain env row, KEY=VALUE")
	fs.Var(&envSecret, "env-secret", "set a secret env row, KEY")
	fs.Var(&unsetEnv, "unset-env", "remove an env row")
	words, err := parseMixed(fs, args, agentSetLine+agentNote)
	if err != nil {
		return err
	}
	name, err := oneName(words, agentSetLine+agentNote)
	if err != nil {
		return err
	}
	set := changedFlags(fs)
	pairs := [][2]string{{"account", "no-account"}, {"command", "no-command"}, {"runs-on", "any-machine"}}
	for _, p := range pairs {
		if set[p[0]] && set[p[1]] {
			return &exitError{2, fmt.Errorf("Give only one of --%s and --%s.", p[0], p[1])}
		}
	}
	if len(set) == 0 {
		return agentUsageError(agentSetLine + agentNote)
	}
	if set["mode"] && *mode != "" && !slices.Contains(agentModes, wire.AgentMode(*mode)) {
		return &exitError{2, fmt.Errorf("The mode %q is not allowed. Use ask, plan, acceptEdits or skip.", *mode)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	if set["account"] && *account != "" {
		if *account, err = c.resolveAccount(ctx, d, *account, false); err != nil {
			return agentErr(err)
		}
	}
	apply := func(a *wire.AgentDef) error {
		if set["harness"] {
			a.CLI = *harness
		}
		switch {
		case *noAccount:
			a.Account = ""
		case set["account"]:
			a.Account = *account
		}
		if set["model"] {
			a.Model = *model
		}
		if set["effort"] {
			a.Effort = *effort
		}
		if set["mode"] {
			a.Mode = wire.AgentMode(*mode)
		}
		switch {
		case *noCommand:
			a.Command = ""
		case set["command"]:
			a.Command = *command
		}
		if *noFlags {
			a.Flags = nil
		}
		for _, f := range flags {
			if !slices.Contains(a.Flags, f) {
				a.Flags = append(a.Flags, f)
			}
		}
		switch {
		case *anyMachine:
			a.RunsOn = nil
		case set["runs-on"]:
			a.RunsOn = splitList(*runsOn)
		}
		var err error
		a.Env, err = setEnvRows(a.Env, env, envSecret, unsetEnv)
		return err
	}
	path := "/v1/agents/" + url.PathEscape(name)
	for try := 0; ; try++ {
		var cur wire.AgentView
		created := false
		switch err := d.call(ctx, http.MethodGet, path, nil, &cur); {
		case isNotFound(err):
			cur.Def = wire.AgentDef{Name: name, Env: []wire.AgentEnvVar{}}
			created = true
		case err != nil:
			return agentErr(err)
		}
		def := cur.Def
		if err := apply(&def); err != nil {
			return err
		}
		err := d.call(ctx, http.MethodPut, path, def, nil)
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusConflict && try == 0 {
			continue
		}
		if err != nil {
			return agentErr(err)
		}
		verb := "saved"
		if created {
			verb = "created"
		}
		fmt.Fprintf(c.out, "Agent %s %s.\n", name, verb)
		for _, k := range envSecret {
			fmt.Fprintf(c.out, "Set the value of %s: oversire agent secret set %s --agent %s\n", k, k, name)
		}
		return nil
	}
}

// isNotFound tells that the daemon answered 404 for a record that is not there. A plain 404 is an old daemon.
func isNotFound(err error) bool {
	de, ok := errors.AsType[*daemonError](err)
	return ok && de.Status == http.StatusNotFound && !de.Plain
}

func (c *cli) agentRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent rm", flag.ContinueOnError)
	words, err := parseMixed(fs, args, agentRmLine)
	if err != nil {
		return err
	}
	name, err := oneName(words, agentRmLine)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodDelete, "/v1/agents/"+url.PathEscape(name), nil, nil); err != nil {
		return agentErr(err)
	}
	fmt.Fprintf(c.out, "Agent %s removed.\n", name)
	return nil
}

func (c *cli) agentTest(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent test", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	words, err := parseMixed(fs, args, agentTestLine)
	if err != nil {
		return err
	}
	name, err := oneName(words, agentTestLine)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	d.http = &http.Client{Timeout: agentTestWait}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodPost, "/v1/agents/"+url.PathEscape(name)+"/test", wire.AgentTestRequest{}, &raw); err != nil {
		return agentErr(err)
	}
	var res wire.AgentTestResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	if *asJSON {
		if err := c.printRaw(raw); err != nil {
			return err
		}
		if !res.OK {
			return errSilent
		}
		return nil
	}
	if !res.OK {
		return fmt.Errorf("The test of agent %s failed: %s", name, cmpFirst(res.Error, "no answer"))
	}
	line := fmt.Sprintf("Agent %s works on %s in %.1f s.", name, res.Machine, float64(res.MS)/1000)
	fmt.Fprintln(c.out, line)
	for _, kv := range [][2]string{{"account", res.Account}, {"observed", res.Observed}, {"model", res.Model}} {
		if kv[1] != "" {
			fmt.Fprintf(c.out, "  %s: %s\n", kv[0], kv[1])
		}
	}
	if res.Text != "" {
		fmt.Fprintf(c.out, "  reply: %s\n", strings.TrimSpace(res.Text))
	}
	return nil
}
