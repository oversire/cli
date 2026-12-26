package store

import "github.com/oversire/cli/internal/flow/automation"

// NewAdopter keeps the old name of automation.NewAdopter for the tests of the old tree (OVERSIRE-1442).
var NewAdopter = automation.NewAdopter
