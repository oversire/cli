// Package enhance keeps the old names of internal/tracker/enhance for the callers and the tests (OVERSIRE-1338).
package enhance

import "github.com/oversire/cli/internal/tracker/enhance"

type (
	ApplyEnhance = enhance.ApplyEnhance
	Enhance      = enhance.Enhance
	Options      = enhance.Options
	Session      = enhance.Session
)

var New = enhance.New
