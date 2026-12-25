package wire

import "github.com/oversire/cli/internal/settings"

type ProjectLinks = settings.ProjectLinks

// ProjectRunbooks is the data of the actions project.runbooks and project.setRunbooks: the runbooks of a project.
type ProjectRunbooks struct {
	Project string `json:"project"`
	Plan    string `json:"plan,omitempty"`  // the runbook that plans an item
	Ship    string `json:"ship,omitempty"`  // the runbook that ships an item
	NoSpec  string `json:"noSpec"`          // plan: an item with no spec is planned first; hold: it waits
	Agent   string `json:"agent,omitempty"` // the agent of one session
}
