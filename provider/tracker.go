package provider

import (
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// The seam of a tracker. internal/tracker/source holds it.
type (
	ItemDetail       = source.ItemDetail
	BytesKeeper      = source.BytesKeeper
	Tracker          = source.Tracker
	IntakeTriager    = source.IntakeTriager
	IntakeCreator    = source.IntakeCreator
	AttachmentReader = source.AttachmentReader
	LabelManager     = source.LabelManager
	LinkManager      = source.LinkManager
	BlockWriter      = source.BlockWriter
	RelationManager  = source.RelationManager
	EpicTracker      = source.EpicTracker
	ProjectMaker     = source.ProjectMaker
	Project          = source.Project
	StatusCategory   = source.StatusCategory
	StatusOption     = source.StatusOption
	Comment          = source.Comment
	Item             = source.Item
	ItemStub         = source.ItemStub
	ProjectDraft     = source.ProjectDraft
	ItemDraft        = source.ItemDraft
	ItemChange       = source.ItemChange
	ActivityEntry    = source.ActivityEntry
	IntakeStatus     = source.IntakeStatus
	IntakeItem       = source.IntakeItem
	IntakeDetail     = source.IntakeDetail
	IntakeAction     = source.IntakeAction
	Attachment       = source.Attachment
	Upload           = source.Upload
	EpicState        = source.EpicState
	EpicHealth       = source.EpicHealth
	Epic             = source.Epic
	EpicDraft        = source.EpicDraft
	EpicPatch        = source.EpicPatch
)

const (
	StatusTodo      = source.StatusTodo
	StatusProgress  = source.StatusProgress
	StatusReview    = source.StatusReview
	StatusBlocked   = source.StatusBlocked
	StatusDone      = source.StatusDone
	FieldPriority   = source.FieldPriority
	FieldDue        = source.FieldDue
	FieldEstimate   = source.FieldEstimate
	IntakePending   = source.IntakePending
	IntakeAccepted  = source.IntakeAccepted
	IntakeDuplicate = source.IntakeDuplicate
	EpicPlanned     = source.EpicPlanned
	EpicActive      = source.EpicActive
	EpicPaused      = source.EpicPaused
	EpicDone        = source.EpicDone
	EpicCanceled    = source.EpicCanceled
)

var (
	Priorities       = source.Priorities
	NewActivityEntry = source.NewActivityEntry
)

type (
	WebhookManager = vendors.WebhookManager
	LiveKind       = vendors.LiveKind
	LiveSignal     = vendors.LiveSignal
	LiveFeeder     = vendors.LiveFeeder
	Webhook        = vendors.Webhook
)

const (
	LiveAlive   = vendors.LiveAlive
	LiveChanged = vendors.LiveChanged
	LiveResync  = vendors.LiveResync
)
