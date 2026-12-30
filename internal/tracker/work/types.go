// Package work answers about the loaded work: projects, items, epics, intake, the plan and the rows that wait for the
// user (OVERSIRE-1259, OVERSIRE-1338).
package work

import (
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
)

// Why a row waits for the user, in rank order. Open set.
//
//contract:work open
type NeedsKind string

const (
	NeedsQuestion     NeedsKind = "question"
	NeedsPermission   NeedsKind = "permission"
	NeedsGate         NeedsKind = "gate"
	NeedsInput        NeedsKind = "needsInput"
	NeedsBlocked      NeedsKind = "blocked"
	NeedsStepEnded    NeedsKind = "stepEnded"
	NeedsRoundLimit   NeedsKind = "roundLimit"
	NeedsUsageLimit   NeedsKind = "usageLimit"
	NeedsStuck        NeedsKind = "stuck"
	NeedsNotFinished  NeedsKind = "notFinished"
	NeedsOpenSubItems NeedsKind = "openSubItems"
	NeedsDone         NeedsKind = "done"
	NeedsRunFailed    NeedsKind = "runFailed"
	NeedsRunsStuck    NeedsKind = "runsStuck"
	NeedsReview       NeedsKind = "review"
	NeedsMention      NeedsKind = "mention"
)

// One button of a row. With no path, the button opens the page of the row.
//
//contract:work
type NeedsAct struct {
	Label string `json:"label"`
	// A POST route of the daemon.
	Path string `json:"path,omitempty" contract:"pattern=^/v1/"`
	// The body of the POST.
	Body map[string]any `json:"body,omitempty"`
	// Ask this question before the POST.
	Ask string `json:"ask,omitempty"`
}

// Go-only: NeedsRow is one thing that waits for the user.
//
//contract:work
type NeedsRow struct {
	// kind|key|seconds. A new event gives a new id, so a snooze does not hide it.
	ID   string    `json:"id"`
	Kind NeedsKind `json:"kind"`
	// An item key, or a name of a run, a pull request or a repo. A question with no item has the folder of its session.
	Key string `json:"key"`
	// The title of the item. A question with no item has the name of its session. Empty: not known.
	Title  string `json:"title"`
	Reason string `json:"reason"`
	// A second line. A row of a different machine names it here.
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at" contract:"format=date-time"`
	// The web page, a path below /ui/, or the address of a pull request.
	Page string `json:"page"`
	// A session works on the failed run.
	Watched bool       `json:"watched,omitempty"`
	Acts    []NeedsAct `json:"acts"`
}

// Subject names what the row is of: its key, or the page of a question with no item. Two such questions can have one
// key, the folder.
func (r NeedsRow) Subject() string {
	if r.Kind == NeedsQuestion || r.Kind == NeedsPermission {
		if key, err := session.NormalKey(r.Key); err != nil || key != r.Key {
			return r.Page
		}
	}
	return r.Key
}

// The answer of GET /v1/needs: one row for each key, the most urgent first. Each question with no item has its row.
//
//contract:work
type NeedsList struct {
	Rows []NeedsRow `json:"rows"`
	// The sessions that work now.
	Working int `json:"working" contract:"minimum=0"`
	// The rows where an agent waits for the user.
	Waiting int `json:"waiting" contract:"minimum=0"`
}

// The body of POST /v1/needs/snooze. No hours: one day.
//
//contract:work
type NeedsSnooze struct {
	ID    string `json:"id"`
	Hours int    `json:"hours,omitempty" contract:"minimum=0 maximum=8760"`
}

// Collection snoozes.
//
//contract:store
type Snooze struct {
	ID      string           `json:"id"`
	Subject event.SubjectRef `json:"subject"`
	Until   time.Time        `json:"until"`
}

// The mark of a key or of a line: merged, failed, yours, works, todo, release or note. Open set. A page shows each
// mark with a shape and a word.
//
//contract:work open
type CatchMark string

