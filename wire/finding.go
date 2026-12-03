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
	ID      string     `json:"id,omitempty"`
	Number  int        `json:"number,omitempty"`
	Attempt int        `json:"attempt,omitempty"`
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
	// Subject is what the finding is about. The key of a finding is detector, repo and subject.
	Subject   string     `json:"subject,omitempty"`
	Rule      string     `json:"rule,omitempty"`
	Workflow  string     `json:"workflow,omitempty"`
	LastSeen  *time.Time `json:"lastSeen,omitempty"`
	ChangedBy FindingBy  `json:"changedBy,omitempty"`
	WaitsFor  string     `json:"waitsFor,omitempty"`
}

// FindingBy tells who made the last change of the state of a finding.
type FindingBy string

const (
	ByDetector FindingBy = "detector"
	ByHuman    FindingBy = "human"
	ByAgent    FindingBy = "agent"
)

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
	// Counts holds the number of findings for each state, over all findings that match the filter.
	Counts  map[VerifyFindingState]int `json:"counts,omitempty"`
	LastRun *time.Time                 `json:"lastRun,omitempty"`
}

// FrameVerifyFinding is the type of the WebSocket frame for a finding that changed.
const FrameVerifyFinding = "verifyFinding"

type VerifyFindingFrame struct {
	Type    string        `json:"type"`
	Finding VerifyFinding `json:"finding"`
}
