package main

import (
	"log/slog"
	"time"

	"github.com/oversire/cli/internal/adapter/bigtimer"
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/adapter/github/actions"
	"github.com/oversire/cli/internal/adapter/plane"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/internal/vendors"
)

// adapterEnv is the I/O that the adapters share.
type adapterEnv struct {
	// HTTP follows no redirects and has no total timeout. Go keeps a header such as X-Api-Key
	// on a redirect to a different host.
	HTTP     plane.HTTP
	Runner   github.Runner // proc.Local, not proc.Logged: gh exits with 1 for a 304, and Logged writes a warning for it
	Gates    *vendors.Gates
	CacheDir string // folder for the caches of the adapters; "": the adapter keeps no answers
	Now      func() time.Time
	Log      *slog.Logger
}

// providers is the registry of the vendors: one line for each adapter.
func providers(env adapterEnv, tickets *tracker.Store, web func() string) *vendors.Registry {
	gh := github.Env{Runner: env.Runner, Gates: env.Gates, CacheDir: env.CacheDir, Now: env.Now, Log: env.Log}
	return checks.NewRegistry(
		builtin.Descriptor(tickets, web),
		plane.Descriptor(plane.Env{HTTP: env.HTTP, Gates: env.Gates, Now: env.Now, Log: env.Log}),
		bigtimer.Descriptor(bigtimer.Env{HTTP: env.HTTP, Now: env.Now}),
		github.Descriptor(gh),
		actions.Descriptor(gh),
	)
}
