package accountimport

import (
	"errors"
	"net/http"
	"os"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxBody = 64 << 10

// Routes serves POST /v1/agent-accounts/import. It runs on the daemon of the caller, because the scripts are on that machine.
type Routes struct {
	home Home
	dir  func() (string, error)
}

// NewRoutes makes the routes. home makes the calls to the routes of the accounts, the secrets and the agents of this daemon.
func NewRoutes(home Home) *Routes { return &Routes{home: home, dir: os.UserHomeDir} }

func (r *Routes) Routes() []server.Route {
	return []server.Route{{Pattern: "POST /v1/agent-accounts/import", Access: server.LoopbackOnly, Handle: r.handle}}
}

// handle answers the plan for a dry run, to each caller. Else it needs a person and answers the result.
func (r *Routes) handle(w http.ResponseWriter, req *http.Request) {
	var in wire.AgentAccountImportRequest
	if !server.Decode(w, req, maxBody, "bad json: ", &in) {
		return
	}
	if !in.DryRun && req.Header.Get(server.AgentHeader) != "" {
		server.WriteError(w, http.StatusForbidden, "only a person imports the wrapper scripts. A dry run is free")
		return
	}
	home, err := r.dir()
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, "The home folder is not known.")
		return
	}
	scan := Input{From: in.From, Home: home, Agents: in.Agents, Names: in.Names, AgentNames: in.AgentNames, Commands: map[string]string{}}
	var agents wire.AgentList
	var accounts wire.AgentAccountsPage
	aerr := r.home.Do(req.Context(), http.MethodGet, "/v1/agents", nil, &agents)
	berr := r.home.Do(req.Context(), http.MethodGet, "/v1/agent-accounts", nil, &accounts)
	if err := errors.Join(aerr, berr); err != nil && !in.DryRun {
		fail(w, firstErr(aerr, berr))
		return
	}
	for _, a := range agents.Agents {
		if a.Def.Command != "" {
			scan.Commands[a.Def.Name] = a.Def.Command
		}
	}
	for _, v := range accounts.Defined {
		scan.Defs = append(scan.Defs, v.Def)
	}
	plan, vals, err := Scan(req.Context(), scan)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	res := wire.AgentAccountImportResult{Plan: plan, Accounts: []string{}, Agents: []string{}, Secrets: []string{}, Failed: []wire.ImportFailure{}}
	if !in.DryRun {
		if res, err = Apply(req.Context(), plan, vals, r.home); err != nil {
			server.WriteError(w, http.StatusServiceUnavailable, "The import stopped.")
			return
		}
	}
	server.WriteJSON(w, http.StatusOK, res)
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func fail(w http.ResponseWriter, err error) {
	if e, ok := errors.AsType[*Error](err); ok && e.Status >= 400 && e.Status < 500 {
		server.WriteError(w, e.Status, e.Msg)
		return
	}
	server.WriteError(w, http.StatusBadGateway, err.Error())
}
