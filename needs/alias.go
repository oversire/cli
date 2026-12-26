// Package needs keeps the names of internal/notify/needs for the test of the old tree (OVERSIRE-1443).
package needs

import "github.com/oversire/cli/internal/notify/needs"

// The list is in internal/notify/needs, and the routes in internal/server.
type (
	Book     = needs.Book
	Item     = needs.Item
	Mention  = needs.Mention
	Parent   = needs.Parent
	Question = needs.Question
	Repo     = needs.Repo
	Sources  = needs.Sources
)

var NewBook = needs.NewBook
