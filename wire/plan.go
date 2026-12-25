package wire

import "time"

// ProjectPlan is the data of the action project.plan: the map and the timeline of one project (plan.json). A date is
// YYYY-MM-DD. Start is today. End is the last day of the open work.
type ProjectPlan struct {
	Project   string         `json:"project"`
	Start     string         `json:"start"`
	End       string         `json:"end"`
	Items     []PlanItem     `json:"items"` // each one after its blockers
	Epics     []PlanEpic     `json:"epics"` // the open epics
	External  []PlanExternal `json:"external"`
	Edges     []PlanLink     `json:"edges"`
	Relations PlanRelations  `json:"relations"`
}

// PlanItem is one item of the plan. A done item has no dates and no slack.
type PlanItem struct {
	Key        string   `json:"key"`
	Title      string   `json:"title"`
	URL        string   `json:"url,omitempty"`
	State      string   `json:"state"` // done, working, input, waits, nospec or ready
	Epic       string   `json:"epic"`  // the id of the epic, or ""
	Days       int      `json:"days"`
	Start      string   `json:"start,omitempty"`
	End        string   `json:"end,omitempty"` // the last day of the work
	Slack      *int     `json:"slack,omitempty"`
	Critical   bool     `json:"critical"`
	NoSpec     bool     `json:"noSpec"`
	Started    bool     `json:"started"`
	Planning   bool     `json:"planning"`
	Blockers   []string `json:"blockers"`   // open blockers in the plan
	Dependents []string `json:"dependents"` // open items that wait on the item, also of external
	External   []string `json:"external"`   // open blockers outside the plan
}

// PlanEpic is the progress of one open epic.
type PlanEpic struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
	Due   string `json:"due,omitempty"`
	Late  int    `json:"late"` // the days that the forecast ends after the due day
}

// PlanExternal is an item outside the plan that has a link with an item of the plan. An item that no loaded project
// has gives no title and no state.
type PlanExternal struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Project string `json:"project"`
	State   string `json:"state"` // the name of the status
}

// PlanLink is one drawn link: From blocks To.
type PlanLink struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// PlanRelations counts the relation reads of the plan.
type PlanRelations struct {
	Loaded int `json:"loaded"`
	Total  int `json:"total"`
	Failed int `json:"failed"`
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
