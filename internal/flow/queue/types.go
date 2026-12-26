package queue

import (
	"encoding/json"
	"time"
)

// The records of the work queue and of its plan changes (store.json and suggestion.json), the data of the Autopilot
// and queue actions (app-call.json and plan.json), and the event kinds (event-kinds.json).

// The event kinds of the queue and of autopilot. The engine of the automations writes some of them.
const (
	KindQueuePicked          = "queue.picked"
	KindQueueHeld            = "queue.held"
	KindQueueAdded           = "queue.added"
	KindQueuePinned          = "queue.pinned"
	KindAutopilotTurnedOn    = "autopilot.turned_on"
	KindAutopilotTurnedOff   = "autopilot.turned_off"
	KindAutopilotPaused      = "autopilot.paused"
	KindAutopilotResumed     = "autopilot.resumed"
	KindAutopilotDeclined    = "autopilot.declined"
	KindAutopilotPausedAll   = "autopilot.paused_all"
	KindAutopilotResumedAll  = "autopilot.resumed_all"
	KindAutopilotItemStarted = "autopilot.item_started"
	KindAutopilotItemSkipped = "autopilot.item_skipped"
	KindAutopilotItemStopped = "autopilot.item_stopped"
	KindAutopilotItemMerged  = "autopilot.item_merged"
)

// CollectionQueueLaneState is the collection of QueueLaneState.
const CollectionQueueLaneState = "queue-lane-state"

// QueueLaneState is a record of queue-lane-state (store.json $defs.QueueLaneState). The id is the project.
type QueueLaneState struct {
	Project     string    `json:"project"`
	LastStarted string    `json:"lastStarted,omitempty"` // item key
	Error       string    `json:"error,omitempty"`       // why the lane cannot start
	UpdatedAt   time.Time `json:"updatedAt"`
}

// The start conditions of a queue entry, also the values of the start rule of a project.
const (
	QueueSlot     = "slot"
	QueueCIPassed = "ciPassed"
	QueueDone     = "done"
	QueueTonight  = "tonight"
)

// QueueLane is a record of queue-lanes. The id is the project.
type QueueLane struct {
	Project    string       `json:"project"` // ProjectRef.StoreKey
	Identifier string       `json:"identifier"`
	Entries    []QueueEntry `json:"entries"`
	Pins       []string     `json:"pins,omitempty"` // the pinned item keys, the first first
}

// QueueEntry is one item that waits in a lane.
type QueueEntry struct {
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Condition string    `json:"condition"`
	Added     time.Time `json:"added"`
	Source    string    `json:"source"`            // you, label or assignee
	Runbook   string    `json:"runbook,omitempty"` // empty: one session
}

// QueueTrigger is a record of queue-triggers: a key that a label or an assignee added one time. The id is the key.
type QueueTrigger struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

