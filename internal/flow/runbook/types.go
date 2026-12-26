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

// The body of POST /v1/runbook-runs. HTTP 400: the runbook is not valid, with the problems. HTTP 409: the item has
// an open run.
//
//contract:runbook
type RunbookStart struct {
	Item session.ItemRef `json:"item" contract:"ref=refs.ItemRef"`
	// The item title, for {title}.
	Title string `json:"title,omitempty"`
	// LaunchRequest.repo of each step.
	Repo string `json:"repo" contract:"minLength=1"`
	// The runtime of the daemon, for example orca. Absent: the first runtime that runs and has workspaces.
	Runtime string `json:"runtime,omitempty" contract:"minLength=1"`
	// Where the sessions open. tab: each step is a new pane in the tab `tab` of the main workspace of `repo`, and
	// the pane of a finished step closes. workspace: each step gets its own workspace. Missing: workspace. Only a
	// daemon with the feature launch-tabs (daemon.json) runs tab. An old daemon refuses the field (HTTP 400).
	Place SessionPlace `json:"place,omitempty"`
	// The tab of the steps. Only with the place tab.
	Tab *session.LaunchTab `json:"tab,omitempty"`
	// Only with the place tab. The absolute folder where each step starts (LaunchRequest.workDir of each step).
	// When the folder does not exist and is `<repo>/.wt/<name>`, the daemon makes it as a worktree group. Missing:
	// each agent starts in `repo`.
	WorkDir string           `json:"workDir,omitempty" contract:"minLength=1 maxLength=1024"`
	Runbook settings.Runbook `json:"runbook"`
	// Each agent that a step names.
	Agents map[string]session.AgentLaunch `json:"agents"`
	// The first step. The steps before it are skipped.
	StartAt string `json:"startAt,omitempty" contract:"ref=StepID"`
	// Text for {notes} before the first note of a step.
	Notes string `json:"notes,omitempty"`
	// Who started the run. autopilot: the autopilot of the app. Absent: you. Open set.
	Origin string `json:"origin,omitempty" contract:"minLength=1"`
}

// The event kinds of the runbooks. Contract: event-kinds.json.
const (
	KindRunbookStepStarted = "runbook.step_started"
	KindRunbookStepEnded   = "runbook.step_ended"
	KindRunbookChanged     = "runbook.changed"
)

// RunOriginAutopilot marks a run that the autopilot of the app started. The pace gate paces its steps.
const RunOriginAutopilot = "autopilot"

// gate: waits for your approval. paused: needs you (no verdict, blocked, round limit, or Pause).
//
//contract:runbook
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

// pass and gaps: the verdict of a review. done and skipped: the verdict of another step. blocked: the agent cannot
// go on. ended: the session ended with no verdict. failed: the session did not start.
//
//contract:runbook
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

// One round of one step. Round 1 is the first run. A retry or a review round adds an entry.
//
//contract:runbook
type StepRun struct {
	Step    string              `json:"step" contract:"ref=StepID"`
	Round   int                 `json:"round" contract:"minimum=1"`
	State   StepState           `json:"state"`
	Session *session.SessionRef `json:"session,omitempty" contract:"ref=refs.SessionRef"`
	// The DaemonSession id of the session.
	DaemonSession string `json:"daemonSession,omitempty"`
	// The terminal handle in the runtime.
	Terminal string `json:"terminal,omitempty"`
	// The note of oversire step done.
	Note    string     `json:"note,omitempty" contract:"maxLength=300"`
	Started *time.Time `json:"started,omitempty"`
	Ended   *time.Time `json:"ended,omitempty"`
}

// The answer of the /v1/runbook-runs routes.
//
//contract:runbook
type RunbookRun struct {
	ID      string          `json:"id" contract:"ref=RunID"`
	Item    session.ItemRef `json:"item" contract:"ref=refs.ItemRef"`
	Title   string          `json:"title,omitempty"`
	Machine string          `json:"machine" contract:"ref=daemon.MachineName"`
	Runtime string          `json:"runtime" contract:"minLength=1"`
	Repo    string          `json:"repo" contract:"minLength=1"`
	// Where the sessions open, as in RunbookStart. Missing: workspace.
	Place SessionPlace `json:"place,omitempty"`
	// The tab of the steps. Only with the place tab.
	Tab *session.LaunchTab `json:"tab,omitempty"`
	// The absolute folder where each step starts. Only with the place tab.
	WorkDir string                         `json:"workDir,omitempty" contract:"minLength=1 maxLength=1024"`
	Runbook settings.Runbook               `json:"runbook"`
	Agents  map[string]session.AgentLaunch `json:"agents"`
	Notes   string                         `json:"notes,omitempty"`
	State   RunState                       `json:"state"`
	// Why the run is paused or failed. User text.
	Reason string `json:"reason,omitempty"`
	// The step that works, asks, or waits at the gate.
	Current string    `json:"current,omitempty" contract:"ref=StepID"`
	Steps   []StepRun `json:"steps"`
	Started time.Time `json:"started"`
	Updated time.Time `json:"updated"`
	// Who started the run. autopilot: the autopilot of the app. Absent: you. Open set.
	Origin string `json:"origin,omitempty" contract:"minLength=1"`
}

// pass and gaps for a review step, done and skipped for another step, blocked for all.
//
//contract:runbook
type Verdict string

const (
	VerdictPass    Verdict = "pass"
	VerdictGaps    Verdict = "gaps"
	VerdictDone    Verdict = "done"
	VerdictSkipped Verdict = "skipped"
	VerdictBlocked Verdict = "blocked"
)

// The body of POST /v1/runbook-runs/{id}/steps/{step}/done. HTTP 409: the step is not current.
//
//contract:runbook
type StepDone struct {
	Verdict Verdict `json:"verdict"`
	Note    string  `json:"note,omitempty" contract:"maxLength=300"`
}

// The body of PATCH /v1/runbook-runs/{id}/steps/{step}, only for a step that did not start (else HTTP 409). It
// changes the copy of the run.
//
//contract:runbook
type StepPatch struct {
	Agent string `json:"agent,omitempty" contract:"minLength=1"`
	// The resolved agent. Needed when agents of the run does not have the agent.
	Launch *session.AgentLaunch `json:"launch,omitempty"`
	Prompt string               `json:"prompt,omitempty" contract:"minLength=1"`
}

// The data of the actions project.runbooks and project.setRunbooks (OVERSIRE-1079): the runbooks of a project.
// plan and ship are runbook ids: the runbook that plans an item of the project and the runbook that ships it. A
// missing plan, ship or agent is the default of the app. noSpec is the rule for an item with no spec: plan (plan
// it first) or hold.
//
//contract:app-call
type ProjectRunbooks struct {
	Project string `json:"project" contract:"minLength=1"`
	// The id of the runbook that plans an item.
	Plan string `json:"plan,omitempty" contract:"minLength=1"`
	// The id of the runbook that ships an item.
	Ship string `json:"ship,omitempty" contract:"minLength=1"`
	// What happens to an item with no spec: plan it first, or hold it.
	NoSpec string `json:"noSpec" contract:"enum=plan|hold"`
	// The agent of one session of the project.
	Agent string `json:"agent,omitempty" contract:"minLength=1"`
}
