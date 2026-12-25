package provider

import (
	"context"
	"io"
	"time"

	"github.com/oversire/cli/wire"
)

// Tracker is the layer of the work items.
type Tracker interface {
	Provider
	Projects(ctx context.Context) ([]Project, error)
	Statuses(ctx context.Context, p wire.ProjectRef) ([]StatusOption, error)
	// Items: newest activity first, up to limit, plus each open item. A zero since has no limit in time.
	Items(ctx context.Context, p wire.ProjectRef, since time.Time, limit int) ([]Item, error)
	Index(ctx context.Context, p wire.ProjectRef) ([]ItemStub, error)
	Item(ctx context.Context, i wire.ItemRef) (Item, error)
	Comments(ctx context.Context, i wire.ItemRef) ([]Comment, error)                  // oldest first
	Create(ctx context.Context, p wire.ProjectRef, d ItemDraft) (wire.ItemRef, error) // release 2
	Update(ctx context.Context, i wire.ItemRef, patch wire.ItemPatch) error           // release 2
	Comment(ctx context.Context, i wire.ItemRef, markdown string) error               // release 2
}

// MemberLister has no capability.
type MemberLister interface {
	Members(ctx context.Context) ([]wire.PersonDetail, error)
}

// SelfAssigner adds the user of the token to the assignees of an item and keeps the others. It writes nothing when the
// user is one. It has no capability.
type SelfAssigner interface {
	AssignMe(ctx context.Context, i wire.ItemRef) error
}

type IntakeTriager interface {
	// Intake: no statuses means pending.
	Intake(ctx context.Context, p wire.ProjectRef, statuses ...IntakeStatus) ([]IntakeItem, error)
	IntakeDetail(ctx context.Context, p wire.ProjectRef, i IntakeItem) (IntakeDetail, error)
	// IntakeDetails: work item id → detail of each pending item, in one listing. It can leave out an item.
	IntakeDetails(ctx context.Context, p wire.ProjectRef) (map[string]IntakeDetail, error)
	// IntakeNumbers: work item id → the number of its key, for all statuses, in one listing.
	IntakeNumbers(ctx context.Context, p wire.ProjectRef) (map[string]int, error)
	IntakeURL(p wire.ProjectRef) string
	Triage(ctx context.Context, p wire.ProjectRef, i IntakeItem, a IntakeAction) error // release 2
}

type IntakeCreator interface {
	CreateIntake(ctx context.Context, p wire.ProjectRef, d ItemDraft) (wire.ItemRef, IntakeItem, error) // release 2
}

type AttachmentReader interface {
	Attachments(ctx context.Context, i wire.ItemRef) ([]Attachment, error) // oldest first
	AttachmentURL(ctx context.Context, i wire.ItemRef, a Attachment) (string, error)
}

type AttachmentUploader interface {
	Attach(ctx context.Context, i wire.ItemRef, f Upload) (id string, err error) // release 2
}

type AssetResolver interface {
	AssetURL(ctx context.Context, id string) (string, error)
	AssetIDs(markdown string) []string
}

type TimelineReader interface {
	// Timeline: oldest first. statuses and current let a vendor with no status names fill them.
	Timeline(ctx context.Context, i wire.ItemRef, statuses []StatusOption, current string) ([]ActivityEntry, error)
}

type LabelManager interface {
	Labels(ctx context.Context, p wire.ProjectRef) ([]StatusOption, error)
	ItemLabelIDs(ctx context.Context, i wire.ItemRef) ([]string, error)
	CreateLabel(ctx context.Context, p wire.ProjectRef, name, color string) (id string, err error) // release 2
}

type LinkManager interface {
	Links(ctx context.Context, i wire.ItemRef) ([]string, error)
	AddLink(ctx context.Context, i wire.ItemRef, url, title string) error // release 2
}

// BlockWriter keeps one marked part at the end of the body of an item. The rest of the body stays byte for byte.
type BlockWriter interface {
	SetBlock(ctx context.Context, i wire.ItemRef, markdown string) (changed bool, err error)
}

type RelationManager interface {
	Relations(ctx context.Context, i wire.ItemRef) ([]wire.ItemRelation, error)
	Relate(ctx context.Context, i wire.ItemRef, p wire.RelationPatch) error // adds, then removes; release 2
}

type ItemSearcher interface {
	// SearchItems: nil projects searches the account. An empty query gives no items.
	SearchItems(ctx context.Context, query string, projects []wire.ProjectRef, limit int) ([]Item, error)
}

