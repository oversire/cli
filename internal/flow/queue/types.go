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

// The data of the actions autopilot.get, autopilot.set, autopilot.pause and autopilot.resume (OVERSIRE-1097): the
// Autopilot switch of one project and what runs. state is on, paused or off. When state is paused, pausedBy names
// the pause that holds: the pause of the project (project) or the global pause (all). The global pause wins over
// the state of the project.
//
//contract:app-call
type AutopilotStatus struct {
	// The identifier of the project, for example OVERSIRE.
	Project string `json:"project" contract:"minLength=1"`
	// The name of the project.
	Name string `json:"name,omitempty"`
	// on: autopilot takes the ready items. paused: a pause holds, no new item starts. off: the switch is off.
	State string `json:"state" contract:"enum=on|paused|off"`
	// Which pause holds when state is paused: the pause of the project, or the global pause.
	PausedBy string `json:"pausedBy,omitempty" contract:"enum=project|all"`
	// The end of the pause that holds.
	Until *time.Time `json:"until,omitempty" contract:"format=date-time"`
	// The end of the global pause, also when the project is off.
	AllPausedUntil *time.Time `json:"allPausedUntil,omitempty" contract:"format=date-time"`
	// The time of the last turn on.
	Since *time.Time `json:"since,omitempty" contract:"format=date-time"`
	// The number of items that run at the same time.
	Slots int `json:"slots" contract:"minimum=1 maximum=4"`
	// The slots in use.
	Busy int `json:"busy,omitempty" contract:"minimum=0"`
	// auto: a plan that passes its review goes on to Ship. review: it stops for you.
	Plans string `json:"plans,omitempty" contract:"enum=auto|review"`
	// The items that autopilot takes, as store.json QueueAutopilot.scope.
	Scope *AutopilotScope `json:"scope,omitempty"`
	// Agents turn autopilot on for this project with no question.
	AgentsMay bool `json:"agentsMay,omitempty"`
	// The machine of the home daemon, where autopilot runs.
	RunsOn string `json:"runsOn,omitempty"`
	// Why autopilot waits, for example "OverSire is closed on mbp, the home."
	Note string `json:"note,omitempty"`
	// The ask of an agent to turn autopilot on, while it waits or just after you answered.
	Ask *AutopilotAsk `json:"ask,omitempty"`
	// The items in the slots.
	Running []AutopilotRunning `json:"running,omitempty"`
	// The items that wait for you.
	NeedsYou []AutopilotNeedsYou `json:"needsYou,omitempty"`
	// The agents that hold the new starts: their account is at its limit, or the pace holds it (OVERSIRE-1145).
	// Autopilot starts no run that uses them until the end of the hold.
	Limited []AutopilotLimited `json:"limited,omitempty"`
	// The steps that wait for the end of a hold on one of their agents.
	Holds []AutopilotHold `json:"holds,omitempty"`
	// The items that autopilot merged today.
	MergedToday []AutopilotMerged `json:"mergedToday,omitempty"`
	// The items that start when a slot is free, in the map order.
	Next []AutopilotNext `json:"next,omitempty"`
	// The number of items that can start now.
	Ready int `json:"ready,omitempty" contract:"minimum=0"`
	// The number of items that wait for a blocker.
	Waiting int `json:"waiting,omitempty" contract:"minimum=0"`
	// The day when the work of the order ends, YYYY-MM-DD.
	ForecastEnd string `json:"forecastEnd,omitempty" contract:"format=date"`
	// Why on does not apply, for example the project is in pull request review mode.
	Refusal string `json:"refusal,omitempty"`
}

// Go-only: AutopilotHold is one step that waits for the end of a hold on its agents.
type AutopilotHold struct {
	Step   string   `json:"step" contract:"enum=plan|ship"` // plan or ship
	Agents []string `json:"agents"`
	// The latest end of the holds, when it is known.
	Until *time.Time `json:"until,omitempty" contract:"format=date-time"`
}

// AutopilotScope is the items that autopilot takes: the ready items of one epic, or a list of item keys.
type AutopilotScope struct {
	Epic string   `json:"epic,omitempty"`
	Keys []string `json:"keys,omitempty" contract:"maxItems=50"`
}

// AutopilotAsk is the ask of an agent to turn autopilot on, while it waits or just after you answered.
type AutopilotAsk struct {
	// waits: you did not answer. confirmed: you confirmed. declined: you declined.
	State string `json:"state" contract:"enum=waits|confirmed|declined"`
	// The agent that asked.
	Agent string `json:"agent"`
	// The time of the ask.
	At *time.Time `json:"at,omitempty" contract:"format=date-time"`
}