const (
	CatchMerged  CatchMark = "merged"
	CatchFailed  CatchMark = "failed"
	CatchYours   CatchMark = "yours"
	CatchWorks   CatchMark = "works"
	CatchTodo    CatchMark = "todo"
	CatchRelease CatchMark = "release"
	CatchNote    CatchMark = "note"
)

// CatchAction is the button of the Now line.
type CatchAction string

const (
	CatchReviewCode CatchAction = "reviewCode"
	CatchReviewPlan CatchAction = "reviewPlan"
	CatchAnswer     CatchAction = "answer"
	CatchContinue   CatchAction = "continueSession"
)

// CatchPendingKind is the kind of a pending point.
type CatchPendingKind string

const (
	CatchPendingReview    CatchPendingKind = "review"
	CatchPendingQuestion  CatchPendingKind = "question"
	CatchPendingChoice    CatchPendingKind = "choice"
	CatchPendingNotPushed CatchPendingKind = "notPushed"
)

// Go-only: CatchUp is where an item and its sub-items stand (GET /v1/items/{key}/catch-up).
//
//contract:work
type CatchUp struct {
	Now *CatchNow `json:"now,omitempty"`
	// One row for each sub-item.
	Board   []CatchRow     `json:"board"`
	Pending []CatchPending `json:"pending"`
	// The last look of the user.
	Since *time.Time `json:"since,omitempty" contract:"format=date-time"`
	// Nothing is new since the last look.
	Folded    bool         `json:"folded"`
	Counts    CatchCounts  `json:"counts"`
	Lines     []CatchLine  `json:"lines"`
	LastWords *CatchWords  `json:"lastWords,omitempty"`
	Decided   []CatchLine  `json:"decided"`
	Status    *CatchStatus `json:"status,omitempty"`
	Recap     *CatchRecap  `json:"recap,omitempty"`
}

//contract:work
type CatchNow struct {
	Mark  CatchMark `json:"mark"`
	Key   string    `json:"key"`
	Text  string    `json:"text"`
	Since time.Time `json:"since" contract:"format=date-time"`
	// The button: reviewCode, reviewPlan, answer or continueSession. Open set.
	Action CatchAction `json:"action,omitempty" contract:"open"`
}

// Go-only: CatchRow is one sub-item.
//
//contract:work
type CatchRow struct {
	Key   string     `json:"key"`
	Title string     `json:"title"`
	Mark  CatchMark  `json:"mark"`
	Note  string     `json:"note"`
	At    *time.Time `json:"at,omitempty" contract:"format=date-time"`
	// The release tags that hold the key.
	Ships []string `json:"ships"`
}

