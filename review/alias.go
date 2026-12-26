// Package review holds the pull request actions and the step after the last merge.
// The engine is in internal/code/review, and its routes are in internal/server.
package review

import "github.com/oversire/cli/internal/code/review"

// The names of the engine that the callers and the files of this package use.
type (
	ArborLink = review.ArborLink
	Deps      = review.Deps
	Engine    = review.Engine
	Fold      = review.Fold
	Order     = review.Order
	Write     = review.Write
)

const (
	MaxNote  = review.MaxNote
	MaxReply = review.MaxReply
)

var (
	NewEngine    = review.NewEngine
	NewGit       = review.NewGit
	NewStore     = review.NewStore
	MainCheckout = review.MainCheckout
	ReplyCommand = review.ReplyCommand
	Apply        = review.Apply
	SubmitWrites = review.SubmitWrites
	MergeWrites  = review.MergeWrites

	githubRemote = review.GitHubRemote
)
