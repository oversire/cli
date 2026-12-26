package main

import (
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/actions"
	"github.com/oversire/cli/provider/bigtimer"
	"github.com/oversire/cli/provider/github"
	"github.com/oversire/cli/provider/oversire"
	"github.com/oversire/cli/provider/plane"
)

// providers is the registry of the vendors: one line for each adapter.
func providers(env provider.Env, tickets *tracker.Store, web func() string) *provider.Registry {
	return provider.NewRegistry(
		oversire.Descriptor(tickets, web),
		plane.Descriptor(env),
		bigtimer.Descriptor(env),
		github.Descriptor(env),
		actions.Descriptor(env),
	)
}