//contract:work
type CatchPending struct {
	// review, question, choice or notPushed. Open set.
	Kind  CatchPendingKind `json:"kind" contract:"open"`
	Key   string           `json:"key,omitempty"`
	Text  string           `json:"text"`
	Yours bool             `json:"yours"`
	Event string           `json:"event,omitempty"`
	// The id of a choice, for confirm.
	ID     string `json:"id,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Go-only: CatchCounts counts the rows since the last look. A zero is also an answer.
//
//contract:work
type CatchCounts struct {
	Commits   int `json:"commits" contract:"minimum=0"`
	CIFails   int `json:"ciFails" contract:"minimum=0"`
	CIFixed   int `json:"ciFixed" contract:"minimum=0"`
	Releases  int `json:"releases" contract:"minimum=0"`
	Merges    int `json:"merges" contract:"minimum=0"`
	Questions int `json:"questions" contract:"minimum=0"`
}

// Go-only: CatchLine is a line about some event rows.
//
//contract:work
type CatchLine struct {
	Mark CatchMark  `json:"mark"`
	Text string     `json:"text"`
	At   *time.Time `json:"at,omitempty" contract:"format=date-time"`
	// The event rows of the line.
	IDs    []string `json:"ids"`
	Reason string   `json:"reason,omitempty"`
}

// Go-only: CatchWords are the last words of the user.
//
//contract:work
type CatchWords struct {
	Text string `json:"text"`
	Key  string `json:"key"`
	// The event kind.
	Kind string    `json:"kind"`
	At   time.Time `json:"at" contract:"format=date-time"`
}

// Go-only: CatchStatus is the status that the AI wrote for the session of the item.
//
//contract:work
type CatchStatus struct {
	State    string `json:"state"`
	Headline string `json:"headline"`
	// What only the user can do.
	Steps   []CatchStep `json:"steps"`
	At      time.Time   `json:"at" contract:"format=date-time"`
	ByAI    bool        `json:"byAI"`
	Handled string      `json:"handled"`
}

//contract:work
type CatchStep struct {
	Text string `json:"text"`
	Kind string `json:"kind"`
}

// The AI text of the rows since the last look. Its agent choices are pending points.
//
//contract:work
type CatchRecap struct {
	Lines   []CatchLine `json:"lines"`
	Decided []CatchLine `json:"decided"`
	At      time.Time   `json:"at" contract:"format=date-time"`
}

// Go-only: CatchConfirm confirms one agent choice of the recap.
//
//contract:work
type CatchConfirm struct {
	ID string `json:"id"`
}

// Go-only: ItemRow is one item of item.list.
//
//contract:work
type ItemRow struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	URL       string   `json:"url"`
	Project   string   `json:"project"`
	Status    string   `json:"status,omitempty"`
	StatusID  string   `json:"statusId,omitempty"`
	Group     string   `json:"group"`
	Priority  string   `json:"priority,omitempty"`
	Assignees []string `json:"assignees"`
	Labels    []string `json:"labels"`
	Parent    string   `json:"parent,omitempty"`
	// The short ID of the epic.
	Epic      string `json:"epic,omitempty"`
	UpdatedAt string `json:"updatedAt"`
	CreatedAt string `json:"createdAt,omitempty"`
	StartDate string `json:"startDate,omitempty"`
	DueDate   string `json:"dueDate,omitempty"`
	Estimate  string `json:"estimate,omitempty"`
	Favorite  bool   `json:"favorite,omitempty"`
	Unread    bool   `json:"unread,omitempty"`
	SubDone   int    `json:"subDone,omitempty"`
	SubTotal  int    `json:"subTotal,omitempty"`
	// The changes that the tracker does not have. Not set: it has them all.
	Unsent *Unsent `json:"unsent,omitempty"`
	// Only with the filter epic.
	DoneAt string `json:"doneAt,omitempty"`
	// Only with the filter epic.
	BlockedBy []string `json:"blockedBy,omitempty"`
	// Only with the filter epic.
	Blocks []string `json:"blocks,omitempty"`
}

// Go-only: Unsent tells which changes of an item or an epic its tracker does not have.
//
//contract:work
type Unsent struct {
	// The name of the tracker, for example Big Timer.
	Tracker string `json:"tracker"`
	// The changes that wait: each field and each comment is one. 0: there are only refused changes.
	Count int `json:"count"`
	// The fields that wait. Of an item: status, priority, assignees, labels, title, body, parent, startDate, dueDate,
	// estimate, relations, links, files, epic. Of an epic: title, goal, state, targetDate, startDate, lead, health, note.
	Fields   []string `json:"fields,omitempty"`
	Comments int      `json:"comments,omitempty"`
	// The time of the oldest change that waits.
	Since   string `json:"since,omitempty"`
	NextTry string `json:"nextTry,omitempty"`
	// Why the last try failed.
	Reason  string          `json:"reason,omitempty"`
	Refused []RefusedChange `json:"refused,omitempty"`
}

// Go-only: RefusedChange is a change that the tracker refused after the command gave its answer. The item or the epic
// has the value of the tracker again.
//
//contract:work
type RefusedChange struct {
	ID string `json:"id"`
	// The change, for example: state to Done.
	Text string `json:"text"`
	// What the item has now, for example: The state is In Review again.
	Now string `json:"now,omitempty"`
	// The words of the tracker.
	Reason string `json:"reason"`
	At     string `json:"at"`
}

// The data of item.list.
//
//contract:work
type ItemList struct {
	Items []ItemRow `json:"items"`
	Total int       `json:"total"`
	// What the byte limit left out.
	Cut string `json:"cut,omitempty"`
}

// The data of item.get. The fields after commentsNote come only with full.
//
//contract:work
type ItemView struct {
	ItemRow
	Body         string           `json:"body,omitempty"`
	SubItems     []SubItemRow     `json:"subItems"`
	Revision     int64            `json:"revision,omitempty"`
	CommentCount int              `json:"commentCount"`
	LastComment  *LastComment     `json:"lastComment,omitempty"`
	CommentsNote string           `json:"commentsNote,omitempty"`
	Comments     []ItemComment    `json:"comments,omitempty"`
	Links        []string         `json:"links,omitempty"`
	Attachments  []ItemAttachment `json:"attachments,omitempty"`
	Relations    []ItemRelated    `json:"relations,omitempty"`
	Areas        []string         `json:"areas,omitempty"`
	// The source of a picture in the Markdown to its path on the daemon.
	Images     map[string]string `json:"images,omitempty"` // the source in the Markdown → the path of the picture
	Siblings   []SubItemRow      `json:"siblings,omitempty"`
	ParentInfo *ParentInfo       `json:"parentInfo,omitempty"`
	EpicInfo   *EpicInfo         `json:"epicInfo,omitempty"`
	// The parts that did not load.
	Notes []string `json:"notes,omitempty"`
	Cut   string   `json:"cut,omitempty"`
	// The changes that the tracker has: commentEdit, linkRemove, attachmentRemove, itemRemove.
	Can     []string     `json:"can,omitempty"` // the changes that the tracker has, of commentEdit, linkRemove, attachmentRemove, itemRemove
	Deleted *ItemDeleted `json:"deleted,omitempty"`
}

// Go-only: ItemDeleted tells who deleted an item, and the last time for a restore.
//
//contract:work
type ItemDeleted struct {
	By    string `json:"by,omitempty"`
	Agent string `json:"agent,omitempty"`
	At    string `json:"at"`
	Until string `json:"until"`
}

// Go-only: SubItemRow is a sub-item or a sibling.
//
//contract:work
type SubItemRow struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Status   string `json:"status,omitempty"`
	StatusID string `json:"statusId,omitempty"`
	Done     bool   `json:"done"`
	Unsent   string `json:"unsent,omitempty"` // the name of the tracker, when it does not have a change of the item yet
}

// Go-only: LastComment is the newest comment of an item.
//
//contract:work
type LastComment struct {
	ID        string `json:"id"`
	Author    string `json:"author,omitempty"`
	CreatedAt string `json:"createdAt"`
	URL       string `json:"url"`
	Body      string `json:"body,omitempty"`
}

//contract:work
type ItemComment struct {
	ID     string `json:"id"`
	Author string `json:"author,omitempty"`
	Agent  string `json:"agent,omitempty"` // the agent that wrote for the author
	At     string `json:"at"`
	Edited bool   `json:"edited,omitempty"`
	Body   string `json:"body"`
	URL    string `json:"url"`
	// The tracker does not have it yet. The id is that of the change.
	Unsent bool `json:"unsent,omitempty"`
}

// Go-only: ItemAttachment is a file of an item. The URL is a signed link that ends after some time.
//
//contract:work
type ItemAttachment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType,omitempty"`
	At       string `json:"at,omitempty"`
	// A signed link that ends after some time.
	URL string `json:"url,omitempty"`
}

