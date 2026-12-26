package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/accountimport"
	"github.com/oversire/cli/internal/core/app"
)

const maxImportBody = 64 << 10

type importRoutes struct{ imp *accountimport.Importer }

// AgentImportRoutes serves POST /v1/agent-accounts/import. It answers the plan for a dry run, to each caller. Else it
// needs a person and answers the result.
func AgentImportRoutes(imp *accountimport.Importer) []Route {
	return []Route{{Pattern: "POST /v1/agent-accounts/import", Access: LoopbackOnly, Handle: importRoutes{imp}.handle}}
}

func (rt importRoutes) handle(w http.ResponseWriter, req *http.Request) {
	var in agent.AgentAccountImportRequest
	if !Decode(w, req, maxImportBody, "bad json: ", &in) {
		return
	}
	if !in.DryRun && req.Header.Get(app.AgentHeader) != "" {
		WriteError(w, http.StatusForbidden, "only a person imports the wrapper scripts. A dry run is free")
		return
	}
	res, err := rt.imp.Run(req.Context(), in)
	if e, ok := errors.AsType[*accountimport.Error](err); ok {
		WriteError(w, e.Status, e.Msg)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

// AgentImportActions gives the actions of the import. They read the scripts of the machine of this daemon.
func AgentImportActions(imp *accountimport.Importer) []Action {
	a := importRoutes{imp}
	args := []ActionArg{
		{Name: "from", Type: ArgStrings, Help: "The wrapper scripts to read. Empty: all scripts in ~/.local/bin that set agent env."},
		{Name: "agents", Type: ArgBool, Help: "Also make an agent for each script."},
		{Name: "names", Type: ArgObject, Help: "Script name to account id, to rename an account."},
		{Name: "agentNames", Type: ArgObject, Help: "Script name to agent name, to rename an agent."},
	}
	return []Action{
		{ID: "account.importScan", Title: "Scan wrapper scripts", Help: "Reads the wrapper scripts and shows the accounts and agents that an import would make. It writes nothing and shows env keys, never a value.",
			Kind: ActionRead, Command: "agent account import", Args: args, HostOnly: true, Run: a.scanAction},
		{ID: "account.import", Title: "Import wrapper scripts", Help: "Reads the wrapper scripts and makes the accounts and the agents. The secrets go to the home daemon. The scripts stay as they are.",
			Kind: ActionSettings, Command: "agent account import", Args: args, HostOnly: true, HumanOnly: true, Run: a.importAction},
	}
}

// read runs the request of a call.
func (rt importRoutes) read(ctx context.Context, call Call, dryRun bool) (agent.AgentAccountImportResult, error) {
	var in agent.AgentAccountImportRequest
	if err := call.Decode(&in); err != nil {
		return agent.AgentAccountImportResult{}, err
	}
	in.DryRun = dryRun
	return rt.imp.Run(ctx, in)
}

func (rt importRoutes) scanAction(ctx context.Context, call Call) (Answer, error) {
	res, err := rt.read(ctx, call, true)
	if err != nil {
		return Answer{}, err
	}
	n := len(res.Plan.Scripts)
	return Answer{Summary: fmt.Sprintf("%d script%s found.", n, plural(n)), Data: res.Plan}, nil
}

func (rt importRoutes) importAction(ctx context.Context, call Call) (Answer, error) {
	res, err := rt.read(ctx, call, false)
	if err != nil {
		return Answer{}, err
	}
	accounts, agents, secrets := len(res.Accounts), len(res.Agents), len(res.Secrets)
	text := fmt.Sprintf("Imported %d account%s, %d agent%s and %d secret%s.",
		accounts, plural(accounts), agents, plural(agents), secrets, plural(secrets))
	if len(res.Failed) > 0 {
		var failed []string
		for _, f := range res.Failed {
			failed = append(failed, f.Script+" ("+f.Error+")")
		}
		text += " Failed: " + strings.Join(failed, ", ") + "."
	}
	return Answer{Summary: text, Data: res}, nil
}

// LoopHome calls the loopback API of this daemon, for the import. A member daemon forwards the routes to home.
type LoopHome struct {
	addr   func() string
	client *http.Client
}

// NewLoopHome makes the caller. addr gives host:port of the loopback listener.
func NewLoopHome(addr func() string) *LoopHome {
	return &LoopHome{addr: addr, client: &http.Client{Timeout: 30 * time.Second}}
}

// Do sends one call. A call that fails is an *accountimport.Error.
func (h *LoopHome) Do(ctx context.Context, method, path string, in, out any) error {
	addr := h.addr()
	if addr == "" {
		return &accountimport.Error{Status: http.StatusServiceUnavailable, Msg: "The daemon is not ready."}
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
		return &accountimport.Error{Msg: "The daemon does not answer."}
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		msg := fmt.Sprintf("The daemon answered %d.", resp.StatusCode)
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return &accountimport.Error{Status: resp.StatusCode, Msg: msg}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}
