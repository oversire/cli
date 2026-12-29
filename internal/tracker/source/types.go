package source

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

// The JSON keys are those of the document bodies.

// The logo of a project at its tracker.
//
//contract:project-look TrackerLogo
type ProjectLogo struct {
	Kind  string `json:"kind" contract:"enum=emoji|icon|image type=string"` // emoji, icon, image
	Value string `json:"value"`
	Color string `json:"color,omitempty"`
}

type Project struct {
	Ref        vendors.ProjectRef `json:"ref"`
	Identifier string             `json:"identifier"`
	Title      string             `json:"title"`
	URL        string             `json:"url"`
	Closed     bool               `json:"closed"`
	Logo       *ProjectLogo       `json:"logo,omitempty"`
}

type StatusCategory string

const (
	StatusTodo     StatusCategory = "todo"
	StatusProgress StatusCategory = "progress"
	StatusReview   StatusCategory = "review"
	StatusBlocked  StatusCategory = "blocked"
	StatusDone     StatusCategory = "done"
)

// A status or a label.
//
// Go-only: also an option of another single-select field (Priority).
//
//contract:project-look TrackerStatus
type StatusOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
	Group string `json:"group,omitempty"` // backlog, unstarted, started, completed, cancelled
}

// Category reads the group first. The name splits "started" into review and blocked.
// The rules are those of StatusOption.autoCategory in the app.
func (o StatusOption) Category() StatusCategory {
	n := strings.ToLower(o.Name)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(n, w) {
				return true
			}
		}
		return false
	}
	switch o.Group {
	case "completed", "cancelled":
		return StatusDone
	case "backlog", "unstarted":
		return StatusTodo
	case "started":
		switch {
		case has("block"):
			return StatusBlocked
		case has("review"):
			return StatusReview
		}
		return StatusProgress
	}
	switch {
	case has("done", "closed", "shipped"):
		return StatusDone
	case has("block"):
		return StatusBlocked
	case has("review"):
		return StatusReview
	case has("progress", "doing"):
		return StatusProgress
	}
	return StatusTodo
}

// Priorities is urgent first, none last.
var Priorities = []StatusOption{ //nolint:gochecknoglobals // a fixed table that no code changes
	{ID: "urgent", Name: "Urgent", Color: "#EF4444"},
	{ID: "high", Name: "High", Color: "#F97316"},
	{ID: "medium", Name: "Medium", Color: "#EAB308"},
	{ID: "low", Name: "Low", Color: "#3B82F6"},
	{ID: "none", Name: "None", Color: "#9CA3AF"},
}

type Comment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	URL       string    `json:"url"`
	Body      string    `json:"body,omitempty"`
	Agent     string    `json:"agent,omitempty"` // the agent that wrote it
	Edited    bool      `json:"edited,omitempty"`
}

// The keys of Item.Fields.
const (
	FieldPriority = "Priority"
	FieldStart    = "Start"
	FieldDue      = "Due"
	FieldEstimate = "Estimate"
)

