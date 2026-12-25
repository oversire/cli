package wire

import "time"

// NeedsKind says why a row waits for the user. The constants are in rank order.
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

// NeedsAct is one button of a row. With no Path, it opens the page of the row. Contract: work.json.
type NeedsAct struct {
	Label string         `json:"label"`
	Path  string         `json:"path,omitempty"`
	Body  map[string]any `json:"body,omitempty"`
	Ask   string         `json:"ask,omitempty"`
}

// NeedsRow is one thing that waits for the user.
type NeedsRow struct {
	ID      string     `json:"id"`
	Kind    NeedsKind  `json:"kind"`
	Key     string     `json:"key"`
	Title   string     `json:"title"`
	Reason  string     `json:"reason"`
	Detail  string     `json:"detail,omitempty"`
	At      time.Time  `json:"at"`
	Page    string     `json:"page"`
	Watched bool       `json:"watched,omitempty"`
	Acts    []NeedsAct `json:"acts"`
}

// NeedsList is the answer of GET /v1/needs.
type NeedsList struct {
	Rows    []NeedsRow `json:"rows"`
	Working int        `json:"working"`
	Waiting int        `json:"waiting"`
}

// NeedsSnooze is the body of POST /v1/needs/snooze. No Hours: one day.
type NeedsSnooze struct {
	ID    string `json:"id"`
	Hours int    `json:"hours,omitempty"`
}

// Snooze is a record of the collection snoozes (store.json $defs.Snooze). The subject is hidden until Until.
type Snooze struct {
	ID      string     `json:"id"`
	Subject SubjectRef `json:"subject"`
	Until   time.Time  `json:"until"`
}

// CatchMark is the mark of a key or of a line of the catch-up. A page shows each mark with a shape and a word.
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

// CatchUp is where an item and its sub-items stand (GET /v1/items/{key}/catch-up).
type CatchUp struct {
	Now       *CatchNow      `json:"now,omitempty"`
	Board     []CatchRow     `json:"board"`
	Pending   []CatchPending `json:"pending"`
	Since     *time.Time     `json:"since,omitempty"` // the last look of the user
	Folded    bool           `json:"folded"`          // nothing is new since the last look
	Counts    CatchCounts    `json:"counts"`
	Lines     []CatchLine    `json:"lines"`
	LastWords *CatchWords    `json:"lastWords,omitempty"`
	Decided   []CatchLine    `json:"decided"`
	Status    *CatchStatus   `json:"status,omitempty"`
	Recap     *CatchRecap    `json:"recap,omitempty"`
}

type CatchNow struct {
	Mark   CatchMark   `json:"mark"`
	Key    string      `json:"key"`
	Text   string      `json:"text"`
	Since  time.Time   `json:"since"`
	Action CatchAction `json:"action,omitempty"`
}

// CatchRow is one sub-item.
type CatchRow struct {
	Key   string     `json:"key"`
	Title string     `json:"title"`
	Mark  CatchMark  `json:"mark"`
	Note  string     `json:"note"`
	At    *time.Time `json:"at,omitempty"`
	Ships []string   `json:"ships"` // the release tags that hold the key
}

type CatchPending struct {
	Kind   CatchPendingKind `json:"kind"`
	Key    string           `json:"key,omitempty"`
	Text   string           `json:"text"`
	Yours  bool             `json:"yours"`
	Event  string           `json:"event,omitempty"`
	ID     string           `json:"id,omitempty"` // of a choice, for confirm
	Reason string           `json:"reason,omitempty"`
}

// CatchCounts counts the rows since the last look. A zero is also an answer.
type CatchCounts struct {
	Commits   int `json:"commits"`
	CIFails   int `json:"ciFails"`
	CIFixed   int `json:"ciFixed"`
	Releases  int `json:"releases"`
	Merges    int `json:"merges"`
	Questions int `json:"questions"`
}

