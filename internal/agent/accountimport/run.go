package accountimport

import (
	"cmp"
	"context"
	"errors"

	"github.com/oversire/cli/internal/agent"
)

// The HTTP status codes of an *Error. The module has no net/http.
const (
	statusBadRequest  = 400
	statusNotFound    = 404
	statusInternal    = 500
	statusBadGateway  = 502
	statusUnavailable = 503
)

// Importer imports the wrapper scripts of the machine of this daemon, because the scripts are on that machine.
type Importer struct {
	home     Home
	dir      func() (string, error)
	lookPath func(string) (string, error)
}

// NewImporter takes home, which makes the calls to the routes of the accounts, the secrets and the agents of this
// daemon. dir gives the home folder with the scripts. lookPath finds the program of an agent command.
func NewImporter(home Home, dir func() (string, error), lookPath func(string) (string, error)) *Importer {
	return &Importer{home: home, dir: dir, lookPath: lookPath}
}

// Run reads the scripts and, without DryRun, makes the records. Its error is an *Error.
func (i *Importer) Run(ctx context.Context, in agent.AgentAccountImportRequest) (agent.AgentAccountImportResult, error) {
	none := agent.AgentAccountImportResult{}
	home, err := i.dir()
	if err != nil {
		return none, &Error{Status: statusInternal, Msg: "The home folder is not known."}
	}
	scan := Input{From: in.From, Home: home, Agents: in.Agents, Names: in.Names, AgentNames: in.AgentNames,
		Commands: map[string]string{}, LookPath: i.lookPath}
	var agents agent.AgentList
	var accounts agent.AgentAccountsPage
	aerr := i.home.Do(ctx, "GET", "/v1/agents", nil, &agents)
	berr := i.home.Do(ctx, "GET", "/v1/agent-accounts", nil, &accounts)
	if err := cmp.Or(aerr, berr); err != nil && !in.DryRun {
		return none, upstream(err)
	}
	for _, a := range agents.Agents {
		if a.Def.Command != "" {
			scan.Commands[a.Def.Name] = a.Def.Command
		}
	}
	for _, v := range accounts.Defined {
		scan.Defs = append(scan.Defs, v.Def)
	}
	plan, vals, err := Scan(ctx, scan)
	if err != nil {
		return none, &Error{Status: statusBadRequest, Msg: err.Error()}
	}
	res := agent.AgentAccountImportResult{Plan: plan, Accounts: []string{}, Agents: []string{}, Secrets: []string{}, Failed: []agent.ImportFailure{}}
	if !in.DryRun {
		if res, err = Apply(ctx, plan, vals, i.home); err != nil {
			return none, &Error{Status: statusUnavailable, Msg: "The import stopped."}
		}
	}
	return res, nil
}

// upstream keeps a refusal of home. Each other error of a call to home is a bad gateway.
func upstream(err error) error {
	if e, ok := errors.AsType[*Error](err); ok && e.Status >= 400 && e.Status < 500 {
		return e
	}
	return &Error{Status: statusBadGateway, Msg: err.Error()}
}
