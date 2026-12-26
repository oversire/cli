package wire

import "time"

// Auto-approve and Keep going. Contract: contract/schema/approvals.json.

// ApprovalActivity is the body of GET /v1/approvals/activity.
type ApprovalActivity struct {
	Since    time.Time            `json:"since"`
	Counts   map[ApprovalRule]int `json:"counts"`
	Answered int                  `json:"answered"`
	Recent   []Event              `json:"recent"` // newest first
}
