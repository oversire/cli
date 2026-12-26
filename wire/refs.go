// Package wire holds the Go types of the OverSire wire contract (contract/schema).
package wire

import (
	"encoding/json"

	"github.com/oversire/cli/internal/vendors"
)

type (
	AccountID = vendors.AccountID
	PersonRef = vendors.PersonRef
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

type RepoRef struct {
	Account AccountID `json:"account"`
	Path    string    `json:"path"` // "org/repo"
	URL     string    `json:"url"`
}

// ChangeRef is a pull request or a merge request.
type ChangeRef struct {
	Repo   RepoRef `json:"repo"`
	Number int     `json:"number"`
	URL    string  `json:"url"`
}

type RunRef struct {
	Account AccountID `json:"account"`
	Repo    *RepoRef  `json:"repo,omitempty"`
	ID      string    `json:"id"`
	Attempt int       `json:"attempt"`
}

type JobRef struct {
	Run RunRef `json:"run"`
	ID  string `json:"id"`
}

func ChangeSubject(r ChangeRef) SubjectRef {
	b, _ := json.Marshal(r)
	return SubjectRef{Kind: "change", Ref: b}
}

func RunSubject(r RunRef) SubjectRef {
	b, _ := json.Marshal(r)
	return SubjectRef{Kind: "run", Ref: b}
}