// Go-only: ItemRelated is a relation of an item with the facts of the other item.
//
//contract:work
type ItemRelated struct {
	Kind  source.RelationKind `json:"kind"`
	Key   string              `json:"key"`
	Title string              `json:"title"`
	Done  bool                `json:"done"`
}

// Go-only: ParentInfo is the parent of an item and the progress of its sub-items.
//
//contract:work
type ParentInfo struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status,omitempty"`
	Closed bool   `json:"closed"`
	Done   int    `json:"done"`
	Total  int    `json:"total"`
}

// Go-only: EpicInfo is the epic of an item and its progress.
//
//contract:work
type EpicInfo struct {
	ID         string `json:"id"`
	ShortID    string `json:"shortId"`
	Title      string `json:"title"`
	Done       int    `json:"done"`
	Total      int    `json:"total"`
	TargetDate string `json:"targetDate,omitempty"`
}

// Go-only: ProjectRow is a tracked project of project.list.
//
//contract:work
type ProjectRow struct {
	Identifier string `json:"identifier"`
	Name       string `json:"name"`
	Account    string `json:"account"`
	Vendor     string `json:"vendor"`
	URL        string `json:"url"`
	Open       int    `json:"open"`
	InProgress int    `json:"inProgress"`
	Blocked    int    `json:"blocked"`
}

