package wire

import (
	"github.com/oversire/cli/internal/tracker/enhance"
	"github.com/oversire/cli/internal/tracker/work"
)

// The intake list, which internal/tracker/work holds, and the view of an Enhance.
type (
	IntakeRow       = work.IntakeRow
	IntakeList      = work.IntakeList
	AskedSession    = enhance.AskedSession
	EnhanceResult   = enhance.Result
	EnhanceRelation = enhance.Relation
	EnhanceChange   = enhance.Change
	EnhanceView     = enhance.View
)
