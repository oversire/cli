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
