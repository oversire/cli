package main

import (
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/adapter/github/actions"
	"github.com/oversire/cli/internal/adapter/plane"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/bigtimer"
	"github.com/oversire/cli/provider/oversire"
)

// providers is the registry of the vendors: one line for each adapter.
func providers(env provider.Env, tickets *tracker.Store, web func() string) *provider.Registry {
	gh := github.Env{Runner: env.Runner, Gates: env.Gates, CacheDir: env.CacheDir, Now: env.Now, Log: env.Log}
	return provider.NewRegistry(
		oversire.Descriptor(tickets, web),
		plane.Descriptor(plane.Env{HTTP: env.HTTP, Gates: env.Gates, Now: env.Now, Log: env.Log}),
		bigtimer.Descriptor(env),
		github.Descriptor(gh),
		actions.Descriptor(gh),
	)
}
