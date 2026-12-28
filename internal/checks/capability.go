package checks

// This package knows the interfaces of the three layers: a tracker, a code host and a CI. Thus it has the capability
// list and the layer check of the registry.

import (
	"fmt"
	"maps"
	"slices"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// interfaces gives for each capability with an interface the test of that interface.
var interfaces = func() map[vendors.Capability]func(vendors.Adapter) bool { //nolint:gochecknoglobals // a constant table
	m := source.Interfaces()
	maps.Copy(m, map[vendors.Capability]func(vendors.Adapter) bool{
		"webhooks":      is[vendors.WebhookManager],
		"liveFeed":      is[vendors.LiveFeeder],
		"repoWebhooks":  is[vendors.RepoWebhookManager],
		"deleteBranch":  is[code.BranchDeleter],
		"openChange":    is[code.ChangeOpener],
		"changeSearch":  is[code.ChangeSearcher],
		"collaborators": is[code.CollaboratorLister],
		"changeFiles":   is[code.ChangeFilesReader],
		"owners":        is[code.OwnerLister],
		"commitChecks":  is[CommitChecker],
		"commitPolling": is[CommitPoller],
		"logs":          is[LogReader],
		CapRerunJob:     is[JobRerunner],
		CapDispatch:     is[Dispatcher],
		CapGates:        is[GateApprover],
	})
	return m
}()

func is[T any](p vendors.Adapter) bool {
	_, ok := p.(T)
	return ok
}

// Capabilities gives the flags and the interfaces of p, sorted.
func Capabilities(p vendors.Adapter) []vendors.Capability {
	out := slices.Clone(p.Flags())
	for c, has := range interfaces {
		if has(p) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// CheckFlags gives an error when Flags names a capability that has an interface.
func CheckFlags(p vendors.Adapter) error {
	for _, c := range p.Flags() {
		if _, ok := interfaces[c]; ok {
			return fmt.Errorf("The provider %s names %s in Flags, but %s has an interface.", p.ID(), c, c) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// NewRegistry makes the registry of the vendors. Each Make also checks that the adapter has the interface of its layer.
// It panics on a repeated id.
func NewRegistry(ds ...vendors.Descriptor) *vendors.Registry {
	ds = slices.Clone(ds)
	for i, d := range ds {
		if d.Make != nil {
			ds[i].Make = layered(d)
		}
	}
	return vendors.NewRegistry(ds...)
}

func layered(d vendors.Descriptor) func(vendors.Account) (vendors.Adapter, error) {
	return func(a vendors.Account) (vendors.Adapter, error) {
		p, err := d.Make(a)
		if err != nil {
			return nil, err
		}
		var ok bool
		switch d.Layer {
		case vendors.LayerTracker:
			ok = is[source.Tracker](p)
		case vendors.LayerCodeHost:
			ok = is[code.CodeHost](p)
		case vendors.LayerCI:
			ok = is[CIProvider](p)
		}
		if !ok {
			return nil, fmt.Errorf("The adapter of %s does not have the layer %q.", d.Name, d.Layer) //nolint:staticcheck // a person reads the text
		}
		return p, nil
	}
}
