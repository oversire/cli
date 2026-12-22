package conduct

import (
	"reflect"
	"regexp"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestSpecReposReadsTheChangeHeadings(t *testing.T) {
	const spec = "## Overview\nUse cli/conduct/kit.go: not a heading.\n\n### Changes\n\n#### cli/conduct/kit.go\n- New Kit.\n" +
		"#### oversire/Sources/OverSireCore/Conduct.swift\n- A field.\n#### Notes\n- No path.\n" +
		"```bash\n# a comment in a fence\n#### cli/in-a-fence.go\n```\n" +
		"#### cli/conduct/spec.go\n- A parser.\n\n### Tests\n\n#### cli/after-the-tests.go\n- Out of the Changes sections.\n"
	// The headings of the Changes sections give cli and oversire, in the order of known. A fence, a heading with no
	// path and a heading after the sections count for nothing.
	if got := SpecRepos(spec, []string{"cloud", "oversire", "cli", "arbor"}); !reflect.DeepEqual(got, []string{"oversire", "cli"}) {
		t.Fatalf("%q", got)
	}
	// A repo that the root does not have is dropped.
	if got := SpecRepos(spec, []string{"arbor"}); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestSpecReposWithNoHeadingIsEmpty(t *testing.T) {
	for _, spec := range []string{"", "Do the thing in cli/.", "## Overview\n#### cli/x.go\n", "### Change log\n#### cli/x.go\n"} {
		if got := SpecRepos(spec, []string{"cli"}); len(got) != 0 {
			t.Errorf("%q: %q", spec, got)
		}
	}
}

func TestRunBranchAndID(t *testing.T) {
	id := regexp.MustCompile(`^r-[a-z0-9-]{1,60}$`)
	for _, c := range []struct {
		scope         wire.ConductScope
		branch, runID string
	}{
		{epicScope, "epic-4a44bd", "r-4a44bd"},
		{wire.ConductScope{Kind: wire.ConductEpic, Key: "OVERSIRE-5"}, "epic-oversire-5", "r-oversire-5"},
		{wire.ConductScope{Kind: wire.ConductEpic, ShortID: "ACME-142"}, "epic-acme-142", "r-acme-142"},
		{wire.ConductScope{Kind: wire.ConductEpic, Epic: "0B5DB3-XYZ"}, "epic-0b5db3-xyz", "r-0b5db3-xyz"},
		{wire.ConductScope{Kind: wire.ConductParent, Key: "OVERSIRE-1097"}, "oversire-1097", "r-oversire-1097"},
	} {
		if b, r := RunBranch(c.scope), RunID(c.scope); b != c.branch || r != c.runID || !id.MatchString(r) {
			t.Errorf("%+v: %s %s", c.scope, b, r)
		}
	}
}
