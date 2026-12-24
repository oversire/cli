package accountimport

import (
	"context"
	"fmt"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/wire"
)

var args = []action.Arg{
	{Name: "from", Type: action.Strings, Help: "The wrapper scripts to read. Empty: all scripts in ~/.local/bin that set agent env."},
	{Name: "agents", Type: action.Bool, Help: "Also make an agent for each script."},
	{Name: "names", Type: action.Object, Help: "Script name to account id, to rename an account."},
	{Name: "agentNames", Type: action.Object, Help: "Script name to agent name, to rename an agent."},
}

// Actions gives the actions of the import. They read the scripts of the machine of this daemon.
func (r *Routes) Actions() []action.Spec {
	return []action.Spec{
		{ID: "account.importScan", Title: "Scan wrapper scripts", Help: "Reads the wrapper scripts and shows the accounts and agents that an import would make. It writes nothing and shows env keys, never a value.",
			Kind: action.Read, Command: "agent account import", Args: args, HostOnly: true, Run: r.scanAction},
		{ID: "account.import", Title: "Import wrapper scripts", Help: "Reads the wrapper scripts and makes the accounts and the agents. The secrets go to the home daemon. The scripts stay as they are.",
			Kind: action.Settings, Command: "agent account import", Args: args, HostOnly: true, HumanOnly: true, Run: r.importAction},
	}
}

// read runs the request of a call.
func (r *Routes) read(ctx context.Context, call action.Call, dryRun bool) (wire.AgentAccountImportResult, error) {
	var in wire.AgentAccountImportRequest
	if err := call.Decode(&in); err != nil {
		return wire.AgentAccountImportResult{}, err
	}
	in.DryRun = dryRun
	return r.run(ctx, in)
}

func (r *Routes) scanAction(ctx context.Context, call action.Call) (action.Answer, error) {
	res, err := r.read(ctx, call, true)
	if err != nil {
		return action.Answer{}, err
	}
	n := len(res.Plan.Scripts)
	return action.Answer{Summary: fmt.Sprintf("%s found.", count(n, "script")), Data: res.Plan}, nil
}

func (r *Routes) importAction(ctx context.Context, call action.Call) (action.Answer, error) {
	res, err := r.read(ctx, call, false)
	if err != nil {
		return action.Answer{}, err
	}
	text := fmt.Sprintf("Imported %s, %s and %s.", count(len(res.Accounts), "account"), count(len(res.Agents), "agent"), count(len(res.Secrets), "secret"))
	if len(res.Failed) > 0 {
		var failed []string
		for _, f := range res.Failed {
			failed = append(failed, f.Script+" ("+f.Error+")")
		}
		text += " Failed: " + strings.Join(failed, ", ") + "."
	}
	return action.Answer{Summary: text, Data: res}, nil
}

func count(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return fmt.Sprintf("%d %s", n, word)
}
