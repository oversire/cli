package main

import (
	"github.com/oversire/cli/internal/adapter/bigtimer"
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/adapter/github/actions"
	"github.com/oversire/cli/internal/adapter/plane"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
)

// providers is the registry of the vendors: one line for each adapter.
func providers(env provider.Env, tickets *tracker.Store, web func() string) *vendors.Registry {
	gh := github.Env{Runner: env.Runner, Gates: env.Gates, CacheDir: env.CacheDir, Now: env.Now, Log: env.Log}
	return provider.NewRegistry(
		builtin.Descriptor(tickets, web),
		plane.Descriptor(plane.Env{HTTP: env.HTTP, Gates: env.Gates, Now: env.Now, Log: env.Log}),
		bigtimer.Descriptor(bigtimer.Env{HTTP: env.HTTP, Now: env.Now}),
		github.Descriptor(gh),
		actions.Descriptor(gh),
	)
}
