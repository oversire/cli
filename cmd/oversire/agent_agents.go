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

	"github.com/oversire/cli/internal/agent"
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

var agentModes = []agent.AgentMode{agent.ModeAsk, agent.ModePlan, agent.ModeAcceptEdits, agent.ModeSkip} //nolint:gochecknoglobals // a constant table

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
	var list agent.AgentList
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
	var v agent.AgentView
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
func (c *cli) printAgentEnv(ctx context.Context, d daemonClient, v agent.AgentView) error {
	var secrets agent.AgentSecretList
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
		if s.Agent == agent.AllAgents && s.Scope != agent.AgentSecretAccount {
			add(envRow{s.Key, "all agents", true})
		}
	}
	for _, e := range v.Def.Env {
		add(envRow{e.Key, "agent", e.Secret})
	}
	if v.Def.Account != "" {
		var av agent.AgentAccountView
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
			} else if slices.ContainsFunc(secrets.Secrets, func(s agent.AgentSecretKey) bool { return s.Key == r.key && secretOf(s, r, v) }) {
				kind = "secret, set"
			}
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", r.key, r.origin, kind)
	}
	return tw.Flush()
}

// secretOf tells if the secret s is the value of the env row r of the agent v.
func secretOf(s agent.AgentSecretKey, r envRow, v agent.AgentView) bool {
	switch r.origin {
	case "all agents":
		return s.Agent == agent.AllAgents
	case "account":
		return s.Scope == agent.AgentSecretAccount && s.Agent == v.Def.Account
	}
	return s.Agent == v.Def.Name
}

func (c *cli) agentSet(ctx context.Context, args []string) error {
	var edit agentEdit
	name, err := edit.parse(args)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	if edit.set["account"] && edit.account != "" {
		if edit.account, err = c.resolveAccount(ctx, d, edit.account, false); err != nil {
			return agentErr(err)
		}
	}
	created, err := c.saveAgent(ctx, d, name, edit)
	if err != nil {
		return err
	}
	verb := "saved"
	if created {
		verb = "created"
	}
	fmt.Fprintf(c.out, "Agent %s %s.\n", name, verb)
	for _, k := range edit.envSecret {
		fmt.Fprintf(c.out, "Set the value of %s: oversire agent secret set %s --agent %s\n", k, k, name)
	}
	return nil
}

// agentEdit is the change that `agent set` makes to an agent.
type agentEdit struct {
	set                                                    map[string]bool
	harness, account, model, effort, mode, command, runsOn string
	noAccount, noCommand, anyMachine, noFlags              bool
	flags, env, envSecret, unsetEnv                        listFlag
}

// parse reads the words of `agent set` and gives the name of the agent.
func (e *agentEdit) parse(args []string) (string, error) {
	fs := flag.NewFlagSet("agent set", flag.ContinueOnError)
	fs.StringVar(&e.harness, "harness", "", "the harness CLI, for example claude")
	fs.StringVar(&e.account, "account", "", "the account of the agent")
	fs.BoolVar(&e.noAccount, "no-account", false, "use the login of the Mac")
	fs.StringVar(&e.model, "model", "", "the model")
	fs.StringVar(&e.effort, "effort", "", "the effort")
	fs.StringVar(&e.mode, "mode", "", "the permission mode")
	fs.StringVar(&e.command, "command", "", "the start command")
	fs.BoolVar(&e.noCommand, "no-command", false, "use the derived command")
	fs.StringVar(&e.runsOn, "runs-on", "", "the machines, as a comma list")
	fs.BoolVar(&e.anyMachine, "any-machine", false, "run on any machine")
	fs.BoolVar(&e.noFlags, "no-flags", false, "remove the flags first")
	fs.Var(&e.flags, "flag", "add a flag")
	fs.Var(&e.env, "env", "set a plain env row, KEY=VALUE")
	fs.Var(&e.envSecret, "env-secret", "set a secret env row, KEY")
	fs.Var(&e.unsetEnv, "unset-env", "remove an env row")
	words, err := parseMixed(fs, args, agentSetLine+agentNote)
	if err != nil {
		return "", err
	}
	name, err := oneName(words, agentSetLine+agentNote)
	if err != nil {
		return "", err
	}
	e.set = changedFlags(fs)
	pairs := [][2]string{{"account", "no-account"}, {"command", "no-command"}, {"runs-on", "any-machine"}}
	for _, p := range pairs {
		if e.set[p[0]] && e.set[p[1]] {
			return "", &exitError{2, fmt.Errorf("Give only one of --%s and --%s.", p[0], p[1])}
		}
	}
	if len(e.set) == 0 {
		return "", agentUsageError(agentSetLine + agentNote)
	}
	if e.set["mode"] && e.mode != "" && !slices.Contains(agentModes, agent.AgentMode(e.mode)) {
		return "", &exitError{2, fmt.Errorf("The mode %q is not allowed. Use ask, plan, acceptEdits or skip.", e.mode)}
	}
	return name, nil
}

// apply puts the given flags on an agent.
func (e agentEdit) apply(a *agent.AgentDef) error {
	if e.set["harness"] {
		a.CLI = e.harness
	}
	switch {
	case e.noAccount:
		a.Account = ""
	case e.set["account"]:
		a.Account = e.account
	}
	if e.set["model"] {
		a.Model = e.model
	}
	if e.set["effort"] {
		a.Effort = e.effort
	}
	if e.set["mode"] {
		a.Mode = agent.AgentMode(e.mode)
	}
	switch {
	case e.noCommand:
		a.Command = ""
	case e.set["command"]:
		a.Command = e.command
	}
	if e.noFlags {
		a.Flags = nil
	}
	for _, f := range e.flags {
		if !slices.Contains(a.Flags, f) {
			a.Flags = append(a.Flags, f)
		}
	}
	switch {
	case e.anyMachine:
		a.RunsOn = nil
	case e.set["runs-on"]:
		a.RunsOn = splitList(e.runsOn)
	}
	var err error
	a.Env, err = setEnvRows(a.Env, e.env, e.envSecret, e.unsetEnv)
	return err
}

// saveAgent reads the agent, applies the edit and writes it. A conflict gives one more try.
func (c *cli) saveAgent(ctx context.Context, d daemonClient, name string, edit agentEdit) (created bool, err error) {
	path := "/v1/agents/" + url.PathEscape(name)
	for try := 0; ; try++ {
		var cur agent.AgentView
		created = false
		switch err := d.call(ctx, http.MethodGet, path, nil, &cur); {
		case isNotFound(err):
			cur.Def = agent.AgentDef{Name: name, Env: []agent.AgentEnvVar{}}
			created = true
		case err != nil:
			return false, agentErr(err)
		}
		def := cur.Def
		if err := edit.apply(&def); err != nil {
			return false, err
		}
		err := d.call(ctx, http.MethodPut, path, def, nil)
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusConflict && try == 0 {
			continue
		}
		if err != nil {
			return false, agentErr(err)
		}
		return created, nil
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
	if err := d.call(ctx, http.MethodPost, "/v1/agents/"+url.PathEscape(name)+"/test", agent.AgentTestRequest{}, &raw); err != nil {
		return agentErr(err)
	}
	var res agent.AgentTestResult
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
