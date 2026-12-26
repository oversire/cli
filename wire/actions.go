package wire

import (
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/tracker/source"
)

// The writes to a tracker, a code host and a CI. Contract: actions.json.

type (
	// ItemPatch is a write to a tracker item (actions.json). internal/tracker/source holds it and the relations.
	ItemPatch     = source.ItemPatch
	ItemRelation  = source.ItemRelation
	RelationPatch = source.RelationPatch
)

const (
	RelBlockedBy = source.RelBlockedBy
	RelBlocks    = source.RelBlocks
)

type (
	ChangeActionType = code.ChangeActionType
	ChangeAction     = code.ChangeAction
)

const (
	ChangeApprove        = code.ChangeApprove
	ChangeRequestChanges = code.ChangeRequestChanges
	ChangeComment        = code.ChangeComment
	ChangeMerge          = code.ChangeMerge
	ChangeClose          = code.ChangeClose
)

type RunAction = checks.RunAction
