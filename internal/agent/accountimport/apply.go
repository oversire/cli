package accountimport

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/agent"
)

// Error is a failed call to the daemon. Status 0: the daemon did not answer.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

// Home makes the calls that change accounts, secrets and agents. The routes of the daemon do the checks and write the events.
type Home interface {
	Do(ctx context.Context, method, path string, in, out any) error
}

func notFound(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Status == statusNotFound
}

func accountPath(id string) string { return "/v1/agent-accounts/" + url.PathEscape(id) }

// Apply writes the plan. For each account it sets the account, each secret, then each agent.
// A script that fails does not stop the others. Apply changes no script. A secret value goes only in the body of the secret call.
func Apply(ctx context.Context, plan agent.AgentAccountImportPlan, vals Values, home Home) (agent.AgentAccountImportResult, error) {
	res := agent.AgentAccountImportResult{Plan: plan, Accounts: []string{}, Agents: []string{}, Secrets: []string{}, Failed: []agent.ImportFailure{}}
	for _, s := range plan.Scripts {
		if s.Skipped != "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		v := vals.For(s.Script)
		fail := func(err error) {
			res.Failed = append(res.Failed, agent.ImportFailure{Script: s.Script, Error: scrub(err.Error(), v, s)})
		}
		if v == nil {
			fail(errors.New("The script has no values. Scan again.")) //nolint:staticcheck // a person reads the text
			continue
		}
		def := defOf(s, v)
		var cur agent.AgentAccountView
		switch err := home.Do(ctx, "GET", accountPath(s.Account), nil, &cur); {
		case err == nil:
			def.Label, def.Machines = cur.Def.Label, cur.Def.Machines
		case !notFound(err):
			fail(err)
			continue
		}
		if err := home.Do(ctx, "PUT", accountPath(s.Account), def, nil); err != nil {
			fail(err)
			continue
		}
		res.Accounts = append(res.Accounts, s.Account)
		if err := setSecrets(ctx, home, s, v, &res); err != nil {
			fail(err)
			continue
		}
		for _, name := range agentNames(s) {
			if err := putAgent(ctx, home, s, name); err != nil {
				fail(err)
				continue
			}
			res.Agents = append(res.Agents, name)
		}
	}
	return res, nil
}

func setSecrets(ctx context.Context, home Home, s agent.ImportScript, vals map[string]string, res *agent.AgentAccountImportResult) error {
	keys := slices.Clone(s.SecretEnvKeys)
	if s.SecretKey != "" && !slices.Contains(keys, s.SecretKey) {
		keys = append(keys, s.SecretKey)
	}
	for _, k := range keys {
		value := vals[k]
		if value == "" {
			return fmt.Errorf("The script has no value for %s.", k) //nolint:staticcheck // a person reads the text
		}
		p := "/v1/agent-secrets/" + agent.AgentSecretAccount + "/" + url.PathEscape(s.Account) + "/" + url.PathEscape(k)
		if err := home.Do(ctx, "PUT", p, agent.AgentSecretSet{Value: value}, nil); err != nil {
			return err
		}
		res.Secrets = append(res.Secrets, agent.AgentSecretAccount+"/"+s.Account+"/"+k)
	}
	return nil
}

func agentNames(s agent.ImportScript) []string {
	names := slices.Clone(s.UsedBy)
	if s.Agent != "" && !slices.Contains(names, s.Agent) {
		names = append(names, s.Agent)
	}
	return names
}

// putAgent gives the account to an agent. A new agent has the harness and the account. An agent that exists
// and ran the script goes back to the derived command.
func putAgent(ctx context.Context, home Home, s agent.ImportScript, name string) error {
	harness, _, _ := strings.Cut(s.Account, ":")
	path := "/v1/agents/" + url.PathEscape(name)
	var cur agent.AgentView
	def := agent.AgentDef{Name: name, CLI: harness, Env: []agent.AgentEnvVar{}}
	switch err := home.Do(ctx, "GET", path, nil, &cur); {
	case err == nil:
		def = cur.Def
	case !notFound(err):
		return err
	}
	def.Account = s.Account
	if def.CLI == "" {
		def.CLI = harness
	}
	if w := firstWord(def.Command); w != "" && (filepath.Base(w) == s.Script || w == s.Path) {
		fromScript(&def, harness)
	}
	return home.Do(ctx, "PUT", path, def, nil)
}

// commandFields are the words of a saved command that have a field of the agent.
type commandFields struct {
	mode          agent.AgentMode
	model, effort string
	extra         []string
}

// take reads the first words and gives their count.
func (f *commandFields) take(harness string, words []string) int {
	w := words[0]
	switch {
	case w == "-n" && len(words) > 1 && words[1] == "{name}":
		return 2
	case w == "--model" && len(words) > 1:
		f.model = words[1]
		return 2
	case w == "--effort" && len(words) > 1:
		f.effort = words[1]
		return 2
	}
	for _, m := range []agent.AgentMode{agent.ModeSkip, agent.ModePlan, agent.ModeAcceptEdits, agent.ModeAsk} {
		flags, ok := agent.ModeFlags(harness, m)
		if ok && f.mode == "" && len(flags) <= len(words) && slices.Equal(flags, words[:len(flags)]) {
			f.mode = m
			return len(flags)
		}
	}
	f.extra = append(f.extra, w)
	return 1
}

// fromScript removes the script from the saved command of the agent. It moves the words that it knows to the fields
// of the agent and clears the command. Else it keeps the command with the harness in place of the script.
func fromScript(d *agent.AgentDef, harness string) {
	words := strings.Fields(d.Command)[1:]
	var f commandFields
	for i := 0; i < len(words); {
		i += f.take(harness, words[i:])
	}
	flags := append(slices.Clone(d.Flags), f.extra...)
	if len(agent.FlagProblems(flags)) > 0 {
		d.Command = strings.Join(append([]string{harness}, words...), " ")
		return
	}
	d.Command, d.Flags = "", flags
	if d.Mode == "" {
		d.Mode = f.mode
	}
	if d.Model == "" {
		d.Model = f.model
	}
	if d.Effort == "" {
		d.Effort = f.effort
	}
}

// scrub removes each secret value of the script from a text.
func scrub(text string, vals map[string]string, s agent.ImportScript) string {
	for _, k := range append(slices.Clone(s.SecretEnvKeys), s.SecretKey) {
		if v := vals[k]; v != "" {
			text = strings.ReplaceAll(text, v, "«value»")
		}
	}
	return text
}
