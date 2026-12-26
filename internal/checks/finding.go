package checks

import "time"

// The findings of the Verify detectors. Contract: verify-finding.json.

//contract:verify-finding
type VerifyFindingState string

const (
	FindingNew        VerifyFindingState = "new"
	FindingOpen       VerifyFindingState = "open"
	FindingInProgress VerifyFindingState = "inProgress"
	FindingFixed      VerifyFindingState = "fixed"
	FindingIgnored    VerifyFindingState = "ignored"
)

//contract:verify-finding
type VerifySeverity string

const (
	SeverityHigh   VerifySeverity = "high"
	SeverityMedium VerifySeverity = "medium"
	SeverityLow    VerifySeverity = "low"
)

//contract:verify-finding
type VerifyFixKind string

const (
	FixWorkOrder VerifyFixKind = "workOrder"
	FixItem      VerifyFixKind = "item"
	FixMapChange VerifyFixKind = "mapChange"
)

func (k VerifyFixKind) Valid() bool { return k == FixWorkOrder || k == FixItem || k == FixMapChange }

// The shape of a one-click work order fix.
//
//contract:verify-finding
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

// A run that shows the waste.
type VerifyEvidenceRun struct {
	URL     string     `json:"url"`
	Minutes float64    `json:"minutes,omitempty"`
	At      *time.Time `json:"at,omitempty"`
	// The run id.
	ID      string `json:"id,omitempty"`
	Number  int    `json:"number,omitempty"`
	Attempt int    `json:"attempt,omitempty"`
}

// The proof of a finding.
//
//contract:verify-finding
type VerifyEvidence struct {
	Runs    []VerifyEvidenceRun `json:"runs,omitempty"`
	Minutes float64             `json:"minutes,omitempty"`
	Count   int                 `json:"count" contract:"minimum=0"`
	Note    string              `json:"note,omitempty"`
}

// One finding of a detector.
//
//contract:verify-finding
type VerifyFinding struct {
	ID   string `json:"id"`
	Repo string `json:"repo"`
	// For example noTimeout.
	Detector   string             `json:"detector"`
	Severity   VerifySeverity     `json:"severity"`
	State      VerifyFindingState `json:"state"`
	Title      string             `json:"title"`
	Evidence   VerifyEvidence     `json:"evidence"`
	Minutes30d float64            `json:"minutes30d,omitempty"`
	Fix        VerifyFixKind      `json:"fix,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	Until      *time.Time         `json:"until,omitempty"`
	Item       string             `json:"item,omitempty"`
	// A runbook run id.
	Run       string     `json:"run,omitempty"`
	OpenedAt  time.Time  `json:"openedAt"`
	ChangedAt *time.Time `json:"changedAt,omitempty"`
	// What the finding is about, for example a workflow file. The key of a finding is detector, repo and subject.
	Subject string `json:"subject,omitempty"`
	// The one-line rule of the detector.
	Rule string `json:"rule,omitempty"`
	// The workflow name or path, when the finding is about one workflow.
	Workflow string     `json:"workflow,omitempty"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
	// Who made the last change of the state.
	ChangedBy FindingBy `json:"changedBy,omitempty"`
	// Set on an inProgress finding that waits for a Verify run.
	WaitsFor string `json:"waitsFor,omitempty" contract:"enum=verify"`
	// The id of the agent session of the fix.
	Session string `json:"session,omitempty"`
	// The URL of the pull request of the fix.
	PR string `json:"pr,omitempty"`
	// The rank of the weekly AI job. 1 is first.
	// Go-only: rank and the fields after it come from the weekly AI job. They never change the state.
	Rank int `json:"rank,omitempty" contract:"minimum=1"`
	// The reason of the waste in two sentences, from the AI.
	Why string `json:"why,omitempty"`
	// Only with the fix workOrder.
	FixShape VerifyFixShape `json:"fixShape,omitempty"`
	// A proposed change as unified diff text. Nothing checked it.
	Diff string `json:"diff,omitempty"`
	// The fix steps, from the AI.
	Steps []string `json:"steps,omitempty"`
	// The time of the AI write.
	AIAt *time.Time `json:"aiAt,omitempty"`
	// The model of the AI write.
	AIModel string `json:"aiModel,omitempty"`
	// The text of Copy prompt. Only GET /v1/verify/findings/{id} gives it.
	Prompt string `json:"prompt,omitempty"`
}

