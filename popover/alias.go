// Package popover keeps the names of internal/notify/popover for the test of the old tree (OVERSIRE-1443).
package popover

import "github.com/oversire/cli/internal/notify/popover"

// The builder is in internal/notify/popover, and the route in internal/server.
type Sources = popover.Sources

var New = popover.NewBuilder
