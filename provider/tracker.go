package provider

import (
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// The seam of a tracker. internal/tracker/source holds it.
type (
	Op                 = source.Op
	LinkDraft          = source.LinkDraft
	EpicPost           = source.EpicPost
	FileDraft          = source.FileDraft
	OpResult           = source.OpResult
	Batch              = source.Batch
	OpError            = source.OpError
	BatchWriter        = source.BatchWriter
	ItemDetail         = source.ItemDetail
	DetailLister       = source.DetailLister
	BytesKeeper        = source.BytesKeeper
	Tracker            = source.Tracker
	MemberLister       = source.MemberLister
	SelfAssigner       = source.SelfAssigner
	IntakeTriager      = source.IntakeTriager
	IntakeCreator      = source.IntakeCreator
	AttachmentReader   = source.AttachmentReader
	AttachmentUploader = source.AttachmentUploader
	AssetResolver      = source.AssetResolver
	TimelineReader     = source.TimelineReader
	LabelManager       = source.LabelManager
	LinkManager        = source.LinkManager
	BlockWriter        = source.BlockWriter
	RelationManager    = source.RelationManager
	ItemSearcher       = source.ItemSearcher
	ItemKeyResolver    = source.ItemKeyResolver
	EpicTracker        = source.EpicTracker
	EpicUpdater        = source.EpicUpdater
	SettingsReader     = source.SettingsReader
	SettingsEditor     = source.SettingsEditor
	AttachmentRemover  = source.AttachmentRemover
	FileOpener         = source.FileOpener
	CommentEditor      = source.CommentEditor
	LinkRemover        = source.LinkRemover
	ItemRemover        = source.ItemRemover
	RelationLister     = source.RelationLister
	ProjectMaker       = source.ProjectMaker
	Cause              = source.Cause
	ProjectLogo        = source.ProjectLogo
	Project            = source.Project
	StatusCategory     = source.StatusCategory
	StatusOption       = source.StatusOption
	Comment            = source.Comment
	Item               = source.Item
	ItemStub           = source.ItemStub
	ProjectDraft       = source.ProjectDraft
	ItemDraft          = source.ItemDraft
	ItemChange         = source.ItemChange
	ActivityEntry      = source.ActivityEntry
	IntakeStatus       = source.IntakeStatus
	IntakeItem         = source.IntakeItem
	IntakeDetail       = source.IntakeDetail
	IntakeActionKind   = source.IntakeActionKind
	IntakeAction       = source.IntakeAction
	Attachment         = source.Attachment
	Upload             = source.Upload
	EpicState          = source.EpicState
	EpicHealth         = source.EpicHealth
	EpicCounts         = source.EpicCounts
	Epic               = source.Epic
	EpicDraft          = source.EpicDraft
	EpicPatch          = source.EpicPatch
	ProjectMember      = source.ProjectMember
	ProjectSettings    = source.ProjectSettings
	SettingsField      = source.SettingsField
	LabelDraft         = source.LabelDraft
	SettingsPatch      = source.SettingsPatch
)

const (
	StatusTodo      = source.StatusTodo
	StatusProgress  = source.StatusProgress
	StatusReview    = source.StatusReview
	StatusBlocked   = source.StatusBlocked
	StatusDone      = source.StatusDone
	FieldPriority   = source.FieldPriority
	FieldStart      = source.FieldStart
	FieldDue        = source.FieldDue
	FieldEstimate   = source.FieldEstimate
	IntakePending   = source.IntakePending
	IntakeSnoozed   = source.IntakeSnoozed
	IntakeAccepted  = source.IntakeAccepted
	IntakeDeclined  = source.IntakeDeclined
	IntakeDuplicate = source.IntakeDuplicate
	EpicPlanned     = source.EpicPlanned
	EpicActive      = source.EpicActive
	EpicPaused      = source.EpicPaused
	EpicDone        = source.EpicDone
	EpicCanceled    = source.EpicCanceled
)

var (
	WithCause        = source.WithCause
	CauseOf          = source.CauseOf
	WithAgent        = source.WithAgent
	AgentOf          = source.AgentOf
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
