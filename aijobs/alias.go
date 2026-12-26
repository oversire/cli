// Package aijobs has the old names of the AI jobs. The code is in internal/flow/aijobs.
package aijobs

import "github.com/oversire/cli/internal/flow/aijobs"

type (
	Cause    = aijobs.Cause
	Facts    = aijobs.Facts
	Findings = aijobs.Findings
	Hooks    = aijobs.Hooks
	Options  = aijobs.Options
	Record   = aijobs.Record
	Reply    = aijobs.Reply
	Runner   = aijobs.Runner
	Status   = aijobs.Status
	Step     = aijobs.Step
	World    = aijobs.World
)

var (
	NewCause    = aijobs.NewCause
	NewDigest   = aijobs.NewDigest
	NewFindings = aijobs.NewFindings
	NewRunner   = aijobs.NewRunner
	NewStatus   = aijobs.NewStatus
)
