package wire

import "time"

// IntakeRow is one intake item of intake.list.
type IntakeRow struct {
	Project      string            `json:"project"` // the identifier
	Tracker      string            `json:"tracker"` // its name
	ID           string            `json:"id"`
	WorkItemID   string            `json:"workItemId"`
	Title        string            `json:"title"`
	CreatedAt    string            `json:"createdAt"`
	Status       string            `json:"status"` // pending or snoozed
	Key          string            `json:"key,omitempty"`
	URL          string            `json:"url,omitempty"` // the intake page of the tracker
	Priority     string            `json:"priority,omitempty"`
	Author       string            `json:"author,omitempty"`
	Source       string            `json:"source,omitempty"`
	SnoozedUntil string            `json:"snoozedUntil,omitempty"`
	Body         *string           `json:"body,omitempty"`
	Labels       []string          `json:"labels,omitzero"`
	Attachments  []ItemAttachment  `json:"attachments,omitempty"`
	Images       map[string]string `json:"images,omitempty"`  // by asset id: the address on the daemon
	Session      string            `json:"session,omitempty"` // the live session, not an Enhance session
	Enhance      string            `json:"enhance,omitempty"` // running, ready, failed or applied
}

// IntakeList is the data of intake.list.
type IntakeList struct {
	Items []IntakeRow `json:"items"`
	Total int         `json:"total"`
}

// AskedSession is the session of an AI review (Enhance, Groom).
type AskedSession struct {
	ID       string `json:"id"`
	Question string `json:"question,omitempty"` // the open question
}

// EnhanceResult is the JSON of the result block of an Enhance session.
type EnhanceResult struct {
	Verdict     string            `json:"verdict"`
	Description string            `json:"description"`
	Priority    string            `json:"priority,omitempty"`
	Labels      []string          `json:"labels"`
	Relations   []EnhanceRelation `json:"relations"`
	Findings    []string          `json:"findings"`
}

type EnhanceRelation struct {
	Kind   string `json:"kind"` // blocked_by, blocks, duplicate or relates_to
	Key    string `json:"key"`
	Reason string `json:"reason,omitempty"`
}

// EnhanceChange is one change that Apply can write. ID is a value of its skip list.
type EnhanceChange struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // description, priority, label, relation or duplicate
	Value    string `json:"value"`
	Old      string `json:"old,omitempty"`
	Relation string `json:"relation,omitempty"` // relation: its RelationKind
	Title    string `json:"title,omitempty"`    // of the other item
	Reason   string `json:"reason,omitempty"`
}

// EnhanceView is the data of enhance.show.
type EnhanceView struct {
	Target   string          `json:"target"`
	Project  string          `json:"project"`
	Intake   string          `json:"intake,omitempty"` // while the item is in the intake
	Title    string          `json:"title"`
	State    string          `json:"state"` // running, ready, failed or applied
	Result   *EnhanceResult  `json:"result,omitempty"`
	Original string          `json:"original"`
	Changes  []EnhanceChange `json:"changes"`
	Queue    bool            `json:"queue,omitempty"`
	Session  *AskedSession   `json:"session,omitempty"`
	Error    string          `json:"error,omitempty"`
	Reply    string          `json:"reply,omitempty"`
	At       time.Time       `json:"at"`
}
