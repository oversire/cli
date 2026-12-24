package wire

import "time"

// AutopilotStatus is the data of the app calls autopilot.get, autopilot.set, autopilot.pause and autopilot.resume
// (app-call.json AutopilotStatus): the Autopilot switch of one project and what runs. Project is the identifier of the project.
type AutopilotStatus struct {
	Project        string              `json:"project"`
	Name           string              `json:"name,omitempty"`
	State          string              `json:"state"`              // on, paused or off
	PausedBy       string              `json:"pausedBy,omitempty"` // project or all: the pause that holds when state is paused
	Until          *time.Time          `json:"until,omitempty"`    // the end of the pause that holds
	AllPausedUntil *time.Time          `json:"allPausedUntil,omitempty"`
	Since          *time.Time          `json:"since,omitempty"`
	Slots          int                 `json:"slots"`
	Busy           int                 `json:"busy,omitempty"`
	Plans          string              `json:"plans,omitempty"` // auto or review
	Scope          *AutopilotScope     `json:"scope,omitempty"`
	AgentsMay      bool                `json:"agentsMay,omitempty"`
	RunsOn         string              `json:"runsOn,omitempty"` // the machine of the home daemon
	Note           string              `json:"note,omitempty"`   // why autopilot waits
	Ask            *AutopilotAsk       `json:"ask,omitempty"`
	Running        []AutopilotRunning  `json:"running,omitempty"`
	NeedsYou       []AutopilotNeedsYou `json:"needsYou,omitempty"`
	Limited        []AutopilotLimited  `json:"limited,omitempty"`
	Holds          []AutopilotHold     `json:"holds,omitempty"` // the steps that wait for one of the limited agents
	MergedToday    []AutopilotMerged   `json:"mergedToday,omitempty"`
	Next           []AutopilotNext     `json:"next,omitempty"`
	Ready          int                 `json:"ready,omitempty"`
	Waiting        int                 `json:"waiting,omitempty"`
	ForecastEnd    string              `json:"forecastEnd,omitempty"` // a day, YYYY-MM-DD
	Refusal        string              `json:"refusal,omitempty"`     // why on does not apply
}

// AutopilotHold is one step that waits for the end of a hold on its agents.
type AutopilotHold struct {
	Step   string     `json:"step"` // plan or ship
	Agents []string   `json:"agents"`
	Until  *time.Time `json:"until,omitempty"`
}

// AutopilotScope is the items that autopilot takes: the ready items of one epic, or a list of item keys.
type AutopilotScope struct {
	Epic string   `json:"epic,omitempty"`
	Keys []string `json:"keys,omitempty"`
}

// AutopilotAsk is the ask of an agent to turn autopilot on, while it waits or just after you answered.
type AutopilotAsk struct {
	State string     `json:"state"` // waits, confirmed or declined
	Agent string     `json:"agent"`
	At    *time.Time `json:"at,omitempty"`
}

// AutopilotRunning is one item in a slot.
type AutopilotRunning struct {
	Key      string     `json:"key"`
	Step     string     `json:"step,omitempty"` // plan, ship or merge
	Runbook  string     `json:"runbook,omitempty"`
	Position int        `json:"position,omitempty"` // the number of the step in the runbook, from 1
	Steps    int        `json:"steps,omitempty"`    // the number of steps in the runbook
	StepName string     `json:"stepName,omitempty"`
	Agent    string     `json:"agent,omitempty"`
	Group    string     `json:"group,omitempty"` // the worktree group of the item
	Since    *time.Time `json:"since,omitempty"`
}

// AutopilotNeedsYou is one item that waits for the user. Reason is a stop of store.json QueueAutopilotItem.
type AutopilotNeedsYou struct {
	Key    string `json:"key"`
	Step   string `json:"step,omitempty"`
	Reason string `json:"reason,omitempty"`
	Note   string `json:"note,omitempty"`
}

// AutopilotLimited is an agent that holds the new starts: its account is at its limit, or the pace holds it
// (OVERSIRE-1145). Autopilot starts no run that uses it until the end of the hold. Why is limit (absent), ahead,
// reserve or failed.
type AutopilotLimited struct {
	Agent    string     `json:"agent"`
	ResetsAt *time.Time `json:"resetsAt,omitempty"` // the end of the hold: the reset, or the time when the account is back on pace
	Why      string     `json:"why,omitempty"`
}

