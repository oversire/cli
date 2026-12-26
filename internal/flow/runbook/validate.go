package runbook

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

// MaxRounds is the highest round limit of a review.
const MaxRounds = 5

// Problem is one rule that a runbook breaks. Step is empty for a problem of the full runbook.
type Problem struct {
	Step string `json:"step"`
	Text string `json:"text"`
}

var (
	stepID      = regexp.MustCompile(`^[a-z0-9-]+$`)
	placeholder = regexp.MustCompile(`\{([A-Za-z_]+)\}`)
)

func placeholderNames() []string {
	return []string{"key", "url", "title", "item", "workspace", "project", "round", "notes", "group", "worktree", "done"}
}

// Validate checks the rules of a runbook, but not the agent list.
func Validate(b settings.Runbook) []Problem {
	var out []Problem
	for _, p := range check(b, nil) {
		out = append(out, p.Problem)
	}
	return out
}

// check gives the problems of b in the order of the steps. agent, when not nil, gives the problem of the agent of a step.
func check(b settings.Runbook, agent func(label string, s settings.RunbookStep) *CheckProblem) []CheckProblem {
	var out checkList
	if strings.TrimSpace(b.Name) == "" {
		out.add("", "The runbook has no name.")
	}
	if len(b.Steps) == 0 {
		out.add("", "The runbook has no steps.")
	}
	seen := map[string]bool{}
	fixes := map[string]string{} // fix step to its review
	for i, s := range b.Steps {
		label := cmp.Or(s.Name, s.ID)
		if !stepID.MatchString(s.ID) {
			out.add(s.ID, "%s: the id must use only a-z, 0-9 and -.", label)
		}
		if seen[s.ID] {
			out.add(s.ID, "%s: two steps have the id %s.", label, s.ID)
		}
		seen[s.ID] = true
		if strings.TrimSpace(s.Name) == "" {
			out.add(s.ID, "Step %d has no name.", i+1)
		}
		if agent != nil {
			if p := agent(label, s); p != nil {
				out = append(out, *p)
			}
		}
		out.prompt(s, label)
		if i == 0 && s.PauseBefore {
			out.add(s.ID, "%s: the first step cannot pause before it starts.", label)
		}
		if s.Review != nil {
			out.review(b, i, label, fixes)
		}
	}
	return out
}

type checkList []CheckProblem

func (l *checkList) add(step, format string, a ...any) {
	*l = append(*l, CheckProblem{Problem: Problem{Step: step, Text: fmt.Sprintf(format, a...)}, Level: levelError})
}

func (l *checkList) prompt(s settings.RunbookStep, label string) {
	if !strings.Contains(s.Prompt, "{done}") {
		l.add(s.ID, "%s: the prompt has no {done}.", label)
	}
	for _, m := range placeholder.FindAllStringSubmatch(s.Prompt, -1) {
		if !slices.Contains(placeholderNames(), m[1]) {
			l.add(s.ID, "%s: {%s} is not a placeholder.", label, m[1])
		}
	}
}

// review checks the review of step i. fixes holds the review of each fix step before it.
func (l *checkList) review(b settings.Runbook, i int, label string, fixes map[string]string) {
	s := b.Steps[i]
	if s.Review.Rounds < 0 || s.Review.Rounds > MaxRounds {
		l.add(s.ID, "%s: the rounds must be 0 to %d.", label, MaxRounds)
	}
	j := b.Index(s.Review.Fix)
	if j <= i {
		l.add(s.ID, "%s: the fix step must be a step after the review.", label)
		return
	}
	if b.Steps[j].Review != nil {
		l.add(s.ID, "%s: the fix step cannot be a review.", label)
	}
	if other := fixes[s.Review.Fix]; other != "" {
		name := other
		if o := b.Step(other); o != nil {
			name = o.Name
		}
		l.add(s.ID, "%s: %s is the fix step of %s already.", label, b.Steps[j].Name, name)
	}
	fixes[s.Review.Fix] = s.ID
}

