package artifact

// The event kinds of the artifacts. Contract: event-kinds.json.
const (
	KindArtifactWaiting           = "artifact.waiting"
	KindArtifactShared            = "artifact.shared"
	KindArtifactExported          = "artifact.exported"
	KindArtifactShareCreated      = "artifact.share_created"
	KindArtifactShareRevoked      = "artifact.share_revoked"
	KindArtifactMoved             = "artifact.moved"
	KindArtifactTicketAdded       = "artifact.ticket_added"
	KindArtifactTicketRemoved     = "artifact.ticket_removed"
	KindArtifactCommentAdded      = "artifact.comment.added"
	KindArtifactFeedbackSubmitted = "artifact.feedback.submitted"
	KindArtifactCommentReplied    = "artifact.comment.replied"
	KindArtifactCommentResolved   = "artifact.comment.resolved"
	KindArtifactSessionLinked     = "artifact.session.linked"
	KindArtifactFeedbackDelivered = "artifact.feedback.delivered"
)
