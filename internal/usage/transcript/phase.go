package transcript

import (
	"regexp"
	"slices"

	"github.com/oversire/cli/internal/usage"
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
	phase usage.UsagePhase
}

var (
	itemKey    = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-\d+\b`)
	specCheckA = regexp.MustCompile(`(?i)\b(check|verify|review|compare)\b.*\bspecs?\b`)
	specCheckB = regexp.MustCompile(`(?i)\bspecs?\b.*\b(against|check)\b`)
	reviewType = regexp.MustCompile(`(?i)review`)
	reviewTask = regexp.MustCompile(`(?i)\breview\b`)
	planTask   = regexp.MustCompile(`(?i)^\s*(plan(s|ning)?|design|specs?|research|settle)\b`)
	workTask   = regexp.MustCompile(`(?i)\b(implement|work on|fix|build|add|make|change|refactor)\b`)
)

func planRoles() []string { return []string{"plan", "new", "refine", "enhance"} }

func workRoles() []string { return []string{"work", "fix"} }

// phaseRules gives the rules in their order.
func phaseRules() []phaseRule {
	return []phaseRule{
		{"plan agent", func(in PhaseInput) bool { return in.Subagent && in.AgentType == "Plan" }, usage.UsagePlan},
		{"spec check", func(in PhaseInput) bool {
			return in.Subagent && (specCheckA.MatchString(in.Task) || specCheckB.MatchString(in.Task))
		}, usage.UsageSpecCheck},
		{"review", func(in PhaseInput) bool {
			return in.Subagent && (reviewType.MatchString(in.AgentType) || reviewTask.MatchString(in.Task))
		}, usage.UsageReview},
		{"plan task", func(in PhaseInput) bool {
			return in.Subagent && in.AgentType != "Explore" && planTask.MatchString(in.Task)
		}, usage.UsagePlan},
		{"explore in plan", func(in PhaseInput) bool {
			return in.Subagent && in.AgentType == "Explore" && slices.Contains(planRoles(), in.Role)
		}, usage.UsagePlan},
		{"work task", func(in PhaseInput) bool {
			return in.Subagent && (workTask.MatchString(in.Task) || len(itemKey.FindAllString(in.Task, 1)) > 0)
		}, usage.UsageWork},
		{"other subagent", func(in PhaseInput) bool { return in.Subagent }, usage.UsageOther},
		{"plan session", func(in PhaseInput) bool { return slices.Contains(planRoles(), in.Role) }, usage.UsagePlan},
		{"review session", func(in PhaseInput) bool { return in.Role == "review" }, usage.UsageReview},
		{"orchestration", func(in PhaseInput) bool { return in.Delegates }, usage.UsageOrchestration},
		{"work session", func(in PhaseInput) bool {
			return slices.Contains(workRoles(), in.Role) || in.ItemState == "started"
		}, usage.UsageWork},
		{"other", func(PhaseInput) bool { return true }, usage.UsageOther},
	}
}

// PhaseRulesVersion grows when the rules change, so that home gives the stored rows the new phase one time.
const PhaseRulesVersion = 2

// SubagentPhase gives the phase of a subagent from its type, task and session role.
func SubagentPhase(agentType, task, role string) usage.UsagePhase {
	return Classify(PhaseInput{Subagent: true, AgentType: agentType, Task: task, Role: role})
}

// Classify gives the phase of the first rule that matches.
func Classify(in PhaseInput) usage.UsagePhase {
	for _, r := range phaseRules() {
		if r.match(in) {
			return r.phase
		}
	}
	return usage.UsageOther
}
