// Package wire holds the Go types of the OverSire wire contract (contract/schema).
package wire

import (
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/vendors"
)

type (
	AccountID = vendors.AccountID
	PersonRef = vendors.PersonRef
	RepoRef   = vendors.RepoRef
	RunRef    = checks.RunRef
	JobRef    = checks.JobRef
	// PersonDetail is one person, joined from trackers, code hosts and machines.
	PersonDetail = vendors.PersonDetail
)

// ChangeRef is a pull request or a merge request.
type ChangeRef = code.ChangeRef

var ChangeSubject = code.ChangeSubject

var RunSubject = checks.RunSubject
