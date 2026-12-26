// Package providertest gives the names of internal/adapter/adaptertest to the tests of the old tree. Only test files
// import it.
package providertest

import "github.com/oversire/cli/internal/adapter/adaptertest"

type (
	Answer          = adaptertest.Answer
	Answers         = adaptertest.Answers
	ExitError       = adaptertest.ExitError
	Replay          = adaptertest.Replay
	Scenario        = adaptertest.Scenario
	CodeHostOptions = adaptertest.CodeHostOptions
	CIOptions       = adaptertest.CIOptions
	FakeTracker     = adaptertest.FakeTracker
	FakeCodeHost    = adaptertest.FakeCodeHost
)

const (
	Normal       = adaptertest.Normal
	Unauthorized = adaptertest.Unauthorized
)

var (
	NewAnswers = adaptertest.NewAnswers
	NewReplay  = adaptertest.NewReplay
	GH         = adaptertest.GH
	Provider   = adaptertest.Provider
	EventRows  = adaptertest.EventRows
	CodeHost   = adaptertest.CodeHost
	CI         = adaptertest.CI

	NewFakeTracker  = adaptertest.NewFakeTracker
	NewFakeCodeHost = adaptertest.NewFakeCodeHost
	Tracker         = adaptertest.Tracker
	TrackerReads    = adaptertest.TrackerReads
)
