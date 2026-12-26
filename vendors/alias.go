// Package vendors has the vendor desk and the vendor CLIs. The accounts are in internal/vendors.
package vendors

import "github.com/oversire/cli/internal/vendors"

type (
	Accounts = vendors.Accounts
	Record   = vendors.Record
	Options  = vendors.Options
	Plan     = vendors.Plan
)

const (
	Service    = vendors.Service
	FromDaemon = vendors.FromDaemon
)

var (
	ErrNoToken  = vendors.ErrNoToken
	NewAccounts = vendors.NewAccounts
)