// The data of project.list.
//
//contract:work
type ProjectList struct {
	Projects []ProjectRow `json:"projects"`
}

// One row of epic.list.
//
//contract:work
type EpicRow struct {
	Project string `json:"project"`
	ID      string `json:"id"`
	ShortID string `json:"shortId"`
	// The item of the event rows of the epic.
	EventKey     string   `json:"eventKey"`
	Title        string   `json:"title"`
	State        string   `json:"state"`
	Progress     string   `json:"progress"` // "3 of 5 done"
	Next         []string `json:"next"`
	Started      int      `json:"started"`
	Total        int      `json:"total"`
	Done         int      `json:"done"`
	LateDays     int      `json:"lateDays,omitempty"`
	ReadyToClose bool     `json:"readyToClose,omitempty"`
	Health       string   `json:"health,omitempty"`
	TargetDate   string   `json:"targetDate,omitempty"`
	Lead         string   `json:"lead,omitempty"`
	// You lead it, or an item of it is yours.
	Mine bool `json:"mine,omitempty"`
	// The changes that the tracker does not have. Not set: it has them all.
	Unsent *Unsent `json:"unsent,omitempty"`
}

// The data of epic.show.
//
//contract:work
type EpicView struct {
	Project    string         `json:"project"`
	ID         string         `json:"id"`
	ShortID    string         `json:"shortId"`
	EventKey   string         `json:"eventKey"`
	Title      string         `json:"title"`
	State      string         `json:"state"`
	URL        string         `json:"url"`
	Goal       string         `json:"goal,omitempty"`
	Health     string         `json:"health,omitempty"`
	StartDate  string         `json:"startDate,omitempty"`
	TargetDate string         `json:"targetDate,omitempty"`
	LateDays   int            `json:"lateDays,omitempty"`
	Lead       string         `json:"lead,omitempty"`
	Mine       bool           `json:"mine,omitempty"`
	Progress   EpicProgress   `json:"progress"`
	Forecast   EpicForecast   `json:"forecast"`
	Relations  RelationCounts `json:"relations"`
	// The keys of the done members.
	Done    []string     `json:"done"`
	Steps   []EpicStep   `json:"steps"`
	Members []EpicMember `json:"members"`
	// All links between the members, done or not. from blocks to.
	Links []PlanLink `json:"links,omitempty"`
	Next  string     `json:"next,omitempty"`
	// The changes that the tracker does not have. Not set: it has them all.
	Unsent *Unsent `json:"unsent,omitempty"`
}

//contract:work
type EpicProgress struct {
	Done         int  `json:"done"`
	Total        int  `json:"total"`
	Open         int  `json:"open"`
	Started      int  `json:"started"`
	ReadyToClose bool `json:"readyToClose"`
}

// Days as YYYY-MM-DD.
//
// Go-only: End is the last day of the open work.
//
//contract:work
type EpicForecast struct {
	Start  string `json:"start"`
	End    string `json:"end,omitempty"`
	LateBy *int   `json:"lateBy,omitempty"`
}

