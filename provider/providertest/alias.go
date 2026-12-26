// Package providertest has the fakes and the tracker suites of the old tree. internal/adapter/adaptertest has the
// replay, the answers and the suites of a code host and a CI. Only test files import it.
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
)