// CatchLine is a line about some event rows.
type CatchLine struct {
	Mark   CatchMark  `json:"mark"`
	Text   string     `json:"text"`
	At     *time.Time `json:"at,omitempty"`
	IDs    []string   `json:"ids"`
	Reason string     `json:"reason,omitempty"`
}

// CatchWords are the last words of the user.
type CatchWords struct {
	Text string    `json:"text"`
	Key  string    `json:"key"`
	Kind string    `json:"kind"` // the event kind
	At   time.Time `json:"at"`
}

// CatchStatus is the status that the AI wrote for the session of the item.
type CatchStatus struct {
	State    string      `json:"state"`
	Headline string      `json:"headline"`
	Steps    []CatchStep `json:"steps"` // what only the user can do
	At       time.Time   `json:"at"`
	ByAI     bool        `json:"byAI"`
	Handled  string      `json:"handled"`
}

type CatchStep struct {
	Text string `json:"text"`
	Kind string `json:"kind"`
}

// CatchRecap is the AI text of the rows since the last look. Its agent choices are pending points.
type CatchRecap struct {
	Lines   []CatchLine `json:"lines"`
	Decided []CatchLine `json:"decided"`
	At      time.Time   `json:"at"`
}

// CatchConfirm confirms one agent choice of the recap.
type CatchConfirm struct {
	ID string `json:"id"`
}

// ItemRow is one item of item.list.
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
	Epic      string   `json:"epic,omitempty"` // the short ID of the epic
	UpdatedAt string   `json:"updatedAt"`
	CreatedAt string   `json:"createdAt,omitempty"`
	StartDate string   `json:"startDate,omitempty"`
	DueDate   string   `json:"dueDate,omitempty"`
	Estimate  string   `json:"estimate,omitempty"`
	Favorite  bool     `json:"favorite,omitempty"`
	Unread    bool     `json:"unread,omitempty"`
	SubDone   int      `json:"subDone,omitempty"`
	SubTotal  int      `json:"subTotal,omitempty"`
}

// ItemList is the data of item.list.
type ItemList struct {
	Items []ItemRow `json:"items"`
	Total int       `json:"total"`
	Cut   string    `json:"cut,omitempty"` // what the byte limit left out
}

// ItemView is the data of item.get. The fields after CommentsNote come only with full.
type ItemView struct {
	ItemRow
	Body         string            `json:"body,omitempty"`
	SubItems     []SubItemRow      `json:"subItems"`
	Revision     int64             `json:"revision,omitempty"`
	CommentCount int               `json:"commentCount"`
	LastComment  *LastComment      `json:"lastComment,omitempty"`
	CommentsNote string            `json:"commentsNote,omitempty"`
	Comments     []ItemComment     `json:"comments,omitempty"`
	Links        []string          `json:"links,omitempty"`
	Attachments  []ItemAttachment  `json:"attachments,omitempty"`
	Relations    []ItemRelated     `json:"relations,omitempty"`
	Areas        []string          `json:"areas,omitempty"`
	Images       map[string]string `json:"images,omitempty"` // the source in the Markdown → the path of the picture
	Siblings     []SubItemRow      `json:"siblings,omitempty"`
	ParentInfo   *ParentInfo       `json:"parentInfo,omitempty"`
	EpicInfo     *EpicInfo         `json:"epicInfo,omitempty"`
	Notes        []string          `json:"notes,omitempty"` // the parts that did not load
	Cut          string            `json:"cut,omitempty"`
	Can          []string          `json:"can,omitempty"` // the changes that the tracker has, of commentEdit, linkRemove, attachmentRemove, itemRemove
	Deleted      *ItemDeleted      `json:"deleted,omitempty"`
}

// ItemDeleted tells who deleted an item, and the last time for a restore.
type ItemDeleted struct {
	By    string `json:"by,omitempty"`
	Agent string `json:"agent,omitempty"`
	At    string `json:"at"`
	Until string `json:"until"`
}

// SubItemRow is a sub-item or a sibling.
type SubItemRow struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Status   string `json:"status,omitempty"`
	StatusID string `json:"statusId,omitempty"`
	Done     bool   `json:"done"`
}

