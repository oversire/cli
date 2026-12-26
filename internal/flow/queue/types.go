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

// Collection queue-lane-state. The id is the project. The queue writes it, not the user.
//
//contract:store
type QueueLaneState struct {
	// The store key of the project.
	Project string `json:"project"`
	// Item key of the last start in the lane.
	LastStarted string `json:"lastStarted,omitempty"`
	// Why the lane cannot start.
	Error     string    `json:"error,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// The start conditions of a queue entry, also the values of the start rule of a project.
const (
	QueueSlot     = "slot"
	QueueCIPassed = "ciPassed"
	QueueDone     = "done"
	QueueTonight  = "tonight"
)

// Collection queue-lanes. The id is the project.
//
//contract:store
type QueueLane struct {
	// The store key of the project.
	Project    string       `json:"project"` // ProjectRef.StoreKey
	Identifier string       `json:"identifier"`
	Entries    []QueueEntry `json:"entries"`
	// Pinned item keys, first first. A pin can name a ready item that is no entry. Absent: none.
	Pins []string `json:"pins,omitempty"` // the pinned item keys, the first first
}

// Go-only: QueueEntry is one item that waits in a lane.
//
//contract:store
type QueueEntry struct {
	// Item key, for example TOWERTAIL-2.
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Condition string    `json:"condition" contract:"enum=slot|ciPassed|done|tonight"`
	Added     time.Time `json:"added"`
	Source    string    `json:"source" contract:"enum=you|label|assignee"` // you, label or assignee
	// The Runbook id (runbook.json) that the start runs. Absent: one session.
	Runbook string `json:"runbook,omitempty" contract:"minLength=1"` // empty: one session
}

// Collection queue-triggers. The id is the key.
//
//contract:store
type QueueTrigger struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

// Collection planner-settings. The Planner settings of one project. The id is the project.
//
//contract:store
type PlannerSettings struct {
	// The store key of the project, the same as QueueLane.project.
	Project string `json:"project" contract:"minLength=1"`
	// off: no plan job; the gate still holds orders. hourly: at most one plan change each hour. live: a plan
	// change about 2 minutes after a change. Open set: an unknown mode acts as hourly.
	Mode string `json:"mode" contract:"minLength=1"`
	// Seconds. A held order older than this is a heldLong trigger.
	HoldLimit int `json:"holdLimit" contract:"minimum=60"`
	// The PlannerTrigger kinds that wake the Planner. Missing: all.
	Triggers []string `json:"triggers,omitempty"`
	// serial: two items do not hold the same feature area at the same time. parallel: they can. Core areas are
	// always serial.
	SharedFeature string `json:"sharedFeature" contract:"enum=serial|parallel"` // serial or parallel
	// The number of items that run at the same time.
	Slots     int       `json:"slots" contract:"minimum=1 maximum=10"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// The states of the ask of an agent to turn autopilot on.
const (
	askWaits     = "waits"
	askConfirmed = "confirmed"
	askDeclined  = "declined"
)

// Collection queue-autopilot. The id is the project (ProjectRef.storeKey). The user and agents write it through
// the autopilot actions. The engine does not write it, except `scope-done` (see below).
//
//contract:store
type QueueAutopilot struct {
	// The store key of the project, the same as QueueLane.project.
	Project string `json:"project" contract:"minLength=1"` // ProjectRef.StoreKey
	// The identifier of the project, for example OVERSIRE.
	Identifier string `json:"identifier"`
	// on: autopilot takes the ready items in the slots. off: it starts nothing. A pause keeps the mode on.
	Mode string `json:"mode" contract:"enum=on|off"` // on or off
	// The end of the pause of the project. Absent or in the past: no pause.
	PausedUntil *time.Time `json:"pausedUntil,omitempty"`
	// The items that autopilot takes. Absent: the whole project, and it stays on. epic: the ready items of that
	// epic. keys: only these items. A scope that is done turns the mode to off: the engine writes it (scope-done).
	Scope *AutopilotScope `json:"scope,omitempty"`
	// auto: a plan that passes its review goes on to Ship. review: it stops for you. Absent: auto.
	Plans string `json:"plans,omitempty" contract:"enum=auto|review"` // auto or review; empty: auto
	// Agents turn autopilot on for this project with no question. Absent: false.
	AgentsMay bool `json:"agentsMay,omitempty"`
	// The time of the last turn on.
	Since *time.Time `json:"since,omitempty"`
	// human, or the name of the agent, of the last change.
	By        string    `json:"by,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
	// The ask of an agent to turn autopilot on. It waits for the answer of a person (autopilot.answer).
	Ask *QueueAutopilotAsk `json:"ask,omitempty"`
}

// QueueAutopilotAsk is the ask of an agent to turn autopilot on, with the options of its call. At is the time of the
// ask, then of the answer.
type QueueAutopilotAsk struct {
	Agent string `json:"agent" contract:"minLength=1"`
	// The time of the ask, then of the answer.
	At    time.Time `json:"at"`
	State string    `json:"state" contract:"enum=waits|confirmed|declined"` // waits, confirmed or declined
	Slots int       `json:"slots,omitempty" contract:"minimum=1 maximum=4"`
	Epic  string    `json:"epic,omitempty"`
	Keys  []string  `json:"keys,omitempty" contract:"maxItems=50"`
	Plans string    `json:"plans,omitempty" contract:"enum=auto|review"`
}

// Collection queue-autopilot-items. The id is the item key. One record for each item that autopilot took. The
// automation owner writes it.
//
//contract:store
type QueueAutopilotItem struct {
	// Item key, upper case, the same as the id.
	Key string `json:"key"`
	// The store key of the project.
	Project string `json:"project"` // ProjectRef.StoreKey
	// The step of the item. plan: the Plan runbook (an item with no spec). ship: the Ship runbook. merge: the
	// local merge and the close.
	Step string `json:"step" contract:"enum=plan|ship|merge"` // plan, ship or merge
	// running: the step runs. waits: the item needs you. stopped: autopilot stopped the item (stop says why).
	// merged: the merge and the close are done. skipped: you skipped the item until the next turn on.
	State string `json:"state" contract:"enum=running|waits|stopped|merged|skipped"` // running, waits, stopped, merged or skipped
	// Why autopilot stopped the item. Open set: decision (a gate waits for you), blocked (a failed test),
	// review-gaps, step-ended (a step ended with no verdict), merge-conflict, account-limit, start-failed,
	// plan-review (the plan stops for you).
	Stop string `json:"stop,omitempty" contract:"minLength=1"`
	// A short note on the stop or the wait. No agent text.
	Note string `json:"note,omitempty" contract:"maxLength=200"`
	// The RunbookRun id of the step.
	Run       string    `json:"run,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Collection queue-autopilot-global. One record with the id `all`. The global pause of autopilot in all projects.
// The user and agents write it through `autopilot.pauseAll` and `autopilot.resumeAll`. The engine does not write
// it.
//
//contract:store
type QueueAutopilotGlobal struct {
	ID string `json:"id" contract:"const=all"`
	// The end of the global pause. Absent or in the past: no global pause. The global pause wins over the state of
	// each project, and the switches stay.
	PausedUntil *time.Time `json:"pausedUntil,omitempty"`
	// The pause spec that the user chose, for example `until mon`.
	Spec string `json:"spec,omitempty"`
	// human, or the name of the agent, of the last change.
	By        string    `json:"by,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Collection suggestions.
//
// Go-only: the queue reads the plan changes and decides them.
//
//contract:suggestion
type Suggestion struct {
	ID      string          `json:"id" contract:"minLength=1"`
	Subject json.RawMessage `json:"subject" contract:"ref=refs.SubjectRef"`
	// The Job kind. Open set: triage, failureReason, digest, changeSummary, tidy, memoryUpkeep, plan.
	Kind  string `json:"kind"`
	Title string `json:"title"`
	// Markdown.
	Body string `json:"body"`
	// Missing: the suggestion only informs. Accept then sets it to done. A reader that does not know the proposal
	// type keeps it as it is. Schema 1 had the type sequence. A schema 2 reader keeps it as an unknown type. The
	// hub does not write it.
	Proposal json.RawMessage `json:"proposal,omitempty" contract:"ref=Proposal"`
	State    string          `json:"state" contract:"ref=SuggestionState"`
	// Subject, kind and subject version. A job does not write a second open suggestion with the same key.
	DedupeKey string `json:"dedupeKey" contract:"minLength=1"`
	// The vendor version of the subject, for example its updatedAt or head SHA. An open plan change keeps its id
	// and gets a new subjectVersion when a new trigger updates it.
	SubjectVersion string     `json:"subjectVersion"`
	CreatedAt      time.Time  `json:"createdAt"`
	ExpiresAt      time.Time  `json:"expiresAt"`
	DecidedAt      *time.Time `json:"decidedAt,omitempty"`
	// The device id that accepted or dismissed.
	DecidedBy string `json:"decidedBy,omitempty"`
	// The JobRun id that wrote the suggestion.
	JobRun string `json:"jobRun,omitempty"`
	// Why the accepted proposal failed.
	Error string `json:"error,omitempty"`
	// Set with state accepted. On accept, the hub drops these lines from the proposal, saves the edited proposal
	// and removes the edit.
	Edit *SuggestionEdit `json:"edit,omitempty"`
}

// What the user removed before Accept. The user can only remove lines, never add text. Only a plan proposal takes
// an edit.
//
//contract:suggestion
type SuggestionEdit struct {
	// The indexes of the proposal lines to drop.
	Drop []int `json:"drop" contract:"items.minimum=0"`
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

// The data of the action queue.view: the queue of each project.
//
//contract:plan
type QueueView struct {
	// The end of the pause of all projects.
	PausedUntil *time.Time     `json:"pausedUntil,omitempty" contract:"format=date-time"`
	Projects    []QueueProject `json:"projects"`
}

// Go-only: QueueProject is one project of the queue pages. PlanError tells why the map order is not known.
//
//contract:plan
type QueueProject struct {
	// The identifier of the project.
	Key       string          `json:"key"`
	Name      string          `json:"name"`
	Slots     int             `json:"slots"`
	Autopilot AutopilotStatus `json:"autopilot"`
	Lane      QueueViewLane   `json:"lane"`
	// The open items of the map in queue order.
	Order       []QueueOrderRow   `json:"order"`
	Needs       []QueueNeed       `json:"needs"`
	Merged      []QueueMerged     `json:"merged"`
	Suggestions []QueuePlanChange `json:"suggestions"`
	// Why the map order is not known.
	PlanError string `json:"planError,omitempty"`
}

// Go-only: QueueViewLane is the lane of a project: what runs, the pins and the entries in queue order.
//
//contract:plan
type QueueViewLane struct {
	Running   []QueueItem `json:"running"`
	Pins      []string    `json:"pins"`
	StartWhen string      `json:"startWhen"`
	AfterPlan string      `json:"afterPlan"`
	Error     string      `json:"error,omitempty"`
	// In queue order.
	Entries []QueueViewEntry `json:"entries"`
}

// Go-only: QueueItem is an item with its title.
//
//contract:plan
type QueueItem struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// Go-only: QueueViewEntry is one entry of a lane. Held: a blocker, its state or its area stops the start.
//
//contract:plan
type QueueViewEntry struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Pinned bool   `json:"pinned"`
	Why    string `json:"why"`
	// Why it does not start now.
	Waits string `json:"waits,omitempty"`
	// A blocker, its state or its area stops the start.
	Held bool `json:"held,omitempty"`
}

// Go-only: QueueOrderRow is one open item of the map. Why is pinned, critical, slack or not planned.
//
//contract:plan
type QueueOrderRow struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Hold  string `json:"hold,omitempty"`
	// pinned, critical, slack or not planned.
	Why      string `json:"why"`
	Slack    *int   `json:"slack,omitempty"`
	Unblocks int    `json:"unblocks"`
}

// Go-only: QueueNeed is one item that waits for the user. Reason is input, or a stop of autopilot.
//
//contract:plan
type QueueNeed struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Step  string `json:"step,omitempty"`
	// input, or a stop of autopilot.
	Reason string `json:"reason"`
	Note   string `json:"note,omitempty"`
}

// Go-only: QueueMerged is one item that autopilot merged today.
//
//contract:plan
type QueueMerged struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	// code or plan+code.
	What string     `json:"what,omitempty"`
	At   *time.Time `json:"at,omitempty" contract:"format=date-time"`
}

// Go-only: QueuePlanChange is one open suggestion of the Planner.
//
//contract:plan
type QueuePlanChange struct {
	ID        string          `json:"id"`
	CreatedAt time.Time       `json:"createdAt" contract:"format=date-time"`
	Overlaps  string          `json:"overlaps,omitempty"`
	Lines     []QueuePlanLine `json:"lines"`
}

// Go-only: QueuePlanLine is one line of a suggestion. plan.accept drops a line by its index.
//
//contract:plan
type QueuePlanLine struct {
	Index  int    `json:"index"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
}
