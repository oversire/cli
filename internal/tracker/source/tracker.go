package source

import (
	"cmp"
	"context"
	"io"
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

// The flags of a tracker: they have no interface.
const (
	CapPriority vendors.Capability = "priority"
	CapSubItems vendors.Capability = "subItems"
	CapDates    vendors.Capability = "dates"
	CapEstimate vendors.Capability = "estimate"
)

// Each of these has one interface of a tracker.
const (
	CapIntake              vendors.Capability = "intake"
	CapIntakeCreate        vendors.Capability = "intakeCreate"
	CapAttachments         vendors.Capability = "attachments"
	CapAttachmentsRead     vendors.Capability = "attachmentsRead"
	CapTimeline            vendors.Capability = "timeline"
	CapLabels              vendors.Capability = "labels"
	CapLinks               vendors.Capability = "links"
	CapRelations           vendors.Capability = "relations"
	CapBlock               vendors.Capability = "block"
	CapAssets              vendors.Capability = "assets"
	CapProjectSettings     vendors.Capability = "projectSettings"
	CapProjectSettingsEdit vendors.Capability = "projectSettingsEdit"
	CapItemSearch          vendors.Capability = "itemSearch"
	CapItemKeys            vendors.Capability = "itemKeys"
	CapEpics               vendors.Capability = "epics"
	CapEpicHealth          vendors.Capability = "epicHealth"
	CapAttachmentRemove    vendors.Capability = "attachmentRemove"
	CapFileOpen            vendors.Capability = "fileOpen"
	CapCommentEdit         vendors.Capability = "commentEdit"
	CapLinkRemove          vendors.Capability = "linkRemove"
	CapItemRemove          vendors.Capability = "itemRemove"
	CapRelationList        vendors.Capability = "relationList"
	CapProjectCreate       vendors.Capability = "projectCreate"
	CapBatch               vendors.Capability = "batch"
	CapDetails             vendors.Capability = "details"
	CapBytes               vendors.Capability = "bytes"
)

// Interfaces gives for each of these capabilities the test of its interface.
func Interfaces() map[vendors.Capability]func(vendors.Adapter) bool {
	return map[vendors.Capability]func(vendors.Adapter) bool{
		CapIntake:              has[IntakeTriager],
		CapIntakeCreate:        has[IntakeCreator],
		CapAttachments:         has[AttachmentUploader],
		CapAttachmentsRead:     has[AttachmentReader],
		CapTimeline:            has[TimelineReader],
		CapLabels:              has[LabelManager],
		CapLinks:               has[LinkManager],
		CapRelations:           has[RelationManager],
		CapBlock:               has[BlockWriter],
		CapAssets:              has[AssetResolver],
		CapProjectSettings:     has[SettingsReader],
		CapProjectSettingsEdit: has[SettingsEditor],
		CapItemSearch:          has[ItemSearcher],
		CapItemKeys:            has[ItemKeyResolver],
		CapEpics:               has[EpicTracker],
		CapEpicHealth:          has[EpicUpdater],
		CapAttachmentRemove:    has[AttachmentRemover],
		CapFileOpen:            has[FileOpener],
		CapCommentEdit:         has[CommentEditor],
		CapLinkRemove:          has[LinkRemover],
		CapItemRemove:          has[ItemRemover],
		CapRelationList:        has[RelationLister],
		CapProjectCreate:       has[ProjectMaker],
		CapBatch:               has[BatchWriter],
		CapDetails:             has[DetailLister],
		CapBytes:               has[BytesKeeper],
	}
}

// Has tells if p has a capability of a tracker: by its flags or by its interface.
func Has(p vendors.Adapter, c vendors.Capability) bool {
	is := Interfaces()[c]
	return slices.Contains(p.Flags(), c) || is != nil && is(p)
}

func has[T any](p vendors.Adapter) bool {
	_, ok := p.(T)
	return ok
}

// Tracker is the layer of the work items.
type Tracker interface {
	vendors.Adapter
	Projects(ctx context.Context) ([]Project, error)
	Statuses(ctx context.Context, p vendors.ProjectRef) ([]StatusOption, error)
	// Items: newest activity first, up to limit, plus each open item. A zero since has no limit in time.
	Items(ctx context.Context, p vendors.ProjectRef, since time.Time, limit int) ([]Item, error)
	Index(ctx context.Context, p vendors.ProjectRef) ([]ItemStub, error)
	Item(ctx context.Context, i vendors.ItemRef) (Item, error)
	Comments(ctx context.Context, i vendors.ItemRef) ([]Comment, error)                     // oldest first
	Create(ctx context.Context, p vendors.ProjectRef, d ItemDraft) (vendors.ItemRef, error) // release 2
	Update(ctx context.Context, i vendors.ItemRef, patch ItemPatch) error                   // release 2
	Comment(ctx context.Context, i vendors.ItemRef, markdown string) error                  // release 2
}

// MemberLister has no capability.
type MemberLister interface {
	Members(ctx context.Context) ([]vendors.PersonDetail, error)
}

// SelfAssigner adds the user of the token to the assignees of an item and keeps the others. It writes nothing when the
// user is one. It has no capability.
type SelfAssigner interface {
	AssignMe(ctx context.Context, i vendors.ItemRef) error
}

type IntakeTriager interface {
	// Intake: no statuses means pending.
	Intake(ctx context.Context, p vendors.ProjectRef, statuses ...IntakeStatus) ([]IntakeItem, error)
	IntakeDetail(ctx context.Context, p vendors.ProjectRef, i IntakeItem) (IntakeDetail, error)
	// IntakeDetails: work item id → detail of each pending item, in one listing. It can leave out an item.
	IntakeDetails(ctx context.Context, p vendors.ProjectRef) (map[string]IntakeDetail, error)
	// IntakeNumbers: work item id → the number of its key, for all statuses, in one listing.
	IntakeNumbers(ctx context.Context, p vendors.ProjectRef) (map[string]int, error)
	IntakeURL(p vendors.ProjectRef) string
	Triage(ctx context.Context, p vendors.ProjectRef, i IntakeItem, a IntakeAction) error // release 2
}

type IntakeCreator interface {
	CreateIntake(ctx context.Context, p vendors.ProjectRef, d ItemDraft) (vendors.ItemRef, IntakeItem, error) // release 2
}

type AttachmentReader interface {
	Attachments(ctx context.Context, i vendors.ItemRef) ([]Attachment, error) // oldest first
	AttachmentURL(ctx context.Context, i vendors.ItemRef, a Attachment) (string, error)
}

type AttachmentUploader interface {
	Attach(ctx context.Context, i vendors.ItemRef, f Upload) (id string, err error) // release 2
}

type AssetResolver interface {
	AssetURL(ctx context.Context, id string) (string, error)
	AssetIDs(markdown string) []string
}

type TimelineReader interface {
	// Timeline: oldest first. statuses and current let a vendor with no status names fill them.
	Timeline(ctx context.Context, i vendors.ItemRef, statuses []StatusOption, current string) ([]ActivityEntry, error)
}

type LabelManager interface {
	Labels(ctx context.Context, p vendors.ProjectRef) ([]StatusOption, error)
	ItemLabelIDs(ctx context.Context, i vendors.ItemRef) ([]string, error)
	CreateLabel(ctx context.Context, p vendors.ProjectRef, name, color string) (id string, err error) // release 2
}

type LinkManager interface {
	Links(ctx context.Context, i vendors.ItemRef) ([]string, error)
	AddLink(ctx context.Context, i vendors.ItemRef, url, title string) error // release 2
}

// BlockWriter keeps one marked part at the end of the body of an item. The rest of the body stays byte for byte.
type BlockWriter interface {
	SetBlock(ctx context.Context, i vendors.ItemRef, markdown string) (changed bool, err error)
}

type RelationManager interface {
	Relations(ctx context.Context, i vendors.ItemRef) ([]ItemRelation, error)
	Relate(ctx context.Context, i vendors.ItemRef, p RelationPatch) error // adds, then removes; release 2
}

type ItemSearcher interface {
	// SearchItems: nil projects searches the account. An empty query gives no items.
	SearchItems(ctx context.Context, query string, projects []vendors.ProjectRef, limit int) ([]Item, error)
}

type ItemKeyResolver interface {
	ItemByKey(ctx context.Context, key string) (vendors.ItemRef, error) // ErrNotFound for an unknown key
}

type EpicTracker interface {
	Epics(ctx context.Context, p vendors.ProjectRef) ([]Epic, error)                 // all states; Unsupported(CapEpics) when off
	CreateEpic(ctx context.Context, p vendors.ProjectRef, d EpicDraft) (Epic, error) // release 2
	UpdateEpic(ctx context.Context, e Epic, patch EpicPatch) (Epic, error)           // release 2
	SetEpic(ctx context.Context, i vendors.ItemRef, epicID string) error             // "" removes; release 2
}

type EpicUpdater interface {
	PostEpicUpdate(ctx context.Context, e Epic, h EpicHealth, markdown string) error // "": no health; release 2
}

type SettingsReader interface {
	Settings(ctx context.Context, p vendors.ProjectRef) (ProjectSettings, error)
}

type SettingsEditor interface {
	SettingsReader
	EditableSettings() []SettingsField                                                   // release 2
	UpdateSettings(ctx context.Context, p vendors.ProjectRef, patch SettingsPatch) error // release 2
}

// AttachmentRemover takes a file off an item.
type AttachmentRemover interface {
	RemoveAttachment(ctx context.Context, i vendors.ItemRef, id string) error
}

// FileOpener gives the bytes of a file of an item. With an item with no id, it gives a file of each item. The caller
// closes them.
type FileOpener interface {
	OpenFile(ctx context.Context, i vendors.ItemRef, id string) (io.ReadCloser, Attachment, error)
}

type CommentEditor interface {
	EditComment(ctx context.Context, i vendors.ItemRef, id, markdown string) error
	DeleteComment(ctx context.Context, i vendors.ItemRef, id string) error
}

type LinkRemover interface {
	RemoveLink(ctx context.Context, i vendors.ItemRef, url string) error
}

// ItemRemover hides an item. A deleted item can come back for a limited time.
type ItemRemover interface {
	ArchiveItem(ctx context.Context, i vendors.ItemRef, on bool) error
	DeleteItem(ctx context.Context, i vendors.ItemRef) error
	// DeletedItem gives a deleted item that can come back. The ref needs only the key.
	DeletedItem(ctx context.Context, i vendors.ItemRef) (Item, error)
	RestoreItem(ctx context.Context, i vendors.ItemRef) error
}

// RelationLister gives the relations of all items of a project with one call, by item key.
type RelationLister interface {
	ProjectRelations(ctx context.Context, p vendors.ProjectRef) (map[string][]ItemRelation, error)
}

type ProjectMaker interface {
	CreateProject(ctx context.Context, d ProjectDraft) (Project, error)
	ArchiveProject(ctx context.Context, p vendors.ProjectRef, on bool) error
	AddStatus(ctx context.Context, p vendors.ProjectRef, name, group string) error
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

// WithCaller puts the caller into ctx: it is the actor of the rows of the ticket store, and an agent is the author
// of its writes. human names a person.
func WithCaller(ctx context.Context, who event.Actor, human string) context.Context {
	name, agent := who.Name, ""
	switch who.Type {
	case event.ActorHuman:
		name = cmp.Or(name, human)
	case event.ActorAgent:
		agent = cmp.Or(name, "agent")
		name = agent
	}
	ctx = WithAgent(ctx, agent)
	return event.WithActor(ctx, event.Actor{Type: cmp.Or(who.Type, event.ActorSystem), Name: cmp.Or(name, "oversire"),
		Via: cmp.Or(who.Via, "daemon"), Machine: who.Machine})
}
