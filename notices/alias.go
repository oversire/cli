// Package notices keeps the names of internal/notify/notices for the popover and the tests of the old tree
// (OVERSIRE-1435).
package notices

import notify "github.com/oversire/cli/internal/notify/notices"

// The desk and the buttons are in internal/notify/notices, and the routes in internal/server.
type (
	Button  = notify.Button
	Desk    = notify.Desk
	Item    = notify.Item
	Sources = notify.Sources
)

var (
	Act        = notify.Act
	ID         = notify.ID
	NewDesk    = notify.NewDesk
	RowButtons = notify.RowButtons
	RowRoute   = notify.RowRoute
	View       = notify.View
)