type Item struct {
	ID             string            `json:"id"`
	Key            string            `json:"key"`
	Title          string            `json:"title"`
	URL            string            `json:"url"`
	StatusOptionID string            `json:"statusOptionId,omitempty"`
	Fields         map[string]string `json:"fields"`    // never nil
	Assignees      []string          `json:"assignees"` // never nil
	Labels         []string          `json:"labels"`    // never nil
	Author         string            `json:"author,omitempty"`
	UpdatedBy      string            `json:"updatedBy,omitempty"`
	UpdatedAt      time.Time         `json:"updatedAt"`
	ActivityAt     time.Time         `json:"activityAt"`
	CommentCount   int               `json:"commentCount"`
	LastComment    *Comment          `json:"lastComment,omitempty"`
	MentionsMe     bool              `json:"mentionsMe"`
	CommentsAt     time.Time         `json:"commentsAt,omitzero"`
	Body           string            `json:"body,omitempty"` // Markdown
	ParentID       string            `json:"parentId,omitempty"`
	EpicID         string            `json:"epicId,omitempty"`
	OtherEpicIDs   []string          `json:"otherEpicIds,omitempty"`
	CreatedAt      time.Time         `json:"createdAt,omitzero"`
	// Revision guards a write of the title or the body. 0: the tracker has none.
	Revision int64  `json:"revision,omitempty"`
	Agent    string `json:"agent,omitempty"` // the agent of the last change
	// Only ItemRemover.DeletedItem sets these. UpdatedBy and Agent then tell who deleted the item.
	DeletedAt time.Time `json:"deletedAt,omitzero"`
	RestoreBy time.Time `json:"restoreBy,omitzero"`
	// The name of the tracker, when it does not have a change of the item yet. Only the work board sets it.
	Unsent string `json:"-"`
	// The intake id of an item that waits in the intake. Only ItemSearcher sets it.
	Intake string `json:"-"`
}

// Mine tells that me made the item or has it.
func (i Item) Mine(me string) bool {
	mine := func(n string) bool { return strings.EqualFold(n, me) }
	return me != "" && (mine(i.Author) || slices.ContainsFunc(i.Assignees, mine))
}

// Ref is the ref of the item in the project p.
func (i Item) Ref(p vendors.ProjectRef) vendors.ItemRef {
	return vendors.ItemRef{Project: p, ID: i.ID, Key: i.Key, URL: i.URL}
}

type ItemStub struct {
	ID         string    `json:"id"`
	ParentID   string    `json:"parentId,omitempty"`
	StateID    string    `json:"stateId,omitempty"`
	ActivityAt time.Time `json:"activityAt,omitzero"`
	EpicID     string    `json:"epicId,omitempty"`
	Key        string    `json:"key,omitempty"`
}

// ProjectDraft is a new project. The key is the prefix of the item keys.
type ProjectDraft struct{ Key, Name, Description string }

type ItemDraft struct {
	Title, BodyMarkdown, Status, Priority string
	Labels                                []string
	Parent, StartDate, DueDate, Estimate  string // "": not set
}

// ItemChange is one change of an item. Its JSON is that of the Swift enum, for example
// {"added":{}}, {"status":{"from":"a","to":"b"}} or {"assigned":{"_0":"ann"}}.
type ItemChange struct {
	Kind  string   `json:"-"`               // added removed closed reopened mention status field assigned unassigned comments away
	Name  string   `json:"name,omitempty"`  // field
	From  string   `json:"from,omitempty"`  // status, field
	To    string   `json:"to,omitempty"`    // status, field
	User  string   `json:"_0,omitempty"`    // assigned, unassigned
	New   int      `json:"new,omitempty"`   // comments
	Last  *Comment `json:"last,omitempty"`  // comments
	Items int      `json:"items,omitempty"` // away
}

// Text is the text of ItemChange.text in the app. The id of an activity entry holds it.
func (c ItemChange) Text() string {
	from, to := cmp.Or(c.From, "none"), cmp.Or(c.To, "none")
	switch c.Kind {
	case "added":
		return "Added"
	case "removed":
		return "Removed"
	case "closed":
		return "Closed"
	case "reopened":
		return "Reopened"
	case "mention":
		return "Mentioned you"
	case "status":
		if c.To != "" && c.From == c.To {
			return "Status: " + c.To + " (set again)"
		}
		return "Status: " + from + " → " + to
	case "field":
		return c.Name + ": " + from + " → " + to
	case "assigned":
		return "Assigned " + c.User
	case "unassigned":
		return "Unassigned " + c.User
	case "comments":
		return c.commentsText()
	case "away":
		return c.awayText()
	}
	return ""
}

