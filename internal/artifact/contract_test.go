package artifact_test

import (
	"testing"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestArtifactFixtures(t *testing.T) {
	contracttest.RoundTrip[artifact.ArtifactRow](t, "artifact-row")
	contracttest.RoundTrip[artifact.ArtifactsPage](t, "artifacts-page")
	contracttest.RoundTrip[artifact.ArtifactDetail](t, "artifact-detail")
	contracttest.RoundTrip[artifact.ArtifactExport](t, "artifact-export")
	contracttest.RoundTrip[artifact.ArtifactShare](t, "artifact-share")
	contracttest.RoundTrip[artifact.ArtifactShareNew](t, "artifact-share-new")
	contracttest.RoundTrip[artifact.ArtifactSharesPage](t, "artifact-shares-page")
	contracttest.RoundTrip[artifact.ArtifactPut](t, "artifact-put")
	contracttest.RoundTrip[artifact.ArtifactAnswer](t, "artifact-answer")
	contracttest.RoundTrip[artifact.ArtifactTargets](t, "artifact-targets")
	contracttest.RoundTrip[artifact.ArtifactLink](t, "artifact-link")
	contracttest.RoundTrip[artifact.ArtifactPending](t, "artifact-pending")
	contracttest.RoundTrip[artifact.ArtifactMove](t, "artifact-move")
	contracttest.RoundTrip[artifact.ArtifactMoveResult](t, "artifact-move-result")
	contracttest.RoundTrip[artifact.ArtifactPull](t, "artifact-pull")
	contracttest.RoundTrip[artifact.ArtifactTickets](t, "artifact-tickets")
	contracttest.RoundTrip[artifact.ArtifactNew](t, "artifact-new")
	contracttest.RoundTrip[artifact.ArtifactCreated](t, "artifact-created")
	contracttest.RoundTrip[artifact.ArtifactSessionPage](t, "artifact-session-page")
	contracttest.RoundTrip[artifact.ArtifactSessionSet](t, "artifact-session-set")
	contracttest.RoundTrip[artifact.ArtifactFeedback](t, "artifact-feedback")
	contracttest.RoundTrip[artifact.ArtifactFeedbackPage](t, "artifact-feedback-page")
	contracttest.RoundTrip[artifact.ArtifactFeedbackWait](t, "artifact-feedback-wait")
}
