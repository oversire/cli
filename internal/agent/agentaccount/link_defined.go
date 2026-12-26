package agentaccount

import (
	"slices"

	"github.com/oversire/cli/internal/agent"
)

// LinkDefined gives the defined account of each observed account, by the id of the observed account.
// An account that links to nothing is not in the map. The rules, in order:
//  1. A secret origin of scope account links to its account.
//  2. A secret origin of scope shared links to the account of that agent.
//  3. A login origin links to the one subscription account of the same harness that runs on the machine of the origin.
//     Two accounts that match give no link, and so do logins that match different accounts.
func LinkDefined(defs []agent.AgentAccountDef, agents []agent.AgentDef, observed []agent.AgentAccount) map[string]string {
	ids := map[string]bool{}
	for _, d := range defs {
		ids[d.ID] = true
	}
	accountOf := map[string]string{}
	for _, a := range agents {
		if ids[a.Account] {
			accountOf[a.Name] = a.Account
		}
	}
	out := map[string]string{}
	for _, o := range observed {
		if id := linkOne(defs, ids, accountOf, o); id != "" {
			out[o.ID] = id
		}
	}
	return out
}

func linkOne(defs []agent.AgentAccountDef, ids map[string]bool, accountOf map[string]string, o agent.AgentAccount) string {
	for _, org := range o.Origins {
		if org.Kind == agent.OriginSecret && org.Scope == agent.AgentSecretAccount && ids[org.Agent] {
			return org.Agent
		}
	}
	for _, org := range o.Origins {
		if org.Kind == agent.OriginSecret && org.Scope == agent.AgentSecretShared && accountOf[org.Agent] != "" {
			return accountOf[org.Agent]
		}
	}
	return loginLink(defs, o)
}

// loginLink gives the one subscription account of the logins of o, or "".
func loginLink(defs []agent.AgentAccountDef, o agent.AgentAccount) string {
	var found []string
	for _, org := range o.Origins {
		if org.Kind != agent.OriginLogin {
			continue
		}
		var match []string
		for _, d := range defs {
			if d.Login == agent.AccountLoginSubscription && d.Harness == o.Harness && d.UsableOn(org.Machine) {
				match = append(match, d.ID)
			}
		}
		if len(match) != 1 {
			return ""
		}
		if !slices.Contains(found, match[0]) {
			found = append(found, match[0])
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return ""
}
