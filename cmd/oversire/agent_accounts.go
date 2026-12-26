package main

import (
	"cmp"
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
	"github.com/oversire/cli/internal/agent/agentaccount"
)

const (
	accountLsLine = `  oversire agent account ls [--json]                   list the defined accounts, their secrets and their agents
`
	accountShowLine = `  oversire agent account show ID [--json]              show an account and the env that a session gets
`
	accountSetLine = `  oversire agent account set ID [--provider P] [--login subscription|oauth|api_key] [--secret-key KEY] [--base-url URL]
                                [--region R] [--model ALIAS=MODEL]... [--env KEY=VALUE]... [--env-secret KEY]...
                                [--unset-env KEY]... [--machines M,M|--all-machines] [--label TEXT]
                                                       make an account or change it; only the given flags change
`
	accountRmLine = `  oversire agent account rm ID                         remove an account that no agent uses (a person only)
`
	accountCheckLine = `  oversire agent account check ID [--machine M] [--json]
                                                       read the limits of an account with its env and secrets
`
	accountLimitsLine = `  oversire agent account limits [ACCOUNT] [--refresh] [--json]
                                                       show the plan limits of the agent accounts of the group
`
	accountAckLine = `  oversire agent account limits ack [ACCOUNT] [--window W] [--undo] [--harness H] [--session ID]
                                                       acknowledge the level of an account; no account: all
`
	accountLevelsLine = `  oversire agent account limits levels [--warn N] [--high N]
                                                       show or set Warn at and High at, in percent
`
	accountNote = `ID is the full id (claude:btd), or the name after the colon (btd) when one account has it. A new account needs the full id.
--model opus= removes the alias opus. A secret value is set with: oversire agent secret set KEY --account ID.
`
	accountCheckWait = time.Minute
)

// resolveAccount gives the full id of a defined account. q is the full id or the name after the colon.
// create: a name that no account has is an error of usage, because a new account needs the full id.
func (c *cli) resolveAccount(ctx context.Context, d daemonClient, q string, create bool) (string, error) {
	switch {
	case agent.ValidAccountID(q):
		return q, nil
	case strings.Contains(q, ":"):
		return "", &exitError{2, fmt.Errorf("The account id is <harness>:<name>, for example claude:btd, not %q.", q)}
	case q == agent.LoginAccountName:
		return "", &exitError{2, fmt.Errorf("login is the Mac login of a harness. Give the full id, for example claude:login.")}
	}
	var page agent.AgentAccountsPage
	if err := d.call(ctx, http.MethodGet, "/v1/agent-accounts", nil, &page); err != nil {
		return "", limitsErr(err)
	}
	var ids []string
	for _, v := range page.Defined {
		if _, name, _ := strings.Cut(v.Def.ID, ":"); name == q {
			ids = append(ids, v.Def.ID)
		}
	}
	switch {
	case len(ids) == 1:
		return ids[0], nil
	case len(ids) > 1:
		return "", &exitError{2, fmt.Errorf("%s matches more than one account: %s. Give the full id.", q, strings.Join(ids, ", "))}
	case create:
		return "", &exitError{2, fmt.Errorf("No account named %s. A new account needs the full id, for example claude:%s.", q, q)}
	}
	return "", fmt.Errorf("No account named %s.", q)
}

func accountPath(id string) string { return "/v1/agent-accounts/" + url.PathEscape(id) }

func (c *cli) when(t time.Time) string {
	loc := c.zone
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format(time.DateOnly)
}

// secretState says if the secret of an account is set.
func (c *cli) secretState(v agent.AgentAccountView, key string) string {
	if key == "" {
		return "none"
	}
	for _, s := range v.Secrets {
		if s.Key == key {
			return "set on " + c.when(s.SetAt)
		}
	}
	return "missing"
}

func (c *cli) accountLs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent account ls", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the accounts as JSON")
	if words, err := parseMixed(fs, args, accountLsLine); err != nil || len(words) > 0 {
		return cmpErr(err, accountLsLine)
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var page agent.AgentAccountsPage
	if err := d.call(ctx, http.MethodGet, "/v1/agent-accounts", nil, &page); err != nil {
		return limitsErr(err)
	}
	if *asJSON {
		if page.Defined == nil {
			page.Defined = []agent.AgentAccountView{}
		}
		return json.NewEncoder(c.out).Encode(map[string]any{"accounts": page.Defined})
	}
	if len(page.Defined) == 0 {
		fmt.Fprintln(c.out, "No defined accounts.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ACCOUNT\tHARNESS\tPROVIDER\tLOGIN\tSECRET\tAGENTS\tLEVEL")
	for _, v := range page.Defined {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Def.ID, v.Def.Harness, v.Def.Provider, v.Def.Login, c.secretState(v, v.Def.SecretKey),
			dash(strings.Join(v.Agents, ",")), accountLevel(page, v))
	}
	return tw.Flush()
}