// validateStart checks the start: the runbook, the item, the repo, the start step, the place and the agent of each step.
func validateStart(s RunbookStart) []Problem {
	out := Validate(s.Runbook)
	if s.Item.Key == "" {
		out = append(out, Problem{Text: "The start needs an item with a key."})
	}
	if s.Repo == "" {
		out = append(out, Problem{Text: "The start needs a repo."})
	}
	if s.StartAt != "" && s.Runbook.Index(s.StartAt) < 0 {
		out = append(out, Problem{Step: s.StartAt, Text: fmt.Sprintf("The runbook has no step %q to start at.", s.StartAt)})
	}
	out = append(out, placeProblems(s)...)
	for _, name := range slices.Sorted(maps.Keys(s.Agents)) {
		out = append(out, launchProblems(name, s.Agents[name])...)
	}
	for _, st := range s.Runbook.Steps {
		if _, ok := s.Agents[st.Agent]; !ok {
			out = append(out, Problem{Step: st.ID, Text: fmt.Sprintf("The agent %q is not in the agents of the start.", st.Agent)})
		}
	}
	return out
}

// placeProblems checks the place, the tab and the work folder of a start.
func placeProblems(s RunbookStart) []Problem {
	var out []Problem
	switch {
	case s.Place != "" && s.Place != PlaceTab && s.Place != PlaceWorkspace:
		out = append(out, Problem{Text: fmt.Sprintf("The place %q is not tab or workspace.", s.Place)})
	case s.Place != PlaceTab && (s.Tab != nil || s.WorkDir != ""):
		out = append(out, Problem{Text: "tab and workDir need the place tab."})
	case s.Place == PlaceTab && s.Tab == nil:
		out = append(out, Problem{Text: "place tab needs a tab."})
	}
	// The app runs on macOS and sends Unix paths: a daemon on another OS still accepts them.
	if s.WorkDir != "" && !filepath.IsAbs(s.WorkDir) && !strings.HasPrefix(s.WorkDir, "/") {
		out = append(out, Problem{Text: "workDir is not an absolute path."})
	}
	if s.Tab != nil && (s.Tab.Key == "" || s.Tab.Title == "") {
		out = append(out, Problem{Text: "tab needs a key and a title."})
	}
	return out
}

// launchProblems checks the launch of one agent of a start.
func launchProblems(name string, a session.AgentLaunch) []Problem {
	var out []Problem
	if err := (session.LaunchRequest{Env: a.Env, EnvSecrets: a.EnvSecrets}).CheckEnv(); err != nil {
		out = append(out, Problem{Text: fmt.Sprintf("The agent %s: %v", name, err)})
	}
	if a.DefinedAccount != "" && !agent.ValidAccountID(a.DefinedAccount) {
		out = append(out, Problem{Text: fmt.Sprintf("The agent %s: the account %q is not <harness>:<name>.", name, a.DefinedAccount)})
	}
	// An agent kind of the runtime starts itself: it takes no command, env or account.
	if a.RuntimeAgent != "" {
		var fields []string
		for _, f := range []struct {
			set  bool
			name string
		}{{a.Command != "", "command"}, {len(a.Env) > 0, "env"}, {len(a.EnvSecrets) > 0, "envSecrets"}, {a.DefinedAccount != "", "definedAccount"}} {
			if f.set {
				fields = append(fields, f.name)
			}
		}
		if len(fields) > 0 {
			out = append(out, Problem{Text: fmt.Sprintf("The agent %s: an agent kind of the runtime takes no %s.", name, strings.Join(fields, ", "))})
		}
	}
	return out
}

// fixOf gives the review whose fix step is id, else nil.
func fixOf(b settings.Runbook, id string) *settings.RunbookStep {
	for i := range b.Steps {
		if r := b.Steps[i].Review; r != nil && r.Fix == id {
			return &b.Steps[i]
		}
	}
	return nil
}