// Go-only: AutopilotRunning is one item in a slot.
type AutopilotRunning struct {
	Key string `json:"key"`
	// The step of the item: plan, ship or merge.
	Step string `json:"step,omitempty" contract:"enum=plan|ship|merge"`
	// The Runbook id of the step.
	Runbook string `json:"runbook,omitempty"`
	// The number of the step in the runbook, from 1.
	Position int `json:"position,omitempty" contract:"minimum=1"`
	// The number of steps in the runbook.
	Steps int `json:"steps,omitempty" contract:"minimum=1"`
	// The name of the step.
	StepName string `json:"stepName,omitempty"`
	// The agent of the step.
	Agent string `json:"agent,omitempty"`
	// The worktree group of the item.
	Group string `json:"group,omitempty"`
	// The start of the step.
	Since *time.Time `json:"since,omitempty" contract:"format=date-time"`
}

// Go-only: AutopilotNeedsYou is one item that waits for the user. Reason is a stop of store.json QueueAutopilotItem.
type AutopilotNeedsYou struct {
	Key string `json:"key"`
	// The step of the item: plan, ship or merge.
	Step string `json:"step,omitempty" contract:"enum=plan|ship|merge"`
	// Why the item waits: a stop of store.json QueueAutopilotItem.stop.
	Reason string `json:"reason,omitempty" contract:"minLength=1"`
	// A short note on the reason.
	Note string `json:"note,omitempty" contract:"maxLength=200"`
}

// Go-only: AutopilotLimited is an agent that holds the new starts: its account is at its limit, or the pace holds it
// (OVERSIRE-1145). Autopilot starts no run that uses it until the end of the hold. Why is limit (absent), ahead,
// reserve or failed.
type AutopilotLimited struct {
	Agent string `json:"agent"`
	// The end of the hold: the time when the limit resets, or the time when the account is back on pace.
	ResetsAt *time.Time `json:"resetsAt,omitempty" contract:"format=date-time"`
	// Why the start waits. limit: the account is at 100%. ahead: the account is ahead of the pace. reserve: the
	// account is at the reserve. failed: the read of the pace failed. Absent: limit.
	Why string `json:"why,omitempty" contract:"enum=limit|ahead|reserve|failed"`
}

// Go-only: AutopilotMerged is one item that autopilot merged today. What is code or plan+code. Took is in seconds.
type AutopilotMerged struct {
	Key string `json:"key"`
	// code: the item had a spec. plan+code: autopilot made the plan too.
	What string `json:"what,omitempty" contract:"enum=code|plan+code"`
	// The time of the merge.
	At *time.Time `json:"at,omitempty" contract:"format=date-time"`
	// Seconds from the start to the merge.
	Took int `json:"took,omitempty" contract:"minimum=0"`
}

// Go-only: AutopilotNext is one item that starts when a slot is free. Why is critical, slack or pinned. Run is plan-ship or ship.
type AutopilotNext struct {
	Key string `json:"key"`
	// Why the item is at this place: it is on the critical path, it has the least slack, or it is pinned.
	Why string `json:"why,omitempty" contract:"enum=critical|slack|pinned"`
	// The slack of the item in days, when why is slack.
	Slack int `json:"slack,omitempty"`
	// The steps of the item: plan then ship (an item with no spec), or ship only.
	Run string `json:"run,omitempty" contract:"enum=plan-ship|ship"`
}

// The data of the action autopilot.preview (autopilot on --dry-run, OVERSIRE-1097): the order, the runbooks, the
// merge rule, the stop rules and the forecast of a project. The call changes nothing. A refusal says why on does
// not apply.
//
//contract:app-call
type AutopilotPreview struct {
	// The identifier of the project, for example OVERSIRE.
	Project string `json:"project" contract:"minLength=1"`
	// The name of the project.
	Name string `json:"name,omitempty"`
	// The number of items that run at the same time.
	Slots int `json:"slots" contract:"minimum=1 maximum=4"`
	// auto: a plan that passes its review goes on to Ship. review: it stops for you.
	Plans string `json:"plans,omitempty" contract:"enum=auto|review"`
	// The items that start first, in the map order.
	Order []AutopilotOrderRow `json:"order"`
	// The ready items after the slots that the order does not list.
	MoreReady int `json:"moreReady,omitempty" contract:"minimum=0"`
	// The items that join the order when their blockers merge.
	Later int `json:"later,omitempty" contract:"minimum=0"`
	// The runbooks of the project. Absent: the project has no such runbook.
	Runbooks *AutopilotRunbooks `json:"runbooks,omitempty"`
	// The merge rule of the project.
	Merge *AutopilotMerge `json:"merge,omitempty"`
	// The stop rules, one line each.
	Stops []string `json:"stops,omitempty"`
	// The end of the global pause. A global pause holds the first start.
	AllPausedUntil *time.Time `json:"allPausedUntil,omitempty" contract:"format=date-time"`
	// The day when the work of the order ends, YYYY-MM-DD.
	ForecastEnd string `json:"forecastEnd,omitempty" contract:"format=date"`
	// Why on does not apply, for example the project is in pull request review mode.
	Refusal string `json:"refusal,omitempty"`
}

