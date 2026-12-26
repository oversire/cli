package main

import (
	"github.com/oversire/cli/internal/adapter/bigtimer"
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/adapter/github/actions"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/plane"
)

// providers is the registry of the vendors: one line for each adapter.
func providers(env provider.Env, tickets *tracker.Store, web func() string) *provider.Registry {
	gh := github.Env{Runner: env.Runner, Gates: env.Gates, CacheDir: env.CacheDir, Now: env.Now, Log: env.Log}
	return provider.NewRegistry(
		builtin.Descriptor(tickets, web),
		plane.Descriptor(env),
		bigtimer.Descriptor(bigtimer.Env{HTTP: env.HTTP, Now: env.Now}),
		github.Descriptor(gh),
		actions.Descriptor(gh),
	)
}
