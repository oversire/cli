package wire

import "github.com/oversire/cli/internal/session"

// Auto-approve and Keep going. Contract: contract/schema/approvals.json.

// ApprovalActivity is the body of GET /v1/approvals/activity.
type ApprovalActivity = session.ApprovalActivity
