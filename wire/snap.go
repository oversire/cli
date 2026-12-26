package wire

import (
	"github.com/oversire/cli/internal/flow/snap"
	"github.com/oversire/cli/internal/settings"
)

type SnapTarget = settings.SnapTarget

const (
	SnapToIntake  = settings.SnapToIntake
	SnapToAgent   = settings.SnapToAgent
	SnapToItem    = settings.SnapToItem
	SnapToSession = settings.SnapToSession
)

// The types of a screenshot basket are in internal/flow/snap.
type (
	SnapKind       = snap.SnapKind
	SnapState      = snap.SnapState
	SnapRect       = snap.SnapRect
	SnapMark       = snap.SnapMark
	SnapShot       = snap.SnapShot
	SnapBasket     = snap.SnapBasket
	SnapList       = snap.SnapList
	SnapAdded      = snap.SnapAdded
	SnapShotEdit   = snap.SnapShotEdit
	SnapSet        = snap.SnapSet
	SnapSend       = snap.SnapSend
	SnapSendResult = snap.SnapSendResult
)

const (
	SnapWindow     = snap.SnapWindow
	SnapArea       = snap.SnapArea
	SnapPaste      = snap.SnapPaste
	SnapOpen       = snap.SnapOpen
	SnapPartial    = snap.SnapPartial
	SnapSent       = snap.SnapSent
	SnapFromWindow = snap.SnapFromWindow
	SnapLastUsed   = snap.SnapLastUsed
	SnapPicked     = snap.SnapPicked
)
