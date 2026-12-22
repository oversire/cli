package conduct

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

// gateMaps are the test maps of three repos: cli is active, with a go suite at the root and a manual suite in
// cmd; oversire is off; cloud is active, with a node suite at the root.
func gateMaps() map[string]wire.TestMap {
	return map[string]wire.TestMap{
		"cli": {Repo: "oversire/cli", State: wire.TestMapActive, Suites: []wire.TestMapSuite{
			{ID: "go:.", Kind: wire.TestMapGo, Root: "."},
			{ID: "manual:cmd", Kind: wire.TestMapManual, Root: "cmd", Command: []string{"go", "test", "./cmd/..."}},
		}},
		"oversire": {Repo: "oversire/oversire", State: wire.TestMapOff, Suites: []wire.TestMapSuite{{ID: "swiftpm:.", Kind: wire.TestMapSwiftPM, Root: "."}}},
		"cloud":    {Repo: "oversire/cloud", State: wire.TestMapActive, Suites: []wire.TestMapSuite{{ID: "node:.", Kind: wire.TestMapNode, Root: "."}}},
	}
}

func TestMergeSuitesPicksTheSuitesOfTheChangedFiles(t *testing.T) {
	// A suite runs when its root holds a changed file, with the command of the map, else that of its build
	// system. A root "." holds all. A map that is off gives no suite.
	got := MergeSuites(gateMaps(), "/w", map[string][]string{"cli": {"cmd/oversire/x.go", "README.md"}, "cloud": {"src/index.ts"}, "oversire": {"Sources/x.swift"}})
	want := []Suite{
		{Repo: "cli", Dir: filepath.Join("/w", "cli"), Cmd: []string{"go", "test", "./..."}},
		{Repo: "cli", Dir: filepath.Join("/w", "cli", "cmd"), Cmd: []string{"go", "test", "./cmd/..."}},
		{Repo: "cloud", Dir: filepath.Join("/w", "cloud"), Cmd: []string{"npm", "test"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	// A file outside the root of a suite does not select it. A repo with no map, or with no change, gives none.
	got = MergeSuites(gateMaps(), "/w", map[string][]string{"cli": {"README.md"}, "arbor": {"x.go"}, "cloud": {}})
	want = []Suite{{Repo: "cli", Dir: filepath.Join("/w", "cli"), Cmd: []string{"go", "test", "./..."}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	if got := MergeSuites(gateMaps(), "/w", nil); got != nil {
		t.Fatalf("%+v", got)
	}
}

func TestFullSuitesAddsTheExtraCommands(t *testing.T) {
	// Each active suite of each repo, then each extra command as sh -c in the worktree of its repo.
	got, err := FullSuites(gateMaps(), "/w", []string{"cli", "oversire", "cloud"}, []string{"oversire:CONFIG=debug ./build.sh --selftest", "cli:go vet ./..."})
	want := []Suite{
		{Repo: "cli", Dir: filepath.Join("/w", "cli"), Cmd: []string{"go", "test", "./..."}},
		{Repo: "cli", Dir: filepath.Join("/w", "cli", "cmd"), Cmd: []string{"go", "test", "./cmd/..."}},
		{Repo: "cloud", Dir: filepath.Join("/w", "cloud"), Cmd: []string{"npm", "test"}},
		{Repo: "oversire", Dir: filepath.Join("/w", "oversire"), Cmd: []string{"sh", "-c", "CONFIG=debug ./build.sh --selftest"}},
		{Repo: "cli", Dir: filepath.Join("/w", "cli"), Cmd: []string{"sh", "-c", "go vet ./..."}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := FullSuites(gateMaps(), "/w", []string{"arbor"}, nil); err != nil || got != nil {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestFullSuitesRefusesABadExtraLine(t *testing.T) {
	// A line with no colon, a repo outside the run, or no command.
	for _, line := range []string{"oversire", "nope:go test ./...", "cli:"} {
		if _, err := FullSuites(gateMaps(), "/w", []string{"cli", "oversire"}, []string{line}); err == nil ||
			err.Error() != "The extra check \""+line+"\" is not <repo>:<command line> with a repo of the run." {
			t.Errorf("%q: %v", line, err)
		}
	}
}

func TestGateEnvDropsTheSessionIDs(t *testing.T) {
	// The whole env stays, with no session id of an agent. A line with no name gives nothing.
	env := []string{"PATH=/bin", "CLAUDE_CODE_SESSION_ID=s1", "CODEX_THREAD_ID=t1", "OPENCODE_SESSION_ID=o1", "HOME=/Users/fritz", "X=a=b", "broken", "=empty"}
	want := map[string]string{"PATH": "/bin", "HOME": "/Users/fritz", "X": "a=b"}
	if got := GateEnv(env); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if got := GateEnv(nil); got == nil || len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestMergeCommentHasCommitsTestsAndDifferences(t *testing.T) {
	at := time.Date(2026, 12, 21, 23, 40, 0, 0, time.UTC)
	run := wire.ConductRun{Branch: "epic-4a44bd"}
	w := wire.ConductWorker{Key: "OVERSIRE-1091", Report: &wire.ConductReport{Verdict: "done",
		Tests:   []wire.ConductTest{{Cmd: "swift test --filter PlanGraphTests", Passed: 31}, {Cmd: "go test ./wire", Passed: 12, Failed: 2}},
		Differs: []wire.ConductDiffer{{File: "plan_view.swift", Why: "The spec names queue_page.swift; it moved."}},
		Open:    []string{"A manual check of the start dialog."}}}
	m := wire.ConductMerge{State: "merged", Commits: map[string]string{"oversire": "5c8f0d1", "cli": "b03d91a"}, At: at,
		Gate: &wire.ConductGate{Gate: 2, State: "passed", Runs: []wire.ConductGateRun{{Repo: "cli", Cmd: []string{"go", "test", "./wire"}, Passed: 40}}, At: at}}
	want := "Merged into `epic-4a44bd`: cli b03d91a, oversire 5c8f0d1.\n" +
		"\n**Gate 1** (the worker)\n\n- `swift test --filter PlanGraphTests`: 31 passed\n- `go test ./wire`: 12 passed, 2 failed\n" +
		"\n**Gate 2** (the merge): passed\n\n- `go test ./wire` in cli: 40 passed\n" +
		"\n**Differences from the spec**\n\n- `plan_view.swift`: The spec names queue_page.swift; it moved.\n" +
		"\n**Open**\n\n- A manual check of the start dialog.\n"
	if got := MergeComment(run, w, m); got != want {
		t.Fatalf("got\n%s", got)
	}
	// With no report and no gate, the comment is the line of the merge.
	if got := MergeComment(run, wire.ConductWorker{}, wire.ConductMerge{State: "conflict"}); got != "Merged into `epic-4a44bd`.\n" {
		t.Fatalf("got\n%s", got)
	}
	// A merge with no commit names nothing.
	if got := MergeComment(run, wire.ConductWorker{Report: &wire.ConductReport{}}, wire.ConductMerge{}); !strings.Contains(got, "- No test command.\n") {
		t.Fatalf("got\n%s", got)
	}
}
