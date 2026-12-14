package accountimport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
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
	return ok && e.Status == http.StatusNotFound
}

func accountPath(id string) string { return "/v1/agent-accounts/" + url.PathEscape(id) }

// Apply writes the plan. For each account it sets the account, each secret, then each agent.
// A script that fails does not stop the others. Apply changes no script. A secret value goes only in the body of the secret call.
func Apply(ctx context.Context, plan wire.AgentAccountImportPlan, vals Values, home Home) (wire.AgentAccountImportResult, error) {
	res := wire.AgentAccountImportResult{Plan: plan, Accounts: []string{}, Agents: []string{}, Secrets: []string{}, Failed: []wire.ImportFailure{}}
	for _, s := range plan.Scripts {
		if s.Skipped != "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		v := vals.For(s.Script)
		fail := func(err error) {
			res.Failed = append(res.Failed, wire.ImportFailure{Script: s.Script, Error: scrub(err.Error(), v, s)})
		}
		if v == nil {
			fail(errors.New("The script has no values. Scan again."))
			continue
		}
		def := defOf(s, v)
		var cur wire.AgentAccountView
		switch err := home.Do(ctx, http.MethodGet, accountPath(s.Account), nil, &cur); {
		case err == nil:
			def.Label, def.Machines = cur.Def.Label, cur.Def.Machines
		case !notFound(err):
			fail(err)
			continue
		}
		if err := home.Do(ctx, http.MethodPut, accountPath(s.Account), def, nil); err != nil {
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

func setSecrets(ctx context.Context, home Home, s wire.ImportScript, vals map[string]string, res *wire.AgentAccountImportResult) error {
	keys := slices.Clone(s.SecretEnvKeys)
	if s.SecretKey != "" && !slices.Contains(keys, s.SecretKey) {
		keys = append(keys, s.SecretKey)
	}
	for _, k := range keys {
		value := vals[k]
		if value == "" {
			return fmt.Errorf("The script has no value for %s.", k)
		}
		p := "/v1/agent-secrets/" + wire.AgentSecretAccount + "/" + url.PathEscape(s.Account) + "/" + url.PathEscape(k)
		if err := home.Do(ctx, http.MethodPut, p, wire.AgentSecretSet{Value: value}, nil); err != nil {
			return err
		}
		res.Secrets = append(res.Secrets, wire.AgentSecretAccount+"/"+s.Account+"/"+k)
	}
	return nil
}

func agentNames(s wire.ImportScript) []string {
	names := slices.Clone(s.UsedBy)
	if s.Agent != "" && !slices.Contains(names, s.Agent) {
		names = append(names, s.Agent)
	}
	return names
}

// putAgent gives the account to an agent. A new agent has the harness and the account. An agent that exists
// and ran the script goes back to the derived command.
func putAgent(ctx context.Context, home Home, s wire.ImportScript, name string) error {
	harness, _, _ := strings.Cut(s.Account, ":")
	path := "/v1/agents/" + url.PathEscape(name)
	var cur wire.AgentView
	def := wire.AgentDef{Name: name, CLI: harness, Env: []wire.AgentEnvVar{}}
	switch err := home.Do(ctx, http.MethodGet, path, nil, &cur); {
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
	return home.Do(ctx, http.MethodPut, path, def, nil)
}

// fromScript removes the script from the saved command of the agent. It moves the words that it knows to the fields
// of the agent and clears the command. Else it keeps the command with the harness in place of the script.
func fromScript(d *wire.AgentDef, harness string) {
	words := strings.Fields(d.Command)[1:]
	var mode wire.AgentMode
	var model, effort string
	var extra []string
loop:
	for i := 0; i < len(words); {
		w := words[i]
		switch {
		case w == "-n" && i+1 < len(words) && words[i+1] == "{name}":
			i += 2
			continue
		case (w == "--model" || w == "--effort") && i+1 < len(words):
			if w == "--model" {
				model = words[i+1]
			} else {
				effort = words[i+1]
			}
			i += 2
			continue
		}
		for _, m := range []wire.AgentMode{wire.ModeSkip, wire.ModePlan, wire.ModeAcceptEdits, wire.ModeAsk} {
			flags, ok := wire.ModeFlags(harness, m)
			if ok && mode == "" && i+len(flags) <= len(words) && slices.Equal(flags, words[i:i+len(flags)]) {
				mode = m
				i += len(flags)
				continue loop
			}
		}
		extra = append(extra, w)
		i++
	}
	flags := append(slices.Clone(d.Flags), extra...)
	if len(wire.FlagProblems(flags)) > 0 {
		d.Command = strings.Join(append([]string{harness}, words...), " ")
		return
	}
	d.Command, d.Flags = "", flags
	if d.Mode == "" {
		d.Mode = mode
	}
	if d.Model == "" {
		d.Model = model
	}
	if d.Effort == "" {
		d.Effort = effort
	}
}

// scrub removes each secret value of the script from a text.
func scrub(text string, vals map[string]string, s wire.ImportScript) string {
	for _, k := range append(slices.Clone(s.SecretEnvKeys), s.SecretKey) {
		if v := vals[k]; v != "" {
			text = strings.ReplaceAll(text, v, "«value»")
		}
	}
	return text
}

// LoopHome calls the loopback API of this daemon. A member daemon forwards the routes to home.
type LoopHome struct {
	addr   func() string
	client *http.Client
}

// NewLoopHome makes the caller. addr gives host:port of the loopback listener.
func NewLoopHome(addr func() string) *LoopHome {
	return &LoopHome{addr: addr, client: &http.Client{Timeout: 30 * time.Second}}
}

func (h *LoopHome) Do(ctx context.Context, method, path string, in, out any) error {
	addr := h.addr()
	if addr == "" {
		return &Error{Status: http.StatusServiceUnavailable, Msg: "The daemon is not ready."}
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+addr+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return &Error{Msg: "The daemon does not answer."}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		msg := fmt.Sprintf("The daemon answered %d.", resp.StatusCode)
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return &Error{Status: resp.StatusCode, Msg: msg}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}
