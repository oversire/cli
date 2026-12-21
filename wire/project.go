package wire

// ProjectLinks is the data of the app calls project.links and project.setLinks: the Links card of a project.
type ProjectLinks struct {
	Project        string   `json:"project"`
	Github         []string `json:"github"` // each an org or owner/repo
	Root           string   `json:"root,omitempty"`
	BranchTemplate string   `json:"branchTemplate,omitempty"`
	Missing        []string `json:"missing"` // repos of the workspace folder that no link covers
}

// ProjectRunbooks is the data of the app calls project.runbooks and project.setRunbooks: the runbooks of a project.
type ProjectRunbooks struct {
	Project string `json:"project"`
	Plan    string `json:"plan,omitempty"`  // the runbook that plans an item
	Ship    string `json:"ship,omitempty"`  // the runbook that ships an item
	NoSpec  string `json:"noSpec"`          // plan: an item with no spec is planned first; hold: it waits
	Agent   string `json:"agent,omitempty"` // the agent of one session
}
