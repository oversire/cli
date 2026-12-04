package wire

// ProjectLinks is the data of the app calls project.links and project.setLinks: the Links card of a project.
type ProjectLinks struct {
	Project        string   `json:"project"`
	Github         []string `json:"github"` // each an org or owner/repo
	Root           string   `json:"root,omitempty"`
	BranchTemplate string   `json:"branchTemplate,omitempty"`
	Missing        []string `json:"missing"` // repos of the workspace folder that no link covers
}
