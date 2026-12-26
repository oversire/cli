// Package review holds the old names of internal/code/review, which has the engine, the pull request actions and the
// step after the last merge. The routes are in internal/server.
package review

import "github.com/oversire/cli/internal/code/review"

// The names that the callers use.
type (
	ArborLink      = review.ArborLink
	ChangeOptions  = review.ChangeOptions
	Changes        = review.Changes
	Deps           = review.Deps
	Engine         = review.Engine
	Fold           = review.Fold
	LandResult     = review.LandResult
	Landing        = review.Landing
	LandingOptions = review.LandingOptions
	Order          = review.Order
	Write          = review.Write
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
	NewChanges   = review.NewChanges
	NewLanding   = review.NewLanding
)
