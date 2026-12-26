package wire

import (
	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/settings"
)

// The artifact types of artifact.json are in internal/artifact.
type (
	ArtifactCopyState        = art.ArtifactCopyState
	ArtifactCopy             = art.ArtifactCopy
	ArtifactRow              = art.ArtifactRow
	ArtifactsPage            = art.ArtifactsPage
	ArtifactsMachine         = art.ArtifactsMachine
	ArtifactVersion          = art.ArtifactVersion
	ArtifactDetail           = art.ArtifactDetail
	ArtifactExportFormat     = art.ArtifactExportFormat
	ArtifactExport           = art.ArtifactExport
	ArtifactShareScopeInfo   = art.ArtifactShareScopeInfo
	ArtifactShare            = art.ArtifactShare
	ArtifactShareNew         = art.ArtifactShareNew
	ArtifactSharesPage       = art.ArtifactSharesPage
	ArtifactPut              = art.ArtifactPut
	ArtifactFile             = art.ArtifactFile
	ArtifactReadStep         = art.ArtifactReadStep
	ArtifactNext             = art.ArtifactNext
	ArtifactAnswer           = art.ArtifactAnswer
	ArtifactDraft            = art.ArtifactDraft
	ArtifactNew              = art.ArtifactNew
	ArtifactInstall          = art.ArtifactInstall
	ArtifactSettings         = art.ArtifactSettings
	ArtifactCreated          = art.ArtifactCreated
	ArtifactTargets          = art.ArtifactTargets
	ArtifactLink             = art.ArtifactLink
	ArtifactPending          = art.ArtifactPending
	ArtifactMove             = art.ArtifactMove
	ArtifactMoveResult       = art.ArtifactMoveResult
	ArtifactPull             = art.ArtifactPull
	ArtifactTickets          = art.ArtifactTickets
	ArtifactCommentNew       = art.ArtifactCommentNew
	ArtifactCommentReply     = art.ArtifactCommentReply
	ArtifactSessionState     = art.ArtifactSessionState
	ArtifactSession          = art.ArtifactSession
	ArtifactSessionLink      = art.ArtifactSessionLink
	ArtifactSessionLinkEntry = art.ArtifactSessionLinkEntry
	ArtifactSessionPage      = art.ArtifactSessionPage
	ArtifactSessionSet       = art.ArtifactSessionSet
	ArtifactLinkNote         = art.ArtifactLinkNote
	ArtifactDelivery         = art.ArtifactDelivery
	ArtifactFeedback         = art.ArtifactFeedback
	ArtifactFeedbackPage     = art.ArtifactFeedbackPage
	ArtifactFeedbackWait     = art.ArtifactFeedbackWait
)

const (
	ArtifactPublished         = art.ArtifactPublished
	ArtifactWaiting           = art.ArtifactWaiting
	ArtifactRefused           = art.ArtifactRefused
	ArtifactFailed            = art.ArtifactFailed
	ArtifactExportPDF         = art.ArtifactExportPDF
	ArtifactExportPNG         = art.ArtifactExportPNG
	ArtifactExportHTML        = art.ArtifactExportHTML
	ArtifactExportMD          = art.ArtifactExportMD
	ArtifactExportDOCX        = art.ArtifactExportDOCX
	ArtifactShareScopeTailnet = art.ArtifactShareScopeTailnet
	ArtifactShareScopePublic  = art.ArtifactShareScopePublic
	ArtifactSessionLive       = art.ArtifactSessionLive
	ArtifactSessionQueued     = art.ArtifactSessionQueued
	ArtifactSessionBroken     = art.ArtifactSessionBroken
	ArtifactSessionNone       = art.ArtifactSessionNone
	ArtifactLinkLinked        = art.ArtifactLinkLinked
	ArtifactLinkSame          = art.ArtifactLinkSame
	ArtifactLinkOther         = art.ArtifactLinkOther
	ArtifactLinkNone          = art.ArtifactLinkNone
	ArtifactDeliveryQueued    = art.ArtifactDeliveryQueued
	ArtifactDeliveryReserved  = art.ArtifactDeliveryReserved
	ArtifactDeliverySending   = art.ArtifactDeliverySending
	ArtifactDeliveryDone      = art.ArtifactDeliveryDone
	ArtifactPathWait          = art.ArtifactPathWait
	ArtifactPathRuntime       = art.ArtifactPathRuntime
	ArtifactPathPlugin        = art.ArtifactPathPlugin
	ArtifactPathStop          = art.ArtifactPathStop
	ArtifactPathPrompt        = art.ArtifactPathPrompt
)

var (
	ArtifactKinds       = art.ArtifactKinds
	CheckAccountName    = settings.CheckAccountName
	ParseArtifactTarget = settings.ParseArtifactTarget
)
