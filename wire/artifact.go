package wire

import (
	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/settings"
)

// The artifact types of artifact.json are in internal/artifact.
type (
	ArtifactRow          = art.ArtifactRow
	ArtifactsPage        = art.ArtifactsPage
	ArtifactDetail       = art.ArtifactDetail
	ArtifactExportFormat = art.ArtifactExportFormat
	ArtifactExport       = art.ArtifactExport
	ArtifactShare        = art.ArtifactShare
	ArtifactShareNew     = art.ArtifactShareNew
	ArtifactSharesPage   = art.ArtifactSharesPage
	ArtifactPut          = art.ArtifactPut
	ArtifactNext         = art.ArtifactNext
	ArtifactAnswer       = art.ArtifactAnswer
	ArtifactNew          = art.ArtifactNew
	ArtifactInstall      = art.ArtifactInstall
	ArtifactSettings     = art.ArtifactSettings
	ArtifactCreated      = art.ArtifactCreated
	ArtifactTargets      = art.ArtifactTargets
	ArtifactLink         = art.ArtifactLink
	ArtifactPending      = art.ArtifactPending
	ArtifactMove         = art.ArtifactMove
	ArtifactMoveResult   = art.ArtifactMoveResult
	ArtifactPull         = art.ArtifactPull
	ArtifactTickets      = art.ArtifactTickets
	ArtifactCommentNew   = art.ArtifactCommentNew
	ArtifactCommentReply = art.ArtifactCommentReply
	ArtifactSession      = art.ArtifactSession
	ArtifactSessionLink  = art.ArtifactSessionLink
	ArtifactSessionPage  = art.ArtifactSessionPage
	ArtifactSessionSet   = art.ArtifactSessionSet
	ArtifactLinkNote     = art.ArtifactLinkNote
	ArtifactFeedback     = art.ArtifactFeedback
	ArtifactFeedbackPage = art.ArtifactFeedbackPage
	ArtifactFeedbackWait = art.ArtifactFeedbackWait
)

const (
	ArtifactExportPDF     = art.ArtifactExportPDF
	ArtifactSessionLive   = art.ArtifactSessionLive
	ArtifactSessionBroken = art.ArtifactSessionBroken
	ArtifactSessionNone   = art.ArtifactSessionNone
	ArtifactLinkLinked    = art.ArtifactLinkLinked
	ArtifactLinkOther     = art.ArtifactLinkOther
)

var (
	CheckAccountName    = settings.CheckAccountName
	ParseArtifactTarget = settings.ParseArtifactTarget
)
