package wire

import (
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
)

// The writes to a tracker, a code host and a CI. Contract: actions.json.

type (
	// ItemPatch is a write to a tracker item (actions.json). internal/tracker/source holds it and the relations.
	ItemPatch     = source.ItemPatch
	RelationKind  = source.RelationKind
	ItemRelation  = source.ItemRelation
	RelationPatch = source.RelationPatch
)

const (
	RelBlockedBy = source.RelBlockedBy
	RelBlocks    = source.RelBlocks
	RelRelatesTo = source.RelRelatesTo
	RelDuplicate = source.RelDuplicate
)

type MergeMethod = settings.MergeMethod

const (
	MethodMerge  = settings.MethodMerge
	MethodRebase = settings.MethodRebase
	MethodSquash = settings.MethodSquash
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

const (
	RunRerun       = checks.RunRerun
	RunRerunFailed = checks.RunRerunFailed
	RunCancel      = checks.RunCancel
)