// Go-only: RelationCounts counts the items whose relations loaded.
//
//contract:work
type RelationCounts struct {
	Loaded int `json:"loaded"`
	Total  int `json:"total"`
	Failed int `json:"failed"`
}

// Go-only: EpicStep is one numbered open step.
//
//contract:work
type EpicStep struct {
	Number      int    `json:"number"`
	Key         string `json:"key"`
	Title       string `json:"title"`
	State       string `json:"state"`
	WaitsOnStep int    `json:"waitsOnStep,omitempty"`
	WaitsOnKey  string `json:"waitsOnKey,omitempty"`
	Start       string `json:"start,omitempty"`
	End         string `json:"end,omitempty"`
	Slack       *int   `json:"slack,omitempty"`
	Critical    bool   `json:"critical,omitempty"`
}

//contract:work
type EpicMember struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status,omitempty"`
	State  string `json:"state,omitempty"`
}

// The data of item.draft.
//
//contract:work emptyRequired
type ItemDraft struct {
	Title        string   `json:"title,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"`
	// Field name to option name.
	Fields  map[string]string `json:"fields,omitempty"` // field name → option name
	Project string            `json:"project,omitempty"`
	Reason  string            `json:"reason,omitempty"`
	// Of the mode tidy.
	Body string `json:"body,omitempty"`
}

// Go-only: CIDigest is the digest of one day. An empty day means that there is no digest.
//
//contract:work
type CIDigest struct {
	// Empty when there is no digest.
	Day     string   `json:"day"`
	Facts   []string `json:"facts"`
	Summary string   `json:"summary,omitempty"`
}

// The data of the action project.plan: the map and the timeline of one project.
//
//contract:plan
type ProjectPlan struct {
	Project string `json:"project"`
	// Today.
	Start string `json:"start" contract:"format=date"`
	// The last day of the open work.
	End string `json:"end" contract:"format=date"`
	// Each one after its blockers.
	Items []PlanItem `json:"items"`
	// The open epics.
	Epics    []PlanEpic     `json:"epics"`
	External []PlanExternal `json:"external"`
	// The drawn links. A link that a longer path also gives is not one.
	Edges     []PlanLink    `json:"edges"`
	Relations PlanRelations `json:"relations"`
}

// Go-only: PlanItem is one item of the plan. A done item has no dates and no slack.
//
//contract:plan
type PlanItem struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	URL   string `json:"url,omitempty"`
	State string `json:"state" contract:"enum=done|working|input|waits|nospec|ready"` // done, working, input, waits, nospec or ready
	// The id of the epic. Empty: no epic.
	Epic string `json:"epic"` // the id of the epic, or ""
	Days int    `json:"days"`
	// A done item has no dates and no slack.
	Start string `json:"start,omitempty" contract:"format=date"`
	// The last day of the work.
	End      string `json:"end,omitempty" contract:"format=date"`
	Slack    *int   `json:"slack,omitempty"`
	Critical bool   `json:"critical"`
	NoSpec   bool   `json:"noSpec"`
	Started  bool   `json:"started"`
	// A run of the Plan runbook is open.
	Planning bool `json:"planning"`
	// Open blockers in the plan.
	Blockers []string `json:"blockers"`
	// Open items that wait on the item, also keys of external.
	Dependents []string `json:"dependents"` // open items that wait on the item, also of external
	// Open blockers outside the plan.
	External []string `json:"external"`
}

// Go-only: PlanEpic is the progress of one open epic.
//
//contract:plan
type PlanEpic struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
	Due   string `json:"due,omitempty" contract:"format=date"`
	// The days that the forecast ends after the due day.
	Late int `json:"late"`
}

// An item outside the plan with a link to it. An item that no loaded project has gives no title and no state.
//
//contract:plan
type PlanExternal struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Project string `json:"project"`
	// The name of the status.
	State string `json:"state"`
}

// from blocks to.
//
//contract:plan
type PlanLink struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// The relation reads of the plan.
//
//contract:plan
type PlanRelations struct {
	Loaded int `json:"loaded"`
	Total  int `json:"total"`
	Failed int `json:"failed"`
}

