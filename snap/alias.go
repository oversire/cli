// Package snap keeps the old names of internal/flow/snap for the tests (OVERSIRE-1430).
package snap

import flow "github.com/oversire/cli/internal/flow/snap"

type (
	Book    = flow.Book
	Options = flow.Options
)

var NewBook = flow.NewBook
