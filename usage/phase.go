package usage

import (
	"regexp"
	"slices"

	"github.com/oversire/cli/wire"
)

// PhaseInput holds what Classify needs. Delegates tells that the main session has subagents
// with the phase plan, spec check, work or review.
type PhaseInput struct {
	Subagent              bool
	AgentType, Task, Role string
	ItemState             string
	Delegates             bool
}

type phaseRule struct {
	name  string
	match func(PhaseInput) bool
	phase wire.UsagePhase
}

var (
	itemKey    = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-\d+\b`)
	specCheckA = regexp.MustCompile(`(?i)\b(check|verify|review|compare)\b.*\bspecs?\b`)
	specCheckB = regexp.MustCompile(`(?i)\bspecs?\b.*\b(against|check)\b`)
	reviewType = regexp.MustCompile(`(?i)review`)
	reviewTask = regexp.MustCompile(`(?i)\breview\b`)
	planTask   = regexp.MustCompile(`(?i)^\s*(plan(s|ning)?|design|specs?|research|settle)\b`)
	workTask   = regexp.MustCompile(`(?i)\b(implement|work on|fix|build|add|make|change|refactor)\b`)
	planRoles  = []string{"plan", "new", "refine", "enhance"}
	workRoles  = []string{"work", "fix"}
)

var phaseRules = []phaseRule{
	{"plan agent", func(in PhaseInput) bool { return in.Subagent && in.AgentType == "Plan" }, wire.UsagePlan},
	{"spec check", func(in PhaseInput) bool {
		return in.Subagent && (specCheckA.MatchString(in.Task) || specCheckB.MatchString(in.Task))
	}, wire.UsageSpecCheck},
	{"review", func(in PhaseInput) bool {
		return in.Subagent && (reviewType.MatchString(in.AgentType) || reviewTask.MatchString(in.Task))
	}, wire.UsageReview},
	{"plan task", func(in PhaseInput) bool {
		return in.Subagent && in.AgentType != "Explore" && planTask.MatchString(in.Task)
	}, wire.UsagePlan},
	{"explore in plan", func(in PhaseInput) bool {
		return in.Subagent && in.AgentType == "Explore" && slices.Contains(planRoles, in.Role)
	}, wire.UsagePlan},
	{"work task", func(in PhaseInput) bool {
		return in.Subagent && (workTask.MatchString(in.Task) || len(itemKey.FindAllString(in.Task, 1)) > 0)
	}, wire.UsageWork},
	{"other subagent", func(in PhaseInput) bool { return in.Subagent }, wire.UsageOther},
	{"plan session", func(in PhaseInput) bool { return slices.Contains(planRoles, in.Role) }, wire.UsagePlan},
	{"review session", func(in PhaseInput) bool { return in.Role == "review" }, wire.UsageReview},
	{"orchestration", func(in PhaseInput) bool { return in.Delegates }, wire.UsageOrchestration},
	{"work session", func(in PhaseInput) bool {
		return slices.Contains(workRoles, in.Role) || in.ItemState == "started"
	}, wire.UsageWork},
	{"other", func(PhaseInput) bool { return true }, wire.UsageOther},
}

// PhaseRulesVersion grows when the rules change, so that home gives the stored rows the new phase one time.
const PhaseRulesVersion = 2

// SubagentPhase gives the phase of a subagent from its type, task and session role.
func SubagentPhase(agentType, task, role string) wire.UsagePhase {
	return Classify(PhaseInput{Subagent: true, AgentType: agentType, Task: task, Role: role})
}

// Classify gives the phase of the first rule that matches.
func Classify(in PhaseInput) wire.UsagePhase {
	for _, r := range phaseRules {
		if r.match(in) {
			return r.phase
		}
	}
	return wire.UsageOther
}
