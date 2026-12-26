package actions

import (
	"context"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

func TestConformance(t *testing.T) {
	ctx := context.Background()
	var replays []*adaptertest.Replay
	mk := func(dir string) vendors.Adapter {
		replay := adaptertest.NewReplay(dir, nil, nil)
		replays = append(replays, replay)
		r := newRig(t)
		r.env.Runner, r.env.CacheDir = replay, ""
		p, err := vendors.NewRegistry(Descriptor(r.env)).Make(account())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	err := adaptertest.Provider(ctx, func(s adaptertest.Scenario) (vendors.Adapter, error) {
		if s == adaptertest.Unauthorized {
			return mk("testdata/unauthorized"), nil
		}
		return mk("testdata"), nil
	})
	if err != nil {
		t.Error(err)
	}
	ci := mk("testdata").(*CI)
	flags := []vendors.Capability{checks.CapRerun, checks.CapCancel, checks.CapAnnotations}
	if got := ci.Flags(); !slices.Equal(got, flags) {
		t.Error("flags", got) // a flag has no interface
	}
	err = adaptertest.CI(ctx, ci, adaptertest.CIOptions{Repo: ci.RepoRef("acme/app"), DispatchWorkflow: "ci.yml", DispatchRef: "main"})
	if err != nil {
		t.Error(err)
	}
	for _, r := range replays {
		if missing := r.Missing(); len(missing) > 0 {
			t.Error("no fixture for", missing)
		}
	}
}