type ItemKeyResolver interface {
	ItemByKey(ctx context.Context, key string) (wire.ItemRef, error) // ErrNotFound for an unknown key
}

type EpicTracker interface {
	Epics(ctx context.Context, p wire.ProjectRef) ([]Epic, error)                 // all states; Unsupported(CapEpics) when off
	CreateEpic(ctx context.Context, p wire.ProjectRef, d EpicDraft) (Epic, error) // release 2
	UpdateEpic(ctx context.Context, e Epic, patch EpicPatch) (Epic, error)        // release 2
	SetEpic(ctx context.Context, i wire.ItemRef, epicID string) error             // "" removes; release 2
}

type EpicUpdater interface {
	PostEpicUpdate(ctx context.Context, e Epic, h EpicHealth, markdown string) error // "": no health; release 2
}

type SettingsReader interface {
	Settings(ctx context.Context, p wire.ProjectRef) (ProjectSettings, error)
}

type SettingsEditor interface {
	SettingsReader
	EditableSettings() []SettingsField                                                // release 2
	UpdateSettings(ctx context.Context, p wire.ProjectRef, patch SettingsPatch) error // release 2
}

type WebhookManager interface {
	Webhooks(ctx context.Context) ([]Webhook, error)
	RegisterWebhook(ctx context.Context, url string) (Webhook, error)
	UnregisterWebhook(ctx context.Context, id string) error
}

type LiveKind string

const (
	LiveAlive   LiveKind = "alive"
	LiveChanged LiveKind = "changed" // poll from the cursor
	LiveResync  LiveKind = "resync"  // drop the cursor and read all
)

type LiveSignal struct {
	Kind LiveKind
	ID   string // for Last-Event-ID
}

type LiveFeeder interface {
	LiveFeedTimeout() time.Duration // the longest silence of a stream that is up
	// LiveFeed blocks until the stream ends. A stream that ends gives an error.
	LiveFeed(ctx context.Context, lastID string, got func(LiveSignal)) error
}

// AttachmentRemover takes a file off an item.
type AttachmentRemover interface {
	RemoveAttachment(ctx context.Context, i wire.ItemRef, id string) error
}

// FileOpener gives the bytes of a file of an item. With an item with no id, it gives a file of each item. The caller
// closes them.
type FileOpener interface {
	OpenFile(ctx context.Context, i wire.ItemRef, id string) (io.ReadCloser, Attachment, error)
}

type CommentEditor interface {
	EditComment(ctx context.Context, i wire.ItemRef, id, markdown string) error
	DeleteComment(ctx context.Context, i wire.ItemRef, id string) error
}

type LinkRemover interface {
	RemoveLink(ctx context.Context, i wire.ItemRef, url string) error
}

// ItemRemover hides an item. A deleted item can come back for a limited time.
type ItemRemover interface {
	ArchiveItem(ctx context.Context, i wire.ItemRef, on bool) error
	DeleteItem(ctx context.Context, i wire.ItemRef) error
	// DeletedItem gives a deleted item that can come back. The ref needs only the key.
	DeletedItem(ctx context.Context, i wire.ItemRef) (Item, error)
	RestoreItem(ctx context.Context, i wire.ItemRef) error
}

// RelationLister gives the relations of all items of a project with one call, by item key.
type RelationLister interface {
	ProjectRelations(ctx context.Context, p wire.ProjectRef) (map[string][]wire.ItemRelation, error)
}

type ProjectMaker interface {
	CreateProject(ctx context.Context, d ProjectDraft) (Project, error)
	ArchiveProject(ctx context.Context, p wire.ProjectRef, on bool) error
	AddStatus(ctx context.Context, p wire.ProjectRef, name, group string) error
}

// Cause tells why a status changes with no command for it. It goes into the row of the item.
type Cause struct{ Reason, Text string }

type causeKey struct{}

func WithCause(ctx context.Context, c Cause) context.Context {
	return context.WithValue(ctx, causeKey{}, c)
}

func CauseOf(ctx context.Context) Cause {
	c, _ := ctx.Value(causeKey{}).(Cause)
	return c
}

type agentKey struct{}

// WithAgent names the agent that writes below ctx. "" is a person.
func WithAgent(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, agentKey{}, name)
}

func AgentOf(ctx context.Context) string {
	name, _ := ctx.Value(agentKey{}).(string)
	return name
}