// AutopilotMerged is one item that autopilot merged today. What is code or plan+code. Took is in seconds.
type AutopilotMerged struct {
	Key  string     `json:"key"`
	What string     `json:"what,omitempty"`
	At   *time.Time `json:"at,omitempty"`
	Took int        `json:"took,omitempty"`
}

// AutopilotNext is one item that starts when a slot is free. Why is critical, slack or pinned. Run is plan-ship or ship.
type AutopilotNext struct {
	Key   string `json:"key"`
	Why   string `json:"why,omitempty"`
	Slack int    `json:"slack,omitempty"` // days, when why is slack
	Run   string `json:"run,omitempty"`
}

// AutopilotPreview is the data of the app call autopilot.preview (autopilot on --dry-run): the order, the runbooks,
// the merge rule, the stop rules and the forecast of a project. The call changes nothing.
type AutopilotPreview struct {
	Project        string              `json:"project"`
	Name           string              `json:"name,omitempty"`
	Slots          int                 `json:"slots"`
	Plans          string              `json:"plans,omitempty"` // auto or review
	Order          []AutopilotOrderRow `json:"order"`
	MoreReady      int                 `json:"moreReady,omitempty"`
	Later          int                 `json:"later,omitempty"` // the items that join the order when their blockers merge
	Runbooks       *AutopilotRunbooks  `json:"runbooks,omitempty"`
	Merge          *AutopilotMerge     `json:"merge,omitempty"`
	Stops          []string            `json:"stops,omitempty"`
	AllPausedUntil *time.Time          `json:"allPausedUntil,omitempty"`
	ForecastEnd    string              `json:"forecastEnd,omitempty"` // a day, YYYY-MM-DD
	Refusal        string              `json:"refusal,omitempty"`     // why on does not apply
}

// AutopilotOrderRow is one item of the order of the preview. Run is plan-ship or ship.
type AutopilotOrderRow struct {
	Key      string `json:"key"`
	Critical bool   `json:"critical,omitempty"` // the item is on the critical path
	Slack    int    `json:"slack,omitempty"`    // days
	Unblocks int    `json:"unblocks,omitempty"` // the items that wait on this item
	Run      string `json:"run,omitempty"`
	Place    string `json:"place,omitempty"` // the title of the Orca tab, or the worktree group
}

// AutopilotRunbooks are the runbooks of the project. A nil runbook: the project has no such runbook.
type AutopilotRunbooks struct {
	Plan *AutopilotRunbook `json:"plan,omitempty"`
	Ship *AutopilotRunbook `json:"ship,omitempty"`
}

// AutopilotRunbook is one runbook of the preview.
type AutopilotRunbook struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Steps int    `json:"steps,omitempty"`
}

// AutopilotMerge is the merge rule of the project. Mode is local: autopilot merges on this Mac and never pushes.
type AutopilotMerge struct {
	Mode   string `json:"mode"`
	Method string `json:"method,omitempty"` // fast-forward or rebase
	Base   string `json:"base,omitempty"`
}

// AutopilotOverview is the data of the app calls autopilot.list, autopilot.pauseAll and autopilot.resumeAll:
// the global pause and one line for each project that has a switch.
type AutopilotOverview struct {
	AllPausedUntil *time.Time             `json:"allPausedUntil,omitempty"`
	AllPauseSpec   string                 `json:"allPauseSpec,omitempty"`
	AllPausedBy    string                 `json:"allPausedBy,omitempty"`
	Here           *AutopilotStatus       `json:"here,omitempty"` // the project of the folders of the call, when one matches
	Projects       []AutopilotProjectLine `json:"projects"`
}

// AutopilotProjectLine is one project of the overview.
type AutopilotProjectLine struct {
	Project     string     `json:"project"`
	Name        string     `json:"name,omitempty"`
	State       string     `json:"state"` // on, paused or off
	PausedBy    string     `json:"pausedBy,omitempty"`
	Until       *time.Time `json:"until,omitempty"`
	Slots       int        `json:"slots,omitempty"`
	Busy        int        `json:"busy,omitempty"`
	NeedsYou    int        `json:"needsYou,omitempty"`    // the items that wait for you
	MergedToday int        `json:"mergedToday,omitempty"` // the items that merged today
}
