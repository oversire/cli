package testmap

import (
	"context"

	"github.com/oversire/cli/internal/checks"
)

// aiSuite serves the ai and manual suites. The units come from the map, not from a build graph.
// The selector matches a command to the suite by the suite command, so Match gives false.
type aiSuite struct{}

func (aiSuite) Kind() checks.TestMapKind                 { return checks.TestMapAI }
func (aiSuite) Detect([]string) []string                 { return nil }
func (aiSuite) Manifests(string) []string                { return nil }
func (aiSuite) Match([]string) (Match, bool)             { return Match{}, false }
func (aiSuite) Results([]byte) (passed, failed []string) { return nil, nil }

func (aiSuite) Build(context.Context, string) (checks.TestGraph, error) {
	return checks.TestGraph{Kind: checks.TestMapAI}, nil
}

func (aiSuite) Stale(context.Context, string, checks.TestGraph, []string) (bool, error) {
	return false, nil
}

// Rewrite adds the args of each unit to the command. A unit with no args cannot run alone, so the command stays whole.
func (aiSuite) Rewrite(argv []string, _ Match, units []checks.TestGraphUnit) []string {
	out := append([]string(nil), argv...)
	for _, u := range units {
		if len(u.Args) == 0 {
			return argv
		}
		out = append(out, u.Args...)
	}
	return out
}