// One intake item. detail adds body and labels. A call for one item with detail adds attachments, images and
// session.
//
//contract:intake
type IntakeRow struct {
	// The project identifier, for example OVERSIRE.
	Project string `json:"project"` // the identifier
	// The name of the tracker, for example Plane.
	Tracker string `json:"tracker"` // its name
	// The intake item id.
	ID         string `json:"id"`
	WorkItemID string `json:"workItemId"`
	Title      string `json:"title"`
	CreatedAt  string `json:"createdAt" contract:"format=date-time"`
	Status     string `json:"status" contract:"enum=pending|snoozed"` // pending or snoozed
	Key        string `json:"key,omitempty"`
	// The intake page of the tracker.
	URL          string `json:"url,omitempty"`
	Priority     string `json:"priority,omitempty"`
	Author       string `json:"author,omitempty"`
	Source       string `json:"source,omitempty"`
	SnoozedUntil string `json:"snoozedUntil,omitempty" contract:"format=date-time"`
	// The Markdown description.
	Body *string `json:"body,omitempty"`
	// Label names.
	Labels      []string         `json:"labels,omitzero"`
	Attachments []ItemAttachment `json:"attachments,omitempty"`
	// The address on the daemon of each picture of the body, by asset id.
	Images map[string]string `json:"images,omitempty"` // by asset id: the address on the daemon
	// The live session of the item. An Enhance session does not count.
	Session string `json:"session,omitempty"` // the live session, not an Enhance session
	// The state of the Enhance of the item: running, ready, failed or applied.
	Enhance string `json:"enhance,omitempty"`
}

// Go-only: IntakeList is the data of intake.list.
//
//contract:intake
type IntakeList struct {
	Items []IntakeRow `json:"items"`
	// The count of the items before the limit.
	Total int `json:"total" contract:"minimum=0"`
}

// Collection memory.
//
//contract:memory
type MemoryEntry struct {
	ID    string `json:"id" contract:"minLength=1"`
	Scope string `json:"scope" contract:"ref=MemoryScope"` // user, project or subject
	// The project or the subject. Missing for scope user.
	ScopeRef *event.SubjectRef `json:"scopeRef,omitempty"`
	Text     string            `json:"text" contract:"minLength=1 maxLength=500"`
	Kind     string            `json:"kind,omitempty" contract:"ref=MemoryKind"` // empty is fact
	// Who wrote the entry.
	Source string `json:"source" contract:"enum=user|suggestion"` // user or suggestion
	// The Suggestion id when the source is suggestion.
	Suggestion string    `json:"suggestion,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt" contract:"format=date-time"`
}

// The data of the action project.memory: the facts of one project, the oldest first.
//
//contract:memory
type ProjectMemory struct {
	Project string        `json:"project" contract:"minLength=1"`
	Facts   []MemoryEntry `json:"facts"`
}

// CollectionReadMarks is the collection of the ReadMark records.
const CollectionReadMarks = "read-marks"

// Collection read-marks. The id is the item key in upper case.
//
//contract:store
type ReadMark struct {
	// Item key, for example OVERSIRE-2.
	ID string `json:"id"`
	// When the user read the item. Absent: not read.
	ReadAt *time.Time `json:"readAt,omitempty"`
	// The last look at the item page.
	LookedAt *time.Time `json:"lookedAt,omitempty"`
}

// A base branch with local commits that its upstream does not have.
//
//contract:review
type NotPushed struct {
	Root  string `json:"root" contract:"minLength=1"`
	Repo  string `json:"repo" contract:"minLength=1"`
	Base  string `json:"base" contract:"minLength=1"`
	Ahead int    `json:"ahead" contract:"minimum=1"`
	// The item keys that the commits name: in the message, a trailer Item: KEY or a merged branch.
	Items []string `json:"items,omitempty" contract:"items.ref=Key"`
	// The machine of the root. Only with ?all=1.
	Machine string `json:"machine,omitempty"`
}
