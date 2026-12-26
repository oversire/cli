// Package provider holds the seams of a tracker, a code host and a CI. internal/vendors holds the registry of the
// vendors. Each adapter is a package below this one.
package provider

import "github.com/oversire/cli/internal/vendors"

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
