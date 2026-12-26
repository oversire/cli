package wire

import (
	"time"

	"github.com/oversire/cli/internal/tracker/work"
)

// The map and the timeline of a project (plan.json), which internal/tracker/work holds.
type (
	ProjectPlan   = work.ProjectPlan
	PlanItem      = work.PlanItem
	PlanEpic      = work.PlanEpic
	PlanExternal  = work.PlanExternal
	PlanLink      = work.PlanLink
	PlanRelations = work.PlanRelations
)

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
