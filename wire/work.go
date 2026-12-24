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
