package finding

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
)

const (
	fixRunbook = "fix"
	fixLabel   = "ci-waste"
)

// FixOptions holds what a Fixer reads and calls.
type FixOptions struct {
	Findings *Routes // the findings, with the event and the news of a change
	Settings *settings.Book
	Runbook  func(id string) error // the runbook is there
	// Review gives the review line of a project, "" when it is not known.
	Review func(ctx context.Context, who server.Who, project string) string
	Create func(ctx context.Context, who server.Who, project, title, body string, labels []string) (key string, err error)
	Start  func(ctx context.Context, who server.Who, key, runbook string) (run string, err error)
}

// Fixer makes the item of a finding and starts its fix.
type Fixer struct {
	o  FixOptions
	mu sync.Mutex // one fix at a time: two calls make one item
}

func NewFixer(o FixOptions) *Fixer {
	x := &Fixer{o: o}
	o.Findings.prompts = x.copyPrompt
	return x
}

// Actions gives the entry of the table that fixes a finding.
func (x *Fixer) Actions() []action.Spec {
	arg := func(name, help string, required bool) action.Arg {
		return action.Arg{Name: name, Type: action.String, Help: help, Required: required}
	}
	return []action.Spec{{ID: "finding.fix", Title: "Fix CI finding", Kind: action.Outward, Command: "verify findings fix", HumanOnly: true,
		Help: "Makes an item for the finding. `mode` session (default) also starts the Fix runbook on it. `project` is needed when no project links the repo.",
		Args: []action.Arg{arg("id", "The finding id.", true), arg("project", "The project identifier.", false), arg("mode", "session or item.", false)},
		Run:  x.fix}}
}