func (c ItemChange) commentsText() string {
	if c.New != 1 {
		return fmt.Sprintf("%d new comments", c.New)
	}
	if c.Last == nil || c.Last.Author == "" {
		return "New comment by someone"
	}
	return "New comment by " + c.Last.Author
}

func (c ItemChange) awayText() string {
	if c.Items == 1 {
		return "1 item changed while you were away"
	}
	return fmt.Sprintf("%d items changed while you were away", c.Items)
}

func (c ItemChange) MarshalJSON() ([]byte, error) {
	type body ItemChange
	return json.Marshal(map[string]body{c.Kind: body(c)})
}

func (c *ItemChange) UnmarshalJSON(b []byte) error {
	type body ItemChange
	var m map[string]body
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if len(m) != 1 {
		return vendors.Decoding("an item change has one kind")
	}
	for kind, v := range m {
		*c = ItemChange(v)
		c.Kind = kind
	}
	return nil
}

type ActivityEntry struct {
	ID         string     `json:"id"`
	ProjectKey string     `json:"projectKey"`
	ItemID     string     `json:"itemId"`
	Change     ItemChange `json:"change"`
	Actor      string     `json:"actor,omitempty"`
	Text       string     `json:"text"`
	URL        string     `json:"url"`
	At         time.Time  `json:"at"`
	Unread     bool       `json:"unread"`
	ItemKey    string     `json:"itemKey,omitempty"`
	Title      string     `json:"title,omitempty"`
}

// NewActivityEntry gives an unread entry. An adapter gives an empty projectKey.
func NewActivityEntry(projectKey, itemID string, c ItemChange, actor, url string, at time.Time) ActivityEntry {
	text := c.Text()
	return ActivityEntry{
		ID:         fmt.Sprintf("%s|%s|%s|%d", projectKey, itemID, text, at.Unix()),
		ProjectKey: projectKey, ItemID: itemID, Change: c, Actor: actor, Text: text, URL: url, At: at, Unread: true,
	}
}

type IntakeStatus string

const (
	IntakePending   IntakeStatus = "pending"
	IntakeSnoozed   IntakeStatus = "snoozed"
	IntakeAccepted  IntakeStatus = "accepted"
	IntakeDeclined  IntakeStatus = "declined"
	IntakeDuplicate IntakeStatus = "duplicate"
)

type IntakeItem struct {
	ID           string       `json:"id"`
	WorkItemID   string       `json:"workItemId"`
	Name         string       `json:"name"`
	Priority     string       `json:"priority,omitempty"`
	CreatedAt    time.Time    `json:"createdAt" contract:"format=date-time"`
	Author       string       `json:"author,omitempty"`
	Source       string       `json:"source,omitempty"`
	Status       IntakeStatus `json:"status,omitempty" contract:"open"`
	SnoozedUntil time.Time    `json:"snoozedUntil,omitzero" contract:"format=date-time"`
}

type IntakeDetail struct {
	Sequence int      `json:"sequence,omitempty"`
	Body     string   `json:"body"`
	Labels   []string `json:"labels"` // never nil
	Revision int64    `json:"revision,omitempty"`
}

type IntakeActionKind string // accept decline snooze duplicate delete pending update

type IntakeAction struct {
	Kind        IntakeActionKind
	Until       time.Time      // snooze
	DuplicateOf string         // duplicate: work item id
	Patch       ItemPatch      // update
	Relations   []ItemRelation // update
}

type Attachment struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Size      int       `json:"size"`
	MimeType  string    `json:"mimeType"`
	CreatedAt time.Time `json:"createdAt"`
	URL       string    `json:"url,omitempty"` // "": AttachmentReader.AttachmentURL gives it
}

type Upload struct {
	Name, MimeType string
	Data           []byte
}

type EpicState string

const (
	EpicPlanned  EpicState = "planned"
	EpicActive   EpicState = "active"
	EpicPaused   EpicState = "paused"
	EpicDone     EpicState = "done"
	EpicCanceled EpicState = "canceled"
)

