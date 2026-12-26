package provider

import (
	"fmt"
	"maps"
	"slices"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// Capability is an optional part of a provider.
type Capability = vendors.Capability

// The capabilities of a tracker. internal/tracker/source holds them.
const (
	CapPriority            = source.CapPriority
	CapSubItems            = source.CapSubItems
	CapDates               = source.CapDates
	CapEstimate            = source.CapEstimate
	CapIntake              = source.CapIntake
	CapLabels              = source.CapLabels
	CapRelations           = source.CapRelations
	CapProjectSettingsEdit = source.CapProjectSettingsEdit
	CapEpics               = source.CapEpics
	CapEpicHealth          = source.CapEpicHealth
	CapAttachmentRemove    = source.CapAttachmentRemove
	CapCommentEdit         = source.CapCommentEdit
	CapLinkRemove          = source.CapLinkRemove
	CapItemRemove          = source.CapItemRemove
)

// The flags of a code host and a CI: they have no interface.
const (
	CapChangeActions = code.CapChangeActions
	CapRerun         = checks.CapRerun
	CapCancel        = checks.CapCancel
)

// Each of these has one interface.
const (
	CapWebhooks      Capability = "webhooks"
	CapLiveFeed      Capability = "liveFeed"
	CapDeleteBranch  Capability = "deleteBranch"
	CapOpenChange    Capability = "openChange"
	CapChangeSearch  Capability = "changeSearch"
	CapCollaborators Capability = "collaborators"
	CapCommitChecks  Capability = "commitChecks"
	CapChangeFiles   Capability = "changeFiles"
	CapRerunJob                 = checks.CapRerunJob
	CapDispatch                 = checks.CapDispatch
	CapGates                    = checks.CapGates
	CapCommitPolling Capability = "commitPolling"
	CapLogs          Capability = "logs"
	CapOwners        Capability = "owners"
	CapRepoWebhooks  Capability = "repoWebhooks"
)

// interfaces gives for each capability with an interface the test of that interface.
var interfaces = func() map[Capability]func(Provider) bool {
	m := source.Interfaces()
	maps.Copy(m, map[Capability]func(Provider) bool{
		CapWebhooks:      is[WebhookManager],
		CapLiveFeed:      is[LiveFeeder],
		CapDeleteBranch:  is[BranchDeleter],
		CapOpenChange:    is[ChangeOpener],
		CapChangeSearch:  is[ChangeSearcher],
		CapCollaborators: is[CollaboratorLister],
		CapCommitChecks:  is[CommitChecker],
		CapChangeFiles:   is[ChangeFilesReader],
		CapRerunJob:      is[JobRerunner],
		CapDispatch:      is[Dispatcher],
		CapGates:         is[GateApprover],
		CapCommitPolling: is[CommitPoller],
		CapLogs:          is[LogReader],
		CapOwners:        is[OwnerLister],
		CapRepoWebhooks:  is[RepoWebhookManager],
	})
	return m
}()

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
