// Package wire holds the Go types of the OverSire wire contract (contract/schema).
package wire

import (
	"encoding/json"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

type (
	AccountID = vendors.AccountID
	PersonRef = vendors.PersonRef
	RepoRef   = vendors.RepoRef
	RunRef    = checks.RunRef
	JobRef    = checks.JobRef
)

// PersonDetail is one person, joined from trackers, code hosts and machines.
type PersonDetail struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Login    string   `json:"login,omitempty"`
	Email    string   `json:"email,omitempty"`
	Sources  []string `json:"sources,omitempty"`
	Machines []string `json:"machines,omitempty"`
}

// ChangeRef is a pull request or a merge request.
type ChangeRef struct {
	Repo   RepoRef `json:"repo"`
	Number int     `json:"number"`
	URL    string  `json:"url"`
}

func ChangeSubject(r ChangeRef) SubjectRef {
	b, _ := json.Marshal(r)
	return SubjectRef{Kind: "change", Ref: b}
}

func RunSubject(r RunRef) SubjectRef {
	b, _ := json.Marshal(r)
	return SubjectRef{Kind: "run", Ref: b}
}