func (s EpicState) Closed() bool { return s == EpicDone || s == EpicCanceled }

type EpicHealth string // on_track, at_risk, off_track

type EpicCounts struct {
	Total           int  `json:"total"`
	Done            int  `json:"done"`
	InProgress      int  `json:"inProgress"`
	Blocked         int  `json:"blocked"`
	EstimateMinutes *int `json:"estimateMinutes,omitempty"`
}

type Epic struct {
	ID          string               `json:"id"`
	Key         string               `json:"key,omitempty"`
	Title       string               `json:"title"`
	Goal        string               `json:"goal,omitempty"`
	State       EpicState            `json:"state"`
	NativeState string               `json:"nativeState"`
	Lead        string               `json:"lead,omitempty"`
	StartDate   time.Time            `json:"startDate,omitzero"`
	TargetDate  time.Time            `json:"targetDate,omitzero"`
	URL         string               `json:"url"`
	Project     vendors.ProjectRef   `json:"project"`
	CreatedAt   time.Time            `json:"createdAt,omitzero"`
	UpdatedAt   time.Time            `json:"updatedAt,omitzero"`
	LinkedAt    map[string]time.Time `json:"linkedAt,omitempty"`
	Health      EpicHealth           `json:"health,omitempty"`
	Counts      *EpicCounts          `json:"counts,omitempty"`
	EventID     string               `json:"eventKey,omitempty"` // the event key that the tracker keeps
}

// EventKey is the item of the event rows of the epic, as Epic.eventKey of the app. It matches the Key pattern and has
// at most 60 characters.
func (e Epic) EventKey() string {
	if e.EventID != "" {
		return e.EventID
	}
	if e.Key != "" {
		return strings.ToUpper(e.Key)
	}
	sum := sha256.Sum256([]byte(e.Project.Account.ID + "/" + e.Project.ID + e.ID))
	return "EPIC-" + strings.ToUpper(hex.EncodeToString(sum[:])[:12])
}

type EpicDraft struct {
	Title, Goal, Lead     string
	State                 EpicState // "": planned
	StartDate, TargetDate time.Time
}

// EpicPatch: nil stays; "" or a zero time removes the value.
type EpicPatch struct {
	Title, Goal, Lead     *string
	State                 *EpicState
	StartDate, TargetDate *time.Time
}

//contract:project-look TrackerMember
type ProjectMember struct {
	Person vendors.PersonRef `json:"person"`
	Role   string            `json:"role,omitempty"`
}

// ProjectSettings: the lists and Features are never nil.
type ProjectSettings struct {
	Name             string             `json:"name"`
	Key              string             `json:"key,omitempty"`
	Description      string             `json:"description,omitempty"`
	Logo             *ProjectLogo       `json:"logo,omitempty"`
	Lead             *vendors.PersonRef `json:"lead,omitempty"`
	DefaultAssignee  *vendors.PersonRef `json:"defaultAssignee,omitempty"`
	Visibility       string             `json:"visibility,omitempty" contract:"enum=public|private type=string"` // public, private
	Statuses         []StatusOption     `json:"statuses"`
	Labels           []StatusOption     `json:"labels"`
	Priorities       []string           `json:"priorities"`
	Members          []ProjectMember    `json:"members"`
	Features         map[string]bool    `json:"features"` // iterations modules intake pages estimates timeTracking
	ReadOnlyFeatures []string           `json:"readOnlyFeatures"`
}

type SettingsField string // name description logo lead defaultAssignee visibility features labels statuses

type LabelDraft struct{ Name, Color string }

// SettingsPatch: nil stays; "" (or a logo with no Kind) clears.
type SettingsPatch struct {
	Name, Description, Lead, DefaultAssignee, Visibility *string
	Logo                                                 *ProjectLogo
	Features                                             map[string]bool
	NewLabels                                            []LabelDraft
}