// Go-only: AutopilotOrderRow is one item of the order of the preview. Run is plan-ship or ship.
type AutopilotOrderRow struct {
	Key string `json:"key"`
	// The item is on the critical path.
	Critical bool `json:"critical,omitempty"`
	// The slack of the item in days.
	Slack int `json:"slack,omitempty"`
	// The number of items that wait on this item.
	Unblocks int `json:"unblocks,omitempty" contract:"minimum=0"`
	// The steps of the item: plan then ship (an item with no spec), or ship only.
	Run string `json:"run,omitempty" contract:"enum=plan-ship|ship"`
	// Where the session opens: the title of the Orca tab, or the worktree group.
	Place string `json:"place,omitempty"`
}

// AutopilotRunbooks are the runbooks of the project. A nil runbook: the project has no such runbook.
type AutopilotRunbooks struct {
	Plan *AutopilotRunbook `json:"plan,omitempty"`
	Ship *AutopilotRunbook `json:"ship,omitempty"`
}

// Go-only: AutopilotRunbook is one runbook of the preview.
type AutopilotRunbook struct {
	ID   string `json:"id" contract:"minLength=1"`
	Name string `json:"name,omitempty"`
	// The number of steps in the runbook.
	Steps int `json:"steps,omitempty" contract:"minimum=1"`
}

// AutopilotMerge is the merge rule of the project. Mode is local: autopilot merges on this Mac and never pushes.
type AutopilotMerge struct {
	// local: autopilot merges on this Mac and never pushes.
	Mode string `json:"mode" contract:"enum=local"`
	// The local merge method of the project, for example fast-forward or rebase.
	Method string `json:"method,omitempty"`
	// The base branch of the merge, for example main.
	Base string `json:"base,omitempty"`
}

// The data of the actions autopilot.list, autopilot.pauseAll and autopilot.resumeAll (OVERSIRE-1097): the global
// pause and one line for each project that has a switch. here is the status of the project of the folders of the
// call, when one matches.
//
//contract:app-call
type AutopilotOverview struct {
	// The end of the global pause. Absent or in the past: no global pause.
	AllPausedUntil *time.Time `json:"allPausedUntil,omitempty" contract:"format=date-time"`
	// The pause spec that the user chose, for example `until mon`.
	AllPauseSpec string `json:"allPauseSpec,omitempty"`
	// human, or the name of the agent, of the last change of the global pause.
	AllPausedBy string `json:"allPausedBy,omitempty"`
	// The status of the project of the folders of the call.
	Here *AutopilotStatus `json:"here,omitempty"`
	// One line for each project that has a switch.
	Projects []AutopilotProjectLine `json:"projects"`
}

// Go-only: AutopilotProjectLine is one project of the overview.
type AutopilotProjectLine struct {
	// The identifier of the project, for example OVERSIRE.
	Project string `json:"project" contract:"minLength=1"`
	// The name of the project.
	Name string `json:"name,omitempty"`
	// on, paused or off, as AutopilotStatus.state.
	State string `json:"state" contract:"enum=on|paused|off"`
	// Which pause holds when state is paused: the pause of the project, or the global pause.
	PausedBy string `json:"pausedBy,omitempty" contract:"enum=project|all"`
	// The end of the pause that holds.
	Until *time.Time `json:"until,omitempty" contract:"format=date-time"`
	// The number of items that run at the same time.
	Slots int `json:"slots,omitempty" contract:"minimum=1 maximum=4"`
	// The slots in use.
	Busy int `json:"busy,omitempty" contract:"minimum=0"`
	// The number of items that wait for you.
	NeedsYou int `json:"needsYou,omitempty" contract:"minimum=0"`
	// The number of items that autopilot merged today.
	MergedToday int `json:"mergedToday,omitempty" contract:"minimum=0"`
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
