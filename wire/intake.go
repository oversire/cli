package wire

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
