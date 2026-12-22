package conduct

import (
	"cmp"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/oversire/cli/wire"
)

// ConductorPrompt is the first prompt of a launched conductor: it starts the run with the same choices as the
// launch, then it follows the playbook.
func ConductorPrompt(s wire.ConductStart) string {
	return fmt.Sprintf("You are the conductor of a run of %s. Run `oversire conduct start %s` with these flags: %s. "+
		"Then run `oversire conduct playbook --run %s` with the id that the start command gives, and follow it.",
		ScopeLabel(s.Scope), cmp.Or(s.Scope.ShortID, s.Scope.Epic, s.Scope.Key), startFlags(s), RunID(s.Scope))
}

// startFlags gives the flags of `oversire conduct start` that make the choices of a start.
func startFlags(s wire.ConductStart) string {
	var flags []string
	if s.Conductor.Harness != "" {
		if s.Conductor.Model != "" {
			flags = append(flags, "--conductor "+quote(s.Conductor.Harness+":"+s.Conductor.Model))
		} else {
			flags = append(flags, "--conductor "+quote(s.Conductor.Harness))
		}
	}
	if s.Machine != "" {
		flags = append(flags, "--machine "+quote(s.Machine))
	}
	flags = append(flags, fmt.Sprintf("--slots %d", s.Slots), "--workers "+string(s.Workers))
	if s.Agent != "" {
		flags = append(flags, "--agent "+quote(s.Agent))
	}
	if len(s.Repos) > 0 {
		flags = append(flags, "--repos "+quote(strings.Join(s.Repos, ",")))
	}
	if len(s.WorkerMachines) > 0 {
		flags = append(flags, "--worker-machines "+quote(strings.Join(s.WorkerMachines, ",")))
	}
	flags = append(flags, "--gate-merge "+string(s.Gates.Merge), "--finish "+string(s.Gates.Finish))
	for _, extra := range s.Gates.Extra {
		flags = append(flags, "--finish-check "+quote(extra))
	}
	return strings.Join(flags, " ")
}

// quote puts a value in double quotes when it has a space.
func quote(v string) string {
	if strings.ContainsAny(v, " \t") {
		return fmt.Sprintf("%q", v)
	}
	return v
}

// WorkerPrompt is the prompt of a worker: the parts of the rules of a subagent, with the ticket and its group.
type WorkerPrompt struct {
	Run, Key, Title, Spec    string
	ParentKey, ParentSpec    string // the Overview and the Context of the parent spec
	Group, Branch, RunBranch string
	Files                    string // $RUN
	Repos, Links             []string
	Kind                     wire.ConductWorkerKind
}

// String gives the prompt, in Simplified Technical English.
func (p WorkerPrompt) String() string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line("You are a worker of the conductor run %s (%s). You do one ticket: %s %s. You do not edit a file outside this ticket.", p.Run, p.RunBranch, p.Key, p.Title)
	line("The conductor merges. You do not merge, you do not push, you do not rebase, and you do not run a tracker command. Do not change a hook setting.")
	line("")
	line("## Your spec")
	line("")
	line("%s", strings.TrimSpace(p.Spec))
	line("")
	line("## The parent spec")
	line("The parent spec wins on a signature; report the difference.")
	line("")
	line("%s", strings.TrimSpace(p.ParentSpec))
	line("")
	line("## Your group")
	line("")
	line("Folder: %s. Branch: %s, from %s.", p.Group, p.Branch, p.RunBranch)
	line("Worktrees: %s.", strings.Join(p.Repos, ", "))
	line("Read-only links: %s. Do not edit a file through a link.", strings.Join(p.Links, ", "))
	line("Read AGENTS.md at the root of the group, then AGENTS.md of each repo that you change.")
	line("The run files go in %s: your report, and the UI shots in %s.", p.Files, filepath.Join(p.Files, "shots", p.Key))
	line("")
	line("## Build and test")
	line("")
	line("- Run each build and test command through `oversire verify --`. Run only the localized tests of your spec. Do not run the full suites.")
	line("- Run `oversire pace gate` before each test or build run, after each commit, and at each safe point. When it says park, stop at once and end your turn with `PARKED`. Your worktree stays. The conductor continues you when the pace allows.")
	line("")
	line("## Contract")
	line("")
	line("- When you change a wire type, edit `oversire/Contract/` first. Copy each changed file byte for byte to `cli/contract/` and `cloud/src/contract/`.")
	line("- Run `scripts/contract-check.sh` in `cli`, and `npm run contract:check` in `cloud`.")
	line("")
	line("## Commit")
	line("")
	line("- Commit in each worktree that you change: `git add <paths>`, then `git commit -m \"<one line, imperative>\" -m \"Item: %s\"`.", p.Key)
	line("- Leave no change that is not committed. `git status --porcelain` must print nothing.")
	line("")
	line("## The end")
	line("")
	line("1. Write the report as JSON in %s: verdict (done or blocked), note, commits (repo to sha), tests (cmd, passed, failed), differs (file, why), shots, open.", filepath.Join(p.Files, "reports", p.Key+".json"))
	line("2. Run `oversire worker done --verdict done --report-file <that file>`, or `--verdict blocked` when you cannot go on.")
	line("3. End with one short line, then `DONE` or `BLOCKED`.")
	return b.String()
}

// ParentContext gives the Overview and the Context sections of the parent spec, for the prompt of a worker.
func ParentContext(markdown string) string {
	var out []string
	keep, level := false, 0
	for _, line := range strings.Split(markdown, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") {
			depth := len(t) - len(strings.TrimLeft(t, "#"))
			title := strings.TrimSpace(t[depth:])
			if depth <= level {
				keep = false
			}
			if title == "Overview" || title == "Context" {
				keep, level = true, depth
			}
		} else if t == "---" {
			keep = false
		}
		if keep {
			out = append(out, line)
		}
	}
	return blankRuns.ReplaceAllString(strings.TrimSpace(strings.Join(out, "\n")), "\n\n")
}

// blankRuns is three or more line breaks in a row.
var blankRuns = regexp.MustCompile(`\n{3,}`)
