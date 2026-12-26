// Package runbook runs runbooks: a fixed list of steps on one item, one agent session for each step. It has the
// types of contract/schema, the definitions of the home, the engine of the runs and their event rows. It also starts
// runs from the definitions, and reads and controls the runs of all machines of the group.
package runbook

import (
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

// SessionPlace is where a run opens its sessions: panes of one tab of the main workspace, or an own workspace for each step.
type SessionPlace string

const (
	PlaceTab       SessionPlace = "tab"
	PlaceWorkspace SessionPlace = "workspace"
)

// RunbookStart is the body of POST /v1/runbook-runs.
// Place, Tab and WorkDir are for tab mode: each step is a pane of the tab. Empty Place is PlaceWorkspace.
type RunbookStart struct {
	Item    session.ItemRef                `json:"item"`
	Title   string                         `json:"title,omitempty"`
	Repo    string                         `json:"repo"`
	Runtime string                         `json:"runtime,omitempty"` // empty: the first runtime that runs and has workspaces
	Place   SessionPlace                   `json:"place,omitempty"`
	Tab     *session.LaunchTab             `json:"tab,omitempty"`
	WorkDir string                         `json:"workDir,omitempty"`
	Runbook settings.Runbook               `json:"runbook"`
	Agents  map[string]session.AgentLaunch `json:"agents"`
	StartAt string                         `json:"startAt,omitempty"`
	Notes   string                         `json:"notes,omitempty"`
	Origin  string                         `json:"origin,omitempty"` // who started the run: RunOriginAutopilot, or "" for you
}

// The event kinds of the runbooks. Contract: event-kinds.json.
const (
	KindRunbookStepStarted = "runbook.step_started"
	KindRunbookStepEnded   = "runbook.step_ended"
	KindRunbookChanged     = "runbook.changed"
)

// RunOriginAutopilot marks a run that the autopilot of the app started. The pace gate paces its steps.
const RunOriginAutopilot = "autopilot"

// RunState is the state of a RunbookRun. RunGate waits for approval. RunPaused needs the user.
type RunState string

const (
	RunRunning RunState = "running"
	RunGate    RunState = "gate"
	RunPaused  RunState = "paused"
	RunDone    RunState = "done"
	RunFailed  RunState = "failed"
	RunStopped RunState = "stopped"
)

// Open tells if the run can still go on.
func (s RunState) Open() bool { return s == RunRunning || s == RunGate || s == RunPaused }

// StepState is the state of a StepRun.
type StepState string

const (
	StepWaits    StepState = "waits"
	StepStarting StepState = "starting"
	StepWorking  StepState = "working"
	StepAsks     StepState = "asks"
	StepPass     StepState = "pass"
	StepGaps     StepState = "gaps"
	StepComplete StepState = "done"
	StepSkipped  StepState = "skipped"
	StepBlocked  StepState = "blocked"
	StepEnded    StepState = "ended" // the session ended with no verdict
	StepFailed   StepState = "failed"
)

// Live tells if the session of the step is open.
func (s StepState) Live() bool { return s == StepStarting || s == StepWorking || s == StepAsks }

// StepRun is one round of one step. Round 1 is the first run.
type StepRun struct {
	Step          string              `json:"step"`
	Round         int                 `json:"round"`
	State         StepState           `json:"state"`
	Session       *session.SessionRef `json:"session,omitempty"`
	DaemonSession string              `json:"daemonSession,omitempty"` // the DaemonSession id
	Terminal      string              `json:"terminal,omitempty"`
	Note          string              `json:"note,omitempty"`
	Started       *time.Time          `json:"started,omitempty"`
	Ended         *time.Time          `json:"ended,omitempty"`
}

// RunbookRun is one run of a runbook on one item.
type RunbookRun struct {
	ID      string                         `json:"id"`
	Item    session.ItemRef                `json:"item"`
	Title   string                         `json:"title,omitempty"`
	Machine string                         `json:"machine"`
	Runtime string                         `json:"runtime"`
	Repo    string                         `json:"repo"`
	Place   SessionPlace                   `json:"place,omitempty"` // as in RunbookStart
	Tab     *session.LaunchTab             `json:"tab,omitempty"`
	WorkDir string                         `json:"workDir,omitempty"`
	Runbook settings.Runbook               `json:"runbook"`
	Agents  map[string]session.AgentLaunch `json:"agents"`
	Notes   string                         `json:"notes,omitempty"`
	State   RunState                       `json:"state"`
	Reason  string                         `json:"reason,omitempty"`
	Current string                         `json:"current,omitempty"`
	Steps   []StepRun                      `json:"steps"`
	Started time.Time                      `json:"started"`
	Updated time.Time                      `json:"updated"`
	Origin  string                         `json:"origin,omitempty"` // as in RunbookStart
}

// Verdict is the result that the agent of a step gives.
type Verdict string

const (
	VerdictPass    Verdict = "pass"
	VerdictGaps    Verdict = "gaps"
	VerdictDone    Verdict = "done"
	VerdictSkipped Verdict = "skipped"
	VerdictBlocked Verdict = "blocked"
)

// StepDone is the body of POST /v1/runbook-runs/{id}/steps/{step}/done.
type StepDone struct {
	Verdict Verdict `json:"verdict"`
	Note    string  `json:"note,omitempty"`
}

// StepPatch is the body of PATCH /v1/runbook-runs/{id}/steps/{step}, only for a step that did not start.
type StepPatch struct {
	Agent  string               `json:"agent,omitempty"`
	Launch *session.AgentLaunch `json:"launch,omitempty"`
	Prompt string               `json:"prompt,omitempty"`
}

// ProjectRunbooks is the data of the actions project.runbooks and project.setRunbooks: the runbooks of a project.
type ProjectRunbooks struct {
	Project string `json:"project"`
	Plan    string `json:"plan,omitempty"`  // the runbook that plans an item
	Ship    string `json:"ship,omitempty"`  // the runbook that ships an item
	NoSpec  string `json:"noSpec"`          // plan: an item with no spec is planned first; hold: it waits
	Agent   string `json:"agent,omitempty"` // the agent of one session
}
