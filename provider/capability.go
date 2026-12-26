package provider

import (
	"fmt"
	"slices"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/vendors"
)

// Capability is an optional part of a provider.
type Capability = vendors.Capability

// The flags: they have no interface.
const (
	CapPriority      Capability = "priority"
	CapSubItems      Capability = "subItems"
	CapDates         Capability = "dates"
	CapEstimate      Capability = "estimate"
	CapChangeActions            = code.CapChangeActions
	CapRerun                    = checks.CapRerun
	CapCancel                   = checks.CapCancel
	CapAnnotations   Capability = "annotations"
)

// Each of these has one interface.
const (
	CapIntake              Capability = "intake"
	CapIntakeCreate        Capability = "intakeCreate"
	CapAttachments         Capability = "attachments"
	CapAttachmentsRead     Capability = "attachmentsRead"
	CapTimeline            Capability = "timeline"
	CapLabels              Capability = "labels"
	CapLinks               Capability = "links"
	CapRelations           Capability = "relations"
	CapBlock               Capability = "block"
	CapAssets              Capability = "assets"
	CapWebhooks            Capability = "webhooks"
	CapLiveFeed            Capability = "liveFeed"
	CapProjectSettings     Capability = "projectSettings"
	CapProjectSettingsEdit Capability = "projectSettingsEdit"
	CapItemSearch          Capability = "itemSearch"
	CapItemKeys            Capability = "itemKeys"
	CapEpics               Capability = "epics"
	CapEpicHealth          Capability = "epicHealth"
	CapDeleteBranch        Capability = "deleteBranch"
	CapOpenChange          Capability = "openChange"
	CapChangeSearch        Capability = "changeSearch"
	CapCollaborators       Capability = "collaborators"
	CapCommitChecks        Capability = "commitChecks"
	CapChangeFiles         Capability = "changeFiles"
	CapRerunJob                       = checks.CapRerunJob
	CapDispatch                       = checks.CapDispatch
	CapGates                          = checks.CapGates
	CapCommitPolling       Capability = "commitPolling"
	CapLogs                Capability = "logs"
	CapOwners              Capability = "owners"
	CapRepoWebhooks        Capability = "repoWebhooks"
	CapAttachmentRemove    Capability = "attachmentRemove"
	CapFileOpen            Capability = "fileOpen"
	CapCommentEdit         Capability = "commentEdit"
	CapLinkRemove          Capability = "linkRemove"
	CapItemRemove          Capability = "itemRemove"
	CapRelationList        Capability = "relationList"
	CapProjectCreate       Capability = "projectCreate"
	CapBatch               Capability = "batch"
	CapDetails             Capability = "details"
	CapBytes               Capability = "bytes"
)

var interfaces = map[Capability]func(Provider) bool{
	CapIntake:              is[IntakeTriager],
	CapIntakeCreate:        is[IntakeCreator],
	CapAttachments:         is[AttachmentUploader],
	CapAttachmentsRead:     is[AttachmentReader],
	CapTimeline:            is[TimelineReader],
	CapLabels:              is[LabelManager],
	CapLinks:               is[LinkManager],
	CapRelations:           is[RelationManager],
	CapBlock:               is[BlockWriter],
	CapAssets:              is[AssetResolver],
	CapWebhooks:            is[WebhookManager],
	CapLiveFeed:            is[LiveFeeder],
	CapProjectSettings:     is[SettingsReader],
	CapProjectSettingsEdit: is[SettingsEditor],
	CapItemSearch:          is[ItemSearcher],
	CapItemKeys:            is[ItemKeyResolver],
	CapEpics:               is[EpicTracker],
	CapEpicHealth:          is[EpicUpdater],
	CapDeleteBranch:        is[BranchDeleter],
	CapOpenChange:          is[ChangeOpener],
	CapChangeSearch:        is[ChangeSearcher],
	CapCollaborators:       is[CollaboratorLister],
	CapCommitChecks:        is[CommitChecker],
	CapChangeFiles:         is[ChangeFilesReader],
	CapRerunJob:            is[JobRerunner],
	CapDispatch:            is[Dispatcher],
	CapGates:               is[GateApprover],
	CapCommitPolling:       is[CommitPoller],
	CapLogs:                is[LogReader],
	CapOwners:              is[OwnerLister],
	CapRepoWebhooks:        is[RepoWebhookManager],
	CapAttachmentRemove:    is[AttachmentRemover],
	CapFileOpen:            is[FileOpener],
	CapCommentEdit:         is[CommentEditor],
	CapLinkRemove:          is[LinkRemover],
	CapItemRemove:          is[ItemRemover],
	CapRelationList:        is[RelationLister],
	CapProjectCreate:       is[ProjectMaker],
	CapBatch:               is[BatchWriter],
	CapDetails:             is[DetailLister],
	CapBytes:               is[BytesKeeper],
}

func is[T any](p Provider) bool {
	_, ok := p.(T)
	return ok
}

// Capabilities gives the flags and the interfaces of p, sorted.
func Capabilities(p Provider) []Capability {
	out := slices.Clone(p.Flags())
	for c, has := range interfaces {
		if has(p) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func Has(p Provider, c Capability) bool { return slices.Contains(Capabilities(p), c) }

// CheckFlags gives an error when Flags names a capability that has an interface.
func CheckFlags(p Provider) error {
	for _, c := range p.Flags() {
		if _, ok := interfaces[c]; ok {
			return fmt.Errorf("The provider %s names %s in Flags, but %s has an interface.", p.ID(), c, c)
		}
	}
	return nil
}