// accountLevel gives the highest level of the observed accounts that link to a defined account.
func accountLevel(page agent.AgentAccountsPage, v agent.AgentAccountView) string {
	level, found := agent.AgentLimitLevel(""), false
	for _, a := range page.Accounts {
		if slices.Contains(v.Observed, a.ID) && (!found || a.Level.Rank() > level.Rank()) {
			level, found = a.Level, true
		}
	}
	if !found {
		return "-"
	}
	return cmp.Or(levelMarks[level], "unknown")
}

func (c *cli) accountShow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent account show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the account as JSON")
	words, err := parseMixed(fs, args, accountShowLine)
	if err != nil {
		return err
	}
	q, err := oneName(words, accountShowLine)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	id, err := c.resolveAccount(ctx, d, q, false)
	if err != nil {
		return agentErr(err)
	}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodGet, accountPath(id), nil, &raw); err != nil {
		return agentErr(err)
	}
	if *asJSON {
		return c.printRaw(raw)
	}
	var v agent.AgentAccountView
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	return c.printAccount(v)
}

// printAccount prints an account and the env that a session gets.
func (c *cli) printAccount(v agent.AgentAccountView) error {
	a := v.Def
	fmt.Fprintf(c.out, "Account %s (%s)\n", a.ID, a.DisplayLabel())
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	row := func(k, v string) { fmt.Fprintf(tw, "  %s\t%s\n", k, v) }
	row("harness", a.Harness)
	row("provider", string(a.Provider))
	row("login", string(a.Login))
	secret := "none"
	if a.SecretKey != "" {
		secret = a.SecretKey + " (" + c.secretState(v, a.SecretKey) + ")"
	}
	row("secret", secret)
	row("base URL", dash(a.BaseURL))
	if a.Region != "" {
		row("region", a.Region)
	}
	var models []string
	for _, alias := range agent.ModelAliases {
		if m, ok := a.Models[alias]; ok {
			models = append(models, alias+"="+m)
		}
	}
	row("models", dash(strings.Join(models, ", ")))
	row("machines", cmp.Or(strings.Join(a.Machines, ", "), "all machines"))
	row("agents", dash(strings.Join(v.Agents, ", ")))
	row("observed", dash(strings.Join(v.Observed, ", ")))
	if a.ImportedFrom != "" {
		row("imported from", a.ImportedFrom)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(v.Env) == 0 {
		return nil
	}
	fmt.Fprintln(c.out, "Env of a session")
	tw = tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  KEY\tVALUE\tFROM")
	for _, e := range v.Env {
		val := "«secret on home»"
		if !e.Secret && e.Value != nil {
			val = *e.Value
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", e.Key, val, e.From)
	}
	return tw.Flush()
}

func (c *cli) accountSet(ctx context.Context, args []string) error {
	var edit accountEdit
	q, err := edit.parse(args)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	id, err := c.resolveAccount(ctx, d, q, true)
	if err != nil {
		return agentErr(err)
	}
	saved, created, err := c.saveAccount(ctx, d, id, edit)
	if err != nil {
		return err
	}
	c.printSavedAccount(id, created, edit.envSecret, saved)
	return nil
}

// accountEdit is the change that `agent account set` makes to an account.
type accountEdit struct {
	set                                                          map[string]bool
	provider, login, secretKey, baseURL, region, machines, label string
	allMachines                                                  bool
	aliases                                                      map[string]string
	env, envSecret, unsetEnv                                     listFlag
}

// parse reads the words of `agent account set` and gives the name of the account.
func (e *accountEdit) parse(args []string) (string, error) {
	usage := accountSetLine + accountNote
	fs := flag.NewFlagSet("agent account set", flag.ContinueOnError)
	fs.StringVar(&e.provider, "provider", "", "where the calls go")
	fs.StringVar(&e.login, "login", "", "subscription, oauth or api_key")
	fs.StringVar(&e.secretKey, "secret-key", "", "the env key of the secret")
	fs.StringVar(&e.baseURL, "base-url", "", "the base URL")
	fs.StringVar(&e.region, "region", "", "the region")
	fs.StringVar(&e.machines, "machines", "", "the machines, as a comma list")
	fs.BoolVar(&e.allMachines, "all-machines", false, "use all machines")
	fs.StringVar(&e.label, "label", "", "the label")
	var models listFlag
	fs.Var(&models, "model", "ALIAS=MODEL")
	fs.Var(&e.env, "env", "set a plain env row, KEY=VALUE")
	fs.Var(&e.envSecret, "env-secret", "set a secret env row, KEY")
	fs.Var(&e.unsetEnv, "unset-env", "remove an env row")
	words, err := parseMixed(fs, args, usage)
	if err != nil {
		return "", err
	}
	q, err := oneName(words, usage)
	if err != nil {
		return "", err
	}
	e.set = changedFlags(fs)
	if len(e.set) == 0 {
		return "", agentUsageError(usage)
	}
	if e.set["machines"] && e.set["all-machines"] {
		return "", &exitError{2, errors.New("Give only one of --machines and --all-machines.")}
	}
	e.aliases = map[string]string{}
	for _, m := range models {
		alias, model, ok := strings.Cut(m, "=")
		if !ok || alias == "" {
			return "", &exitError{2, fmt.Errorf("Give --model as ALIAS=MODEL, not %q.", m)}
		}
		e.aliases[alias] = model
	}
	return q, nil
}

// apply puts the given flags on an account.
func (e accountEdit) apply(a *agent.AgentAccountDef) error {
	if e.set["provider"] {
		a.Provider = agent.AgentProvider(e.provider)
	}
	if e.set["login"] {
		a.Login = agent.AgentAccountLogin(e.login)
	}
	if e.set["secret-key"] {
		a.SecretKey = e.secretKey
	}
	if e.set["base-url"] {
		a.BaseURL = e.baseURL
	}
	if e.set["region"] {
		a.Region = e.region
	}
	if e.set["label"] {
		a.Label = e.label
	}
	switch {
	case e.allMachines:
		a.Machines = nil
	case e.set["machines"]:
		a.Machines = splitList(e.machines)
	}
	if len(e.aliases) > 0 {
		next := map[string]string{}
		for k, v := range a.Models {
			next[k] = v
		}
		for k, v := range e.aliases {
			if v == "" {
				delete(next, k)
			} else {
				next[k] = v
			}
		}
		a.Models = next
		if len(next) == 0 {
			a.Models = nil
		}
	}
	var err error
	a.Env, err = setEnvRows(a.Env, e.env, e.envSecret, e.unsetEnv)
	return err
}

// saveAccount reads the account, applies the edit and writes it. A conflict gives one more try.
func (c *cli) saveAccount(ctx context.Context, d daemonClient, id string, edit accountEdit) (saved agent.AgentAccountView, created bool, err error) {
	for try := 0; ; try++ {
		var cur agent.AgentAccountView
		created = false
		switch err := d.call(ctx, http.MethodGet, accountPath(id), nil, &cur); {
		case isNotFound(err):
			created = true
		case err != nil:
			return saved, false, agentErr(err)
		}
		def := cur.Def
		if created {
			def = agentaccount.NewDef(id)
		}
		if err := edit.apply(&def); err != nil {
			return saved, false, err
		}
		saved = agent.AgentAccountView{}
		err := d.call(ctx, http.MethodPut, accountPath(id), def, &saved)
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusConflict && try == 0 {
			continue
		}
		if err != nil {
			return saved, false, agentErr(err)
		}
		return saved, created, nil
	}
}

// printSavedAccount prints the result of a write, and each secret that has no value.
func (c *cli) printSavedAccount(id string, created bool, envSecret []string, saved agent.AgentAccountView) {
	verb := "saved"
	if created {
		verb = "created"
	}
	fmt.Fprintf(c.out, "Account %s %s.\n", id, verb)
	keys := slices.Clone(envSecret)
	if saved.Def.SecretKey != "" {
		keys = append(keys, saved.Def.SecretKey)
	}
	for _, k := range slices.Compact(slices.Sorted(slices.Values(keys))) {
		if c.secretState(saved, k) == "missing" {
			fmt.Fprintf(c.out, "Set the value of %s: oversire agent secret set %s --account %s\n", k, k, id)
		}
	}
}

func (c *cli) accountRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent account rm", flag.ContinueOnError)
	words, err := parseMixed(fs, args, accountRmLine)
	if err != nil {
		return err
	}
	q, err := oneName(words, accountRmLine)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	id, err := c.resolveAccount(ctx, d, q, false)
	if err != nil {
		return agentErr(err)
	}
	if err := d.call(ctx, http.MethodDelete, accountPath(id), nil, nil); err != nil {
		return agentErr(err)
	}
	fmt.Fprintf(c.out, "Account %s removed.\n", id)
	return nil
}

func (c *cli) accountCheck(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent account check", flag.ContinueOnError)
	machine := fs.String("machine", "", "the machine that reads the account")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	words, err := parseMixed(fs, args, accountCheckLine)
	if err != nil {
		return err
	}
	q, err := oneName(words, accountCheckLine)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	id, err := c.resolveAccount(ctx, d, q, false)
	if err != nil {
		return agentErr(err)
	}
	d.http = &http.Client{Timeout: accountCheckWait}
	var raw json.RawMessage
	if err := d.call(ctx, http.MethodPost, accountPath(id)+"/check", agent.AgentAccountCheckRequest{Machine: *machine}, &raw); err != nil {
		return agentErr(err)
	}
	var res agent.AgentAccountCheck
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
		text := "no answer"
		if e := res.Error; e != nil {
			text = strings.TrimSuffix(e.Code+": "+e.Message, ": ")
		}
		return fmt.Errorf("The check of account %s on %s failed: %s", id, res.Machine, text)
	}
	fmt.Fprintf(c.out, "Account %s on %s is ok.\n", id, res.Machine)
	if res.Observed != nil {
		c.limitsPrinter().account(*res.Observed, false)
	}
	return nil
}
