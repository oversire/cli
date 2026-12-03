package wire

import "time"

// The findings of the Verify detectors. Contract: verify-finding.json.

type VerifyFindingState string

const (
	FindingNew        VerifyFindingState = "new"
	FindingOpen       VerifyFindingState = "open"
	FindingInProgress VerifyFindingState = "inProgress"
	FindingFixed      VerifyFindingState = "fixed"
	FindingIgnored    VerifyFindingState = "ignored"
)

type VerifySeverity string

const (
	SeverityHigh   VerifySeverity = "high"
	SeverityMedium VerifySeverity = "medium"
	SeverityLow    VerifySeverity = "low"
)

type VerifyFixKind string

const (
	FixWorkOrder VerifyFixKind = "workOrder"
	FixItem      VerifyFixKind = "item"
	FixMapChange VerifyFixKind = "mapChange"
)

// VerifyEvidenceRun is a run that shows the waste.
type VerifyEvidenceRun struct {
	URL     string     `json:"url"`
	Minutes float64    `json:"minutes,omitempty"`
	At      *time.Time `json:"at,omitempty"`
}

type VerifyEvidence struct {
	Runs    []VerifyEvidenceRun `json:"runs,omitempty"`
	Minutes float64             `json:"minutes,omitempty"`
	Count   int                 `json:"count"`
	Note    string              `json:"note,omitempty"`
}

type VerifyFinding struct {
	ID         string             `json:"id"`
	Repo       string             `json:"repo"`
	Detector   string             `json:"detector"` // for example noTimeout
	Severity   VerifySeverity     `json:"severity"`
	State      VerifyFindingState `json:"state"`
	Title      string             `json:"title"`
	Evidence   VerifyEvidence     `json:"evidence"`
	Minutes30d float64            `json:"minutes30d,omitempty"`
	Fix        VerifyFixKind      `json:"fix,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	Until      *time.Time         `json:"until,omitempty"`
	Item       string             `json:"item,omitempty"`
	Run        string             `json:"run,omitempty"` // a runbook run id
	OpenedAt   time.Time          `json:"openedAt"`
	ChangedAt  *time.Time         `json:"changedAt,omitempty"`
}

type VerifyFindingPatch struct {
	State  VerifyFindingState `json:"state"`
	Reason string             `json:"reason,omitempty"`
	Until  *time.Time         `json:"until,omitempty"`
	Item   string             `json:"item,omitempty"`
	Run    string             `json:"run,omitempty"`
}

type VerifyFindingsPage struct {
	Findings []VerifyFinding `json:"findings"`
	Next     string          `json:"next,omitempty"`
}
