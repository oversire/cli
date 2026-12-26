// Package vendors has the names of internal/vendors that poll reads, until OVERSIRE-1352 is in main.
package vendors

import "github.com/oversire/cli/internal/vendors"

type (
	Options = vendors.Options
	Record  = vendors.Record
)

var (
	ErrNoToken  = vendors.ErrNoToken
	NewAccounts = vendors.NewAccounts
)
