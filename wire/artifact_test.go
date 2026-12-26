package wire

import (
	"testing"
)

func TestArtifactFixtures(t *testing.T) {
	roundTrip[ArtifactRow](t, "artifact-row")
	roundTrip[ArtifactsPage](t, "artifacts-page")
	roundTrip[ArtifactDetail](t, "artifact-detail")
	roundTrip[ArtifactExport](t, "artifact-export")
	roundTrip[ArtifactShare](t, "artifact-share")
	roundTrip[ArtifactShareNew](t, "artifact-share-new")
	roundTrip[ArtifactSharesPage](t, "artifact-shares-page")
	roundTrip[ArtifactPut](t, "artifact-put")
	roundTrip[ArtifactAnswer](t, "artifact-answer")
	roundTrip[ArtifactTargets](t, "artifact-targets")
	roundTrip[ArtifactLink](t, "artifact-link")
	roundTrip[ArtifactPending](t, "artifact-pending")
	roundTrip[SessionAccount](t, "session-account")
	roundTrip[ArtifactMove](t, "artifact-move")
	roundTrip[ArtifactMoveResult](t, "artifact-move-result")
	roundTrip[ArtifactPull](t, "artifact-pull")
	roundTrip[ArtifactTickets](t, "artifact-tickets")
	roundTrip[ArtifactNew](t, "artifact-new")
	roundTrip[ArtifactCreated](t, "artifact-created")
	roundTrip[ArtifactSessionPage](t, "artifact-session-page")
	roundTrip[ArtifactSessionSet](t, "artifact-session-set")
	roundTrip[ArtifactFeedback](t, "artifact-feedback")
	roundTrip[ArtifactFeedbackPage](t, "artifact-feedback-page")
	roundTrip[ArtifactFeedbackWait](t, "artifact-feedback-wait")
}