// LastComment is the newest comment of an item.
type LastComment struct {
	ID        string `json:"id"`
	Author    string `json:"author,omitempty"`
	CreatedAt string `json:"createdAt"`
	URL       string `json:"url"`
	Body      string `json:"body,omitempty"`
}

type ItemComment struct {
	ID     string `json:"id"`
	Author string `json:"author,omitempty"`
	Agent  string `json:"agent,omitempty"` // the agent that wrote for the author
	At     string `json:"at"`
	Edited bool   `json:"edited,omitempty"`
	Body   string `json:"body"`
	URL    string `json:"url"`
}

// ItemAttachment is a file of an item. The URL is a signed link that ends after some time.
type ItemAttachment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType,omitempty"`
	At       string `json:"at,omitempty"`
	URL      string `json:"url,omitempty"`
}

// ItemRelated is a relation of an item with the facts of the other item.
type ItemRelated struct {
	Kind  RelationKind `json:"kind"`
	Key   string       `json:"key"`
	Title string       `json:"title"`
	Done  bool         `json:"done"`
}

// ParentInfo is the parent of an item and the progress of its sub-items.
type ParentInfo struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status,omitempty"`
	Closed bool   `json:"closed"`
	Done   int    `json:"done"`
	Total  int    `json:"total"`
}

// EpicInfo is the epic of an item and its progress.
type EpicInfo struct {
	ID         string `json:"id"`
	ShortID    string `json:"shortId"`
	Title      string `json:"title"`
	Done       int    `json:"done"`
	Total      int    `json:"total"`
	TargetDate string `json:"targetDate,omitempty"`
}

// ProjectRow is a tracked project of project.list.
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

// ProjectList is the data of project.list.
type ProjectList struct {
	Projects []ProjectRow `json:"projects"`
}

// EpicRow is one row of epic.list.
type EpicRow struct {
	Project      string   `json:"project"`
	ID           string   `json:"id"`
	ShortID      string   `json:"shortId"`
	EventKey     string   `json:"eventKey"` // the item of the event rows of the epic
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
	Mine         bool     `json:"mine,omitempty"` // you lead it, or an item of it is yours
}

// EpicView is the data of epic.show.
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
	Done       []string       `json:"done"` // the keys of the done members
	Steps      []EpicStep     `json:"steps"`
	Members    []EpicMember   `json:"members"`
	Next       string         `json:"next,omitempty"`
}

type EpicProgress struct {
	Done         int  `json:"done"`
	Total        int  `json:"total"`
	Open         int  `json:"open"`
	Started      int  `json:"started"`
	ReadyToClose bool `json:"readyToClose"`
}

// EpicForecast holds days as YYYY-MM-DD. End is the last day of the open work.
type EpicForecast struct {
	Start  string `json:"start"`
	End    string `json:"end,omitempty"`
	LateBy *int   `json:"lateBy,omitempty"`
}

// RelationCounts counts the items whose relations loaded.
type RelationCounts struct {
	Loaded int `json:"loaded"`
	Total  int `json:"total"`
	Failed int `json:"failed"`
}

// EpicStep is one numbered open step.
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

type EpicMember struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status,omitempty"`
	State  string `json:"state,omitempty"`
}

// ItemDraft is the data of item.draft.
type ItemDraft struct {
	Title        string            `json:"title,omitempty"`
	Alternatives []string          `json:"alternatives,omitempty"`
	Fields       map[string]string `json:"fields,omitempty"` // field name → option name
	Project      string            `json:"project,omitempty"`
	Reason       string            `json:"reason,omitempty"`
	Body         string            `json:"body,omitempty"` // of the mode tidy
}

// CIDigest is the digest of one day. An empty day means that there is no digest.
type CIDigest struct {
	Day     string   `json:"day"`
	Facts   []string `json:"facts"`
	Summary string   `json:"summary,omitempty"`
}
