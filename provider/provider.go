// Package provider holds the seams of a tracker, a code host and a CI: each is an alias of its new package. internal/vendors holds the registry of the
// vendors. internal/adapter holds the GitHub and Plane adapters. Each other tracker adapter is a package below this one.
package provider

import (
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/vendors"
)

type (
	// Provider is one login at one vendor.
	Provider   = vendors.Adapter
	Cursor     = vendors.Cursor
	Identity   = vendors.Identity
	PollPolicy = vendors.PollPolicy
	EventPage  = vendors.EventPage
)

var (
	WithUser = vendors.WithUser
	IsUser   = vendors.IsUser
)

// The seam of a code host. internal/code holds it.
type (
	CodeHost           = code.CodeHost
	Repo               = code.Repo
	ChangeFilter       = code.ChangeFilter
	ChangeAuthor       = code.ChangeAuthor
	ChangeLabel        = code.ChangeLabel
	ChangeRequest      = code.ChangeRequest
	ChangeFile         = code.ChangeFile
	ChangeDraft        = code.ChangeDraft
	CommitFileReader   = code.CommitFileReader
	OwnerLister        = code.OwnerLister
	BranchDeleter      = code.BranchDeleter
	ChangeOpener       = code.ChangeOpener
	ChangeSearcher     = code.ChangeSearcher
	CollaboratorLister = code.CollaboratorLister
	ChangeFilesReader  = code.ChangeFilesReader
	CommitChecker      = checks.CommitChecker

	RepoWebhook        = vendors.RepoWebhook
	RepoWebhookSpec    = vendors.RepoWebhookSpec
	RepoWebhookManager = vendors.RepoWebhookManager
)