func (x *Fixer) fix(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct{ ID, Project, Mode string }
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	session := in.Mode == "" || in.Mode == "session"
	if !session && in.Mode != "item" {
		return action.Answer{}, action.NotAllowed("The mode must be session or item.")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	f, ok, err := x.o.Findings.st.Get(in.ID)
	switch {
	case err != nil:
		return action.Answer{}, err
	case !ok:
		return action.Answer{}, action.NotAllowed("No finding has this id.")
	}
	if session {
		if err := x.o.Runbook(fixRunbook); err != nil {
			return action.Answer{}, action.NotAllowed("There is no Fix runbook. Add it again in Settings › Runbooks › Restore defaults.")
		}
	}
	by := string(checks.ByHuman)
	if call.Who.Type == event.ActorAgent {
		by = string(checks.ByAgent)
	}
	// An open finding with an item keeps it: the last try made it. A finding that the detector opened again gets a new one.
	key, made := f.Item, false
	if f.State != checks.FindingOpen || f.ChangedBy == checks.ByDetector {
		key = ""
	}
	if key == "" {
		if key, err = x.create(ctx, call.Who, f, in.Project); err != nil {
			return action.Answer{}, err
		}
		made = true
	}
	answer := action.Answer{Summary: key + " made", Data: map[string]any{"item": key}}
	if !made {
		answer.Summary = key + " is the item of this finding already."
	}
	patch := checks.VerifyFindingPatch{State: checks.FindingOpen, Item: key}
	var failed error
	if session {
		run, err := x.o.Start(ctx, call.Who, key, fixRunbook)
		if err != nil {
			failed = action.NotAllowed("%s has the finding. The Fix runbook did not start: %s", key, err)
		} else {
			patch.State, patch.Run = checks.FindingInProgress, run
			answer = action.Answer{Summary: key + " · Fix runbook started", Data: map[string]any{"item": key, "run": run}}
		}
	}
	if _, err := x.o.Findings.set(ctx, f.ID, patch, by); err != nil {
		return action.Answer{}, fmt.Errorf("%s is made, but the finding did not change: %w", key, err)
	}
	return answer, failed
}

// copyPrompt is the text of "Copy prompt", with the review line of the only project that links the repo.
func (x *Fixer) copyPrompt(ctx context.Context, who server.Who, f checks.VerifyFinding) string {
	review := ""
	if linked := x.o.Settings.Now().ProjectsOfRepo(f.Repo); len(linked) == 1 {
		review = x.o.Review(ctx, who, linked[0])
	}
	return prompt(f, f.Item, review)
}

// create makes the item of the finding in the project arg, else in the only project that links the repo.
func (x *Fixer) create(ctx context.Context, who server.Who, f checks.VerifyFinding, project string) (string, error) {
	if project == "" {
		linked := x.o.Settings.Now().ProjectsOfRepo(f.Repo)
		if len(linked) != 1 {
			return "", action.NotAllowed("No project links %s. Choose a project.", f.Repo)
		}
		project = linked[0]
	}
	title := fmt.Sprintf("Fix CI waste: %s (%s)", f.Title, f.Repo)
	return x.o.Create(ctx, who, project, title, itemBody(f, x.o.Review(ctx, who, project)), []string{fixLabel})
}

// itemBody is the description of the item of a finding: summaries only, no log lines.
func itemBody(f checks.VerifyFinding, review string) string {
	var s strings.Builder
	fmt.Fprintf(&s, "OverSire found CI waste in %s.\n\n", f.Repo)
	fmt.Fprintf(&s, "- Finding: `%s`\n- Repository: %s\n", f.ID, f.Repo)
	if w := workflow(f); w != "" {
		fmt.Fprintf(&s, "- Workflow: `%s`\n", w)
	}
	fmt.Fprintf(&s, "- Detector: %s", detectorName(f.Detector))
	if f.Rule != "" {
		fmt.Fprintf(&s, ". Rule: %s", f.Rule)
	}
	s.WriteString("\n")
	if c := cost(f); c != "" {
		fmt.Fprintf(&s, "- Cost: %s\n", c)
	}
	s.WriteString("\n## Evidence\n\n")
	for _, line := range evidence(f) {
		fmt.Fprintf(&s, "- %s\n", line)
	}
	if f.Why != "" {
		fmt.Fprintf(&s, "\n## Why, from the AI\n\n%s\n", f.Why)
	}
	if f.Diff != "" {
		fmt.Fprintf(&s, "\n## Proposed change (proposed, not checked)\n\n```diff\n%s\n```\n", f.Diff)
	}
	if len(f.Steps) > 0 {
		s.WriteString("\n## Steps\n\n")
		for i, step := range f.Steps {
			fmt.Fprintf(&s, "%d. %s\n", i+1, step)
		}
	}
	fmt.Fprintf(&s, "\n## Task\n\n%s\n", prompt(f, "", review))
	if review == "" {
		review = "- Review: unknown."
	}
	fmt.Fprintf(&s, "\n## This session\n\n%s\n", review)
	fmt.Fprintf(&s, "\nRead the finding with `oversire verify findings show %s --json`.\n", f.ID)
	return s.String()
}

// The fix prompts, one for each detector. The app has the same text.
var prompts = map[string]string{
	"passedInputs":      "Make {workflow} in {repo} skip a run on a tree that already passed. Use a path filter or a check of the tree id. Evidence: {evidence}.",
	"doubleTrigger":     "Make {workflow} in {repo} run one time for each PR push. Limit the push trigger to the main branch, or add a concurrency group. Evidence: {evidence}.",
	"staleRuns":         "Add a concurrency group with `cancel-in-progress: true` to {workflow} in {repo}, by workflow and branch. Do not cancel runs on the main branch. Evidence: {evidence}.",
	"noTimeout":         "Add `timeout-minutes` to each job of {workflow} in {repo}. Use 3x the p90 of the evidence, rounded up to 5 minutes. Do not change other steps. Evidence: {evidence}.",
	"coldBuild":         "Add a cache step to the slow job of {workflow} in {repo}. Key the cache on the lock files of the build tool. Evidence: {evidence}.",
	"releaseTestsAgain": "Make the release of {workflow} in {repo} skip the tests when the same tree already passed in CI. Keep the build and the publish steps. Evidence: {evidence}.",
	"fanOut":            "Make the runs in other repos that {repo} starts by repository_dispatch start only when they must. Add a path or event filter in {workflow}. Evidence: {evidence}.",
	"flaky":             "Find the test or step of {workflow} in {repo} that fails and then passes on the same commit. Make it stable or mark it. Do not remove the test. Evidence: {evidence}.",
	"reruns":            "Find why the runs of {workflow} in {repo} need a second attempt. Fix the cause in the workflow or the setup, not with an automatic retry. Evidence: {evidence}.",
	"pushBeforePass":    "Add a local check before a push in {repo}: a pre-push hook or a step in the agent instructions that runs Verify first. Evidence: {evidence}.",
	"machineSetup":      "Move the build folders of {repo} out of the synced or indexed folder, or add them to the ignore list of the sync tool. Change only the setup files. Evidence: {evidence}.",
	"mapError":          "Correct the test map of {repo}, so that the change of the evidence selects the test that failed. Change only the map. Evidence: {evidence}.",
}

const (
	defaultPrompt = "Fix the CI waste \"{finding}\" in {repo} ({workflow}). Rule: {rule}. Evidence: {evidence}."
	promptTail    = "Change only the CI or setup files of the finding. Make the smallest change.\n" +
		"Run `oversire verify -- <the test command of the repo>` before you commit."
)

// prompt fills the template of the detector. item is "" when the finding has no item yet.
func prompt(f checks.VerifyFinding, item, review string) string {
	t, ok := prompts[f.Detector]
	if !ok {
		t = defaultPrompt
	}
	rule := f.Rule
	if rule == "" {
		rule = detectorName(f.Detector)
	}
	w := workflow(f)
	if w == "" {
		w = "the workflow"
	}
	// One pass, so that a value with braces stays as it is.
	t = strings.NewReplacer("{finding}", f.Title, "{repo}", f.Repo, "{workflow}", w, "{rule}", rule,
		"{evidence}", strings.Join(evidence(f), "; ")).Replace(t)
	if f.Why != "" {
		t += "\nWhy: " + f.Why
	}
	if f.Diff != "" {
		t += "\nA proposed change (proposed, not checked):\n```diff\n" + f.Diff + "\n```"
	}
	t += "\n" + promptTail
	if item != "" {
		t += "\nCommit with an \"Item: " + item + "\" line."
	}
	if review != "" {
		t += "\n" + review
	}
	return t
}

func workflow(f checks.VerifyFinding) string {
	if f.Subject != "" {
		return f.Subject
	}
	return f.Workflow
}

// detectorName splits a camel case name: "noTimeout" is "No timeout".
func detectorName(name string) string {
	var out []rune
	for _, c := range name {
		switch {
		case len(out) == 0:
			out = append(out, unicode.ToUpper(c))
		case unicode.IsUpper(c):
			out = append(out, ' ', unicode.ToLower(c))
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

// minutes rounds and groups: "2,552".
func minutes(m float64) string {
	s := strconv.FormatInt(int64(math.Round(m)), 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// cost is "2,552 min in 30 days", or "".
func cost(f checks.VerifyFinding) string {
	m := f.Minutes30d
	if m == 0 {
		m = f.Evidence.Minutes
	}
	if m == 0 {
		return ""
	}
	return minutes(m) + " min in 30 days"
}

// evidence gives one line for each part of the evidence.
func evidence(f checks.VerifyFinding) []string {
	e := f.Evidence
	first := fmt.Sprintf("%d cases", e.Count)
	if e.Count == 1 {
		first = "1 case"
	}
	if e.Minutes != 0 {
		first += ", " + minutes(e.Minutes) + " min"
	}
	if e.Note != "" {
		first += " (" + e.Note + ")"
	}
	out := []string{first}
	for _, r := range e.Runs[:min(len(e.Runs), 8)] {
		line := "Run"
		if r.Number != 0 {
			line = fmt.Sprintf("Run #%d", r.Number)
		}
		if r.Minutes != 0 {
			line += ", " + minutes(r.Minutes) + " min"
		}
		out = append(out, line+": "+r.URL)
	}
	return out
}