// FindingBy tells who made the last change of the state of a finding.
type FindingBy string

const (
	ByDetector FindingBy = "detector"
	ByHuman    FindingBy = "human"
	ByAgent    FindingBy = "agent"
)

// The body of POST /v1/verify/findings/{id}/state. The state inProgress needs item or session.
//
//contract:verify-finding
type VerifyFindingPatch struct {
	State  VerifyFindingState `json:"state"`
	Reason string             `json:"reason,omitempty"`
	Until  *time.Time         `json:"until,omitempty"`
	Item   string             `json:"item,omitempty"`
	Run    string             `json:"run,omitempty"`
	// The id of the agent session of the fix.
	// Go-only: the state inProgress needs item or session, here or on the finding.
	Session string `json:"session,omitempty"`
	// The URL of the pull request of the fix.
	PR string `json:"pr,omitempty"`
}

// A page of findings.
//
//contract:verify-finding
type VerifyFindingsPage struct {
	Findings []VerifyFinding `json:"findings"`
	Next     string          `json:"next,omitempty"`
	// The number of findings for each state, over all findings that match the filter and not only this page.
	Counts  map[VerifyFindingState]int `json:"counts,omitempty" contract:"values.minimum=0"`
	LastRun *time.Time                 `json:"lastRun,omitempty"`
}

// The AI fields of one finding.
//
//contract:verify-findings-ai
type VerifyFindingAI struct {
	ID string `json:"id"`
	// 1 is first.
	Rank int `json:"rank" contract:"minimum=1"`
	// Two sentences.
	Why      string         `json:"why"`
	Fix      VerifyFixKind  `json:"fix"`
	FixShape VerifyFixShape `json:"fixShape,omitempty"`
	// A proposed change as unified diff text.
	Diff  string   `json:"diff,omitempty"`
	Steps []string `json:"steps,omitempty"`
}

//contract:verify-findings-ai
type VerifyNotePeriod struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

// VerifyFindingsNote is the What changed note in VerifyFindingsAI.
type VerifyFindingsNote struct {
	Text   string           `json:"text"`
	Period VerifyNotePeriod `json:"period"`
}

// The body of POST /v1/verify/findings/ai. The home writes the AI fields of each named finding and keeps the
// state. It skips an unknown id. A missing note keeps the note of the week.
//
//contract:verify-findings-ai
type VerifyFindingsAI struct {
	Week     string            `json:"week" contract:"ref=Week"` // ISO week, for example 2026-W50
	At       time.Time         `json:"at"`
	Model    string            `json:"model,omitempty"`
	Findings []VerifyFindingAI `json:"findings"`
	// The What changed note.
	Note *VerifyFindingsNote `json:"note,omitempty"`
}

// The answer of POST /v1/verify/findings/ai.
//
//contract:verify-findings-ai
type VerifyFindingsAIResult struct {
	Updated int `json:"updated" contract:"minimum=0"`
}

// The answer of GET /v1/verify/note: the newest What changed note. 404 when there is none.
//
//contract:verify-findings-ai
type VerifyNote struct {
	Week string `json:"week" contract:"ref=Week"`
	// One fact on each line.
	Text  string     `json:"text"`
	At    time.Time  `json:"at"`
	Model string     `json:"model,omitempty"`
	Since *time.Time `json:"since,omitempty"`
	Until *time.Time `json:"until,omitempty"`
}