// PlannerSettings is a record of planner-settings. The id is the project.
type PlannerSettings struct {
	Project       string    `json:"project"`
	Mode          string    `json:"mode"`
	HoldLimit     int       `json:"holdLimit"`
	Triggers      []string  `json:"triggers,omitempty"`
	SharedFeature string    `json:"sharedFeature"` // serial or parallel
	Slots         int       `json:"slots"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// The states of the ask of an agent to turn autopilot on.
const (
	askWaits     = "waits"
	askConfirmed = "confirmed"
	askDeclined  = "declined"
)

// QueueAutopilot is a record of queue-autopilot: the Autopilot switch of a project. The id is the project.
type QueueAutopilot struct {
	Project     string             `json:"project"` // ProjectRef.StoreKey
	Identifier  string             `json:"identifier"`
	Mode        string             `json:"mode"` // on or off
	PausedUntil *time.Time         `json:"pausedUntil,omitempty"`
	Scope       *AutopilotScope    `json:"scope,omitempty"`
	Plans       string             `json:"plans,omitempty"` // auto or review; empty: auto
	AgentsMay   bool               `json:"agentsMay,omitempty"`
	Since       *time.Time         `json:"since,omitempty"`
	By          string             `json:"by,omitempty"` // human, or the name of the agent
	UpdatedAt   time.Time          `json:"updatedAt"`
	Ask         *QueueAutopilotAsk `json:"ask,omitempty"`
}

// QueueAutopilotAsk is the ask of an agent to turn autopilot on, with the options of its call. At is the time of the
// ask, then of the answer.
type QueueAutopilotAsk struct {
	Agent string    `json:"agent"`
	At    time.Time `json:"at"`
	State string    `json:"state"` // waits, confirmed or declined
	Slots int       `json:"slots,omitempty"`
	Epic  string    `json:"epic,omitempty"`
	Keys  []string  `json:"keys,omitempty"`
	Plans string    `json:"plans,omitempty"`
}

// QueueAutopilotItem is a record of queue-autopilot-items: an item that autopilot took. The id is the key.
type QueueAutopilotItem struct {
	Key       string    `json:"key"`
	Project   string    `json:"project"` // ProjectRef.StoreKey
	Step      string    `json:"step"`    // plan, ship or merge
	State     string    `json:"state"`   // running, waits, stopped, merged or skipped
	Stop      string    `json:"stop,omitempty"`
	Note      string    `json:"note,omitempty"`
	Run       string    `json:"run,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// QueueAutopilotGlobal is the record `all` of queue-autopilot-global: the pause of all projects.
type QueueAutopilotGlobal struct {
	ID          string     `json:"id"`
	PausedUntil *time.Time `json:"pausedUntil,omitempty"`
	Spec        string     `json:"spec,omitempty"`
	By          string     `json:"by,omitempty"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// Suggestion is a record of suggestions (suggestion.json). The queue reads the plan changes and decides them.
type Suggestion struct {
	ID             string          `json:"id"`
	Subject        json.RawMessage `json:"subject"`
	Kind           string          `json:"kind"`
	Title          string          `json:"title"`
	Body           string          `json:"body"`
	Proposal       json.RawMessage `json:"proposal,omitempty"`
	State          string          `json:"state"`
	DedupeKey      string          `json:"dedupeKey"`
	SubjectVersion string          `json:"subjectVersion"`
	CreatedAt      time.Time       `json:"createdAt"`
	ExpiresAt      time.Time       `json:"expiresAt"`
	DecidedAt      *time.Time      `json:"decidedAt,omitempty"`
	DecidedBy      string          `json:"decidedBy,omitempty"`
	JobRun         string          `json:"jobRun,omitempty"`
	Error          string          `json:"error,omitempty"`
	Edit           *SuggestionEdit `json:"edit,omitempty"`
}

// SuggestionEdit holds the lines of a plan change that the user cleared.
type SuggestionEdit struct {
	Drop []int `json:"drop"`
}

// QueueFact is the place of an item in the queue of its project. Position 1 is the first entry.
type QueueFact struct {
	Project   string `json:"project"`
	Position  int    `json:"position"`
	Length    int    `json:"length"`
	Condition string `json:"condition"`
	Waits     string `json:"waits,omitempty"` // why the entry does not start now
}

// AutopilotStatus is the data of the actions autopilot.get, autopilot.set, autopilot.pause and autopilot.resume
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

// AutopilotPreview is the data of the action autopilot.preview (autopilot on --dry-run): the order, the runbooks,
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

// AutopilotOverview is the data of the actions autopilot.list, autopilot.pauseAll and autopilot.resumeAll:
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

// QueueView is the data of the action queue.view: the queue of each project (plan.json).
type QueueView struct {
	PausedUntil *time.Time     `json:"pausedUntil,omitempty"` // the end of the pause of all projects
	Projects    []QueueProject `json:"projects"`
}

// QueueProject is one project of the queue pages. PlanError tells why the map order is not known.
type QueueProject struct {
	Key         string            `json:"key"` // the identifier of the project
	Name        string            `json:"name"`
	Slots       int               `json:"slots"`
	Autopilot   AutopilotStatus   `json:"autopilot"`
	Lane        QueueViewLane     `json:"lane"`
	Order       []QueueOrderRow   `json:"order"` // the open items of the map in queue order
	Needs       []QueueNeed       `json:"needs"`
	Merged      []QueueMerged     `json:"merged"`
	Suggestions []QueuePlanChange `json:"suggestions"`
	PlanError   string            `json:"planError,omitempty"`
}

// QueueViewLane is the lane of a project: what runs, the pins and the entries in queue order.
type QueueViewLane struct {
	Running   []QueueItem      `json:"running"`
	Pins      []string         `json:"pins"`
	StartWhen string           `json:"startWhen"`
	AfterPlan string           `json:"afterPlan"`
	Error     string           `json:"error,omitempty"`
	Entries   []QueueViewEntry `json:"entries"`
}

// QueueItem is an item with its title.
type QueueItem struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// QueueViewEntry is one entry of a lane. Held: a blocker, its state or its area stops the start.
type QueueViewEntry struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Pinned bool   `json:"pinned"`
	Why    string `json:"why"`
	Waits  string `json:"waits,omitempty"`
	Held   bool   `json:"held,omitempty"`
}

// QueueOrderRow is one open item of the map. Why is pinned, critical, slack or not planned.
type QueueOrderRow struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Hold     string `json:"hold,omitempty"`
	Why      string `json:"why"`
	Slack    *int   `json:"slack,omitempty"`
	Unblocks int    `json:"unblocks"`
}

// QueueNeed is one item that waits for the user. Reason is input, or a stop of autopilot.
type QueueNeed struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Step   string `json:"step,omitempty"`
	Reason string `json:"reason"`
	Note   string `json:"note,omitempty"`
}

// QueueMerged is one item that autopilot merged today.
type QueueMerged struct {
	Key   string     `json:"key"`
	Title string     `json:"title"`
	What  string     `json:"what,omitempty"` // code or plan+code
	At    *time.Time `json:"at,omitempty"`
}

// QueuePlanChange is one open suggestion of the Planner.
type QueuePlanChange struct {
	ID        string          `json:"id"`
	CreatedAt time.Time       `json:"createdAt"`
	Overlaps  string          `json:"overlaps,omitempty"`
	Lines     []QueuePlanLine `json:"lines"`
}

// QueuePlanLine is one line of a suggestion. plan.accept drops a line by its index.
type QueuePlanLine struct {
	Index  int    `json:"index"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
}
