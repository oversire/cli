package actions

import (
	"context"
	"testing"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
)

func TestConformance(t *testing.T) {
	ctx := context.Background()
	var replays []*providertest.Replay
	mk := func(dir string) provider.Provider {
		replay := providertest.NewReplay(dir, nil, nil)
		replays = append(replays, replay)
		r := newRig(t)
		r.env.Runner, r.env.CacheDir = replay, ""
		p, err := provider.NewRegistry(Descriptor()).Make(account(), r.env)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	err := providertest.Provider(ctx, func(s providertest.Scenario) (provider.Provider, error) {
		if s == providertest.Unauthorized {
			return mk("testdata/unauthorized"), nil
		}
		return mk("testdata"), nil
	})
	if err != nil {
		t.Error(err)
	}
	ci := mk("testdata").(*CI)
	err = providertest.CI(ctx, ci, providertest.CIOptions{Repo: ci.RepoRef("acme/app"), DispatchWorkflow: "ci.yml", DispatchRef: "main"})
	if err != nil {
		t.Error(err)
	}
	for _, r := range replays {
		if missing := r.Missing(); len(missing) > 0 {
			t.Error("no fixture for", missing)
		}
	}
}
