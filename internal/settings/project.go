package settings

import "encoding/json"

// Project is one tracked project, for the functions that read its settings.
type Project struct{ Account, ID, Identifier string }

// StoreKey is the key of projects.orca.roots.
func (p Project) StoreKey() string { return p.Account + "/" + p.ID }

type MergeMethod string

const (
	MethodMerge  MergeMethod = "merge"
	MethodRebase MergeMethod = "rebase"
	MethodSquash MergeMethod = "squash"
)

// ProjectLinks is the data of the actions project.links and project.setLinks: the Links card of a project.
type ProjectLinks struct {
	Project        string   `json:"project"`
	Github         []string `json:"github"` // each an org or owner/repo
	Root           string   `json:"root,omitempty"`
	BranchTemplate string   `json:"branchTemplate,omitempty"`
	Missing        []string `json:"missing"` // repos of the workspace folder that no link covers
}

// ProjectReview is the data of the action project.review and the args of project.setReview.
type ProjectReview struct {
	Project    string              `json:"project"`
	Mode       string              `json:"mode"`      // auto, local or pr
	Effective  string              `json:"effective"` // local, pr or unknown
	Detected   string              `json:"detected"`
	Root       string              `json:"root,omitempty"`
	Repos      []ProjectReviewRepo `json:"repos"`
	Merge      string              `json:"merge"` // squash, merge or rebase
	ShipMerges bool                `json:"shipMerges"`
	Cleanup    bool                `json:"cleanup"`
	Line       string              `json:"line"`
}

// UnmarshalJSON also reads landMerges, the old name of shipMerges, from an app before OVERSIRE-789.
func (r *ProjectReview) UnmarshalJSON(data []byte) error {
	type plain ProjectReview
	var v struct {
		plain
		ShipMerges *bool `json:"shipMerges"`
		LandMerges *bool `json:"landMerges"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*r = ProjectReview(v.plain)
	switch {
	case v.ShipMerges != nil:
		r.ShipMerges = *v.ShipMerges
	case v.LandMerges != nil:
		r.ShipMerges = *v.LandMerges
	}
	return nil
}

// ProjectReviewRepo is one repo of the workspace folder of a project.
type ProjectReviewRepo struct {
	Folder        string `json:"folder"`
	Repo          string `json:"repo,omitempty"`
	Base          string `json:"base,omitempty"`
	GithubDefault string `json:"githubDefault,omitempty"`
}
