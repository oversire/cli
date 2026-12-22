package conduct

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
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

// RepoDir is a repo of the group of a worker and its folder: a worktree, or the target of a link.
type RepoDir struct {
	Repo string
	Dir  string
}

// WorkerPromptInput is the input of WorkerPrompt. Spec and ParentSpec are the paths of the spec of the ticket and of
// the Overview and the Context of its parent, in the run folder. SpecText and ParentText hold the two Markdown in
// place of the paths for a worker on another machine, which cannot read the run folder.
type WorkerPromptInput struct {
	Key, Title, Parent   string
	Spec, ParentSpec     string
	Run, RunBranch       string
	Group                string
	Worktrees, Linked    []RepoDir
	Report, Shots        string
	Kind                 string // subagent or session
	SpecText, ParentText string
}

var errPromptNeeds = errors.New("the prompt needs a key, a group and a report path")

// WorkerPrompt renders the prompt of a worker: the rules of a worker, with its ticket, its group and the paths of
// its report and its UI shots.
func WorkerPrompt(in WorkerPromptInput) (string, error) {
	if in.Key == "" || in.Group == "" || in.Report == "" {
		return "", errPromptNeeds
	}
	var b bytes.Buffer
	if err := templates.ExecuteTemplate(&b, "worker.md", in); err != nil {
		return "", err
	}
	return b.String(), nil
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
