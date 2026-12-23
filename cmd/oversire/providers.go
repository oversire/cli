package main

import (
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/actions"
	"github.com/oversire/cli/provider/bigtimer"
	"github.com/oversire/cli/provider/github"
	"github.com/oversire/cli/provider/plane"
)

// providers is the registry of the vendors: one line for each adapter.
func providers() *provider.Registry {
	return provider.NewRegistry(
		plane.Descriptor(),
		bigtimer.Descriptor(),
		github.Descriptor(),
		actions.Descriptor(),
	)
}
