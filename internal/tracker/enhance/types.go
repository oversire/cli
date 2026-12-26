package enhance

import "time"

// The session of an AI review (Enhance, Groom).
//
//contract:intake
type AskedSession struct {
	ID string `json:"id"`
	// The id of the open question of the session.
	Question string `json:"question,omitempty"`
}

// Go-only: Result is the JSON of the result block of an Enhance session.
//
//contract:intake EnhanceResult
type Result struct {
	// clear, vague, duplicate, off_vision, reproduced or not_reproduced.
	Verdict     string `json:"verdict"`
	Description string `json:"description"`
	// urgent, high, medium or low. Absent: none.
	Priority  string     `json:"priority,omitempty"`
	Labels    []string   `json:"labels"`
	Relations []Relation `json:"relations"`
	Findings  []string   `json:"findings"`
}

type Relation struct {
	// blocked_by, blocks, duplicate or relates_to.
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Reason string `json:"reason,omitempty"`
}

// One change that Apply can write.
//
//contract:intake EnhanceChange
type Change struct {
	// The value of skip of enhance.apply: description, priority, label:<name> or relation:<KEY>.
	ID   string `json:"id"`
	Kind string `json:"kind" contract:"enum=description|priority|label|relation|duplicate"` // description, priority, label, relation or duplicate
	// The new description, the priority, the label name, or the key of the other item.
	Value string `json:"value"`
	// What the value replaces.
	Old string `json:"old,omitempty"`
	// relation: blockedBy, blocks or relatesTo.
	Relation string `json:"relation,omitempty"` // relation: its RelationKind
	// The title of the other item.
	Title  string `json:"title,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// The data of the action enhance.show: one Enhance and the changes that it can write.
//
//contract:intake EnhanceView
type View struct {
	// The subject: the item key, else the intake item id.
	Target  string `json:"target"`
	Project string `json:"project"`
	// The intake item id, while the item is in the intake.
	Intake string  `json:"intake,omitempty"`
	Title  string  `json:"title"`
	State  string  `json:"state" contract:"enum=running|ready|failed|applied"` // running, ready, failed or applied
	Result *Result `json:"result,omitempty"`
	// The description at the start of the run.
	Original string   `json:"original"`
	Changes  []Change `json:"changes"`
	// The item can be accepted and queued.
	Queue   bool          `json:"queue,omitempty"`
	Session *AskedSession `json:"session,omitempty"`
	// failed: the text for the user.
	Error string `json:"error,omitempty"`
	// failed: the last text of the agent.
	Reply string `json:"reply,omitempty"`
	// running: the start of the run. Else its end.
	At time.Time `json:"at" contract:"format=date-time"`
}
