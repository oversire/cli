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

func (k VerifyFixKind) Valid() bool { return k == FixWorkOrder || k == FixItem || k == FixMapChange }

// VerifyFixShape is the shape of a one-click work order fix.
type VerifyFixShape string

const (
	FixShapeTimeout     VerifyFixShape = "timeout"
	FixShapeConcurrency VerifyFixShape = "concurrency"
	FixShapeCache       VerifyFixShape = "cache"
	FixShapeGuard       VerifyFixShape = "guard"
	FixShapeOther       VerifyFixShape = "other"
)

func (s VerifyFixShape) Valid() bool {
	switch s {
	case FixShapeTimeout, FixShapeConcurrency, FixShapeCache, FixShapeGuard, FixShapeOther:
		return true
	}
	return false
}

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
	Session   string     `json:"session,omitempty"` // the agent session of the fix
	PR        string     `json:"pr,omitempty"`
	// The fields of the weekly AI job. They never change the state.
	Rank     int            `json:"rank,omitempty"`
	Why      string         `json:"why,omitempty"`
	FixShape VerifyFixShape `json:"fixShape,omitempty"`
	Diff     string         `json:"diff,omitempty"` // proposed, not checked
	Steps    []string       `json:"steps,omitempty"`
	AIAt     *time.Time     `json:"aiAt,omitempty"`
	AIModel  string         `json:"aiModel,omitempty"`
	// Prompt is the text of "Copy prompt". Only GET /v1/verify/findings/{id} sets it.
	Prompt string `json:"prompt,omitempty"`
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
	// inProgress needs Item or Session, here or on the finding.
	Session string `json:"session,omitempty"`
	PR      string `json:"pr,omitempty"`
}

type VerifyFindingsPage struct {
	Findings []VerifyFinding `json:"findings"`
	Next     string          `json:"next,omitempty"`
	// Counts holds the number of findings for each state, over all findings that match the filter.
	Counts  map[VerifyFindingState]int `json:"counts,omitempty"`
	LastRun *time.Time                 `json:"lastRun,omitempty"`
}

// VerifyFindingAI holds the AI fields of one finding. Contract: verify-findings-ai.json.
type VerifyFindingAI struct {
	ID       string         `json:"id"`
	Rank     int            `json:"rank"`
	Why      string         `json:"why"`
	Fix      VerifyFixKind  `json:"fix"`
	FixShape VerifyFixShape `json:"fixShape,omitempty"`
	Diff     string         `json:"diff,omitempty"`
	Steps    []string       `json:"steps,omitempty"`
}

type VerifyNotePeriod struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

// VerifyFindingsNote is the What changed note in VerifyFindingsAI.
type VerifyFindingsNote struct {
	Text   string           `json:"text"`
	Period VerifyNotePeriod `json:"period"`
}

// VerifyFindingsAI is the body of POST /v1/verify/findings/ai.
type VerifyFindingsAI struct {
	Week     string              `json:"week"` // ISO week, for example 2026-W50
	At       time.Time           `json:"at"`
	Model    string              `json:"model,omitempty"`
	Findings []VerifyFindingAI   `json:"findings"`
	Note     *VerifyFindingsNote `json:"note,omitempty"`
}

type VerifyFindingsAIResult struct {
	Updated int `json:"updated"`
}

// VerifyNote is the answer of GET /v1/verify/note.
type VerifyNote struct {
	Week  string     `json:"week"`
	Text  string     `json:"text"`
	At    time.Time  `json:"at"`
	Model string     `json:"model,omitempty"`
	Since *time.Time `json:"since,omitempty"`
	Until *time.Time `json:"until,omitempty"`
}

// FrameVerifyFinding is the type of the WebSocket frame for a finding that changed.
const FrameVerifyFinding = "verifyFinding"

type VerifyFindingFrame struct {
	Type    string        `json:"type"`
	Finding VerifyFinding `json:"finding"`
}
