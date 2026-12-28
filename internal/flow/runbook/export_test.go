package runbook

import (
	"testing"

	"github.com/oversire/cli/internal/settings"
)

// The rig of the engine tests, for the tests of the routes in package runbook_test.

var (
	Linear = linear
	Prompt = prompt
	T0     = t0
)

// RouteRig gives an engine with fakes, and a function that waits for its background work.
func RouteRig(t *testing.T) (*Engine, func()) {
	g := newRig(t)
	return g.e, g.e.wg.Wait
}

// StartOf is a start of the runbook b for the item with key.
func StartOf(key string, b settings.Runbook) RunbookStart {
	it := item
	it.Key = key
	return RunbookStart{Item: it, Repo: "/r/app", Runbook: b, Agents: agents}
}
