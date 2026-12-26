package conduct

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
)

// Suite is one command of a gate: where the CLI posts it to Verify.
type Suite struct {
	Repo string   // the folder name of the repo in the workspace
	Dir  string   // the folder of the command
	Cmd  []string // the command and its arguments
}

// MergeSuites gives the suites of gate 2: each active suite of the test map of a repo whose root holds a file
// that the merge changed in that repo (a root "." holds all). changed and maps are keyed by the folder name of
// the repo. The order is that of the repos.
func MergeSuites(maps map[string]checks.TestMap, worktree string, changed map[string][]string) []Suite {
	var out []Suite
	for _, repo := range sortedKeys(changed) {
		if m, ok := maps[repo]; ok && len(changed[repo]) > 0 {
			out = addSuites(out, repo, m, worktree, func(root string) bool {
				return root == "." || slices.ContainsFunc(changed[repo], func(f string) bool { return f == root || strings.HasPrefix(f, root+"/") })
			})
		}
	}
	return out
}

// FullSuites gives the suites of gate 3: each active suite of each repo, then each extra command of the run as
// sh -c <line> in the worktree of its repo. An extra line that is not <repo>:<command>, or that names a repo
// outside repos, is an error.
func FullSuites(maps map[string]checks.TestMap, worktree string, repos, extra []string) ([]Suite, error) {
	var out []Suite
	for _, repo := range repos {
		if m, ok := maps[repo]; ok {
			out = addSuites(out, repo, m, worktree, func(string) bool { return true })
		}
	}
	for _, line := range extra {
		repo, cmd, found := strings.Cut(line, ":")
		if !found || cmd == "" || !slices.Contains(repos, repo) {
			return nil, fmt.Errorf("The extra check %q is not <repo>:<command line> with a repo of the run.", line) //nolint:staticcheck // a person reads the text
		}
		out = append(out, Suite{Repo: repo, Dir: filepath.Join(worktree, repo), Cmd: []string{"sh", "-c", cmd}})
	}
	return out, nil
}

// addSuites appends each suite of the map of repo that hold passes, in the order of the map. A suite with no
// command that the gate can run is left out.
func addSuites(out []Suite, repo string, m checks.TestMap, worktree string, hold func(root string) bool) []Suite {
	if m.State != checks.TestMapActive {
		return out
	}
	for _, s := range m.Suites {
		if cmd := suiteCmd(s); len(cmd) > 0 && hold(s.Root) {
			out = append(out, Suite{Repo: repo, Dir: filepath.Join(worktree, repo, filepath.FromSlash(s.Root)), Cmd: cmd})
		}
	}
	return out
}

// suiteCmd gives the command of a suite: the command of the map, else the command of its build system.
func suiteCmd(s checks.TestMapSuite) []string {
	if len(s.Command) > 0 {
		return s.Command
	}
	switch s.Kind {
	case checks.TestMapSwiftPM:
		return []string{"swift", "test"}
	case checks.TestMapGo:
		return []string{"go", "test", "./..."}
	case checks.TestMapXcode:
		return []string{"xcodebuild", "test"}
	case checks.TestMapNode:
		return []string{"npm", "test"}
	case checks.TestMapCargo:
		return []string{"cargo", "test"}
	}
	return nil
}

// sessionIDs are the env names that bind a run to the session of an agent. A test of the daemon refuses an agent
// call when it sees one (TestSessionStartAgentRefused).
var sessionIDs = []string{"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "OPENCODE_SESSION_ID"} //nolint:gochecknoglobals // a fixed list that no code changes

// GateEnv gives the env of a gate run: the env of the conductor with no session id of an agent. The env of a
// Verify request replaces the whole env of the run, so the gate sends all of it.
func GateEnv(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" && !slices.Contains(sessionIDs, k) {
			m[k] = v
		}
	}
	return m
}

// MergeComment gives the Markdown comment of the tracker for the merge of a ticket: the merge commits, gate 1
// (the tests of the report), gate 2, the differences from the spec, and what is open.
func MergeComment(run ConductRun, w ConductWorker, m ConductMerge) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Merged into `%s`", run.Branch)
	if len(m.Commits) > 0 {
		fmt.Fprintf(&b, ": %s", commitsText(m.Commits))
	}
	b.WriteString(".\n")
	if rep := w.Report; rep != nil {
		b.WriteString("\n**Gate 1** (the worker)\n\n")
		if len(rep.Tests) == 0 {
			b.WriteString("- No test command.\n")
		}
		for _, t := range rep.Tests {
			fmt.Fprintf(&b, "- `%s`: %s\n", t.Cmd, testLine(t.Passed, t.Failed))
		}
	}
	if g := m.Gate; g != nil {
		fmt.Fprintf(&b, "\n**Gate 2** (the merge): %s\n", g.State)
		for _, r := range g.Runs {
			fmt.Fprintf(&b, "\n- `%s` in %s: %s\n", strings.Join(r.Cmd, " "), r.Repo, testLine(r.Passed, r.Failed))
		}
	}
	if rep := w.Report; rep != nil {
		if len(rep.Differs) > 0 {
			b.WriteString("\n**Differences from the spec**\n\n")
			for _, d := range rep.Differs {
				fmt.Fprintf(&b, "- `%s`: %s\n", d.File, d.Why)
			}
		}
		if len(rep.Open) > 0 {
			b.WriteString("\n**Open**\n\n")
			for _, o := range rep.Open {
				fmt.Fprintf(&b, "- %s\n", o)
			}
		}
	}
	return b.String()
}

// testLine gives the result of a test command: 25 passed, or 23 passed, 2 failed.
func testLine(passed, failed int) string {
	s := fmt.Sprintf("%d passed", passed)
	if failed > 0 {
		s += fmt.Sprintf(", %d failed", failed)
	}
	return s
}

// sortedKeys gives the keys of a map, sorted.
func sortedKeys[M ~map[string]V, V any](m M) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
