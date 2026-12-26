package transcript

import (
	"testing"

	"github.com/oversire/cli/internal/usage"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		in   PhaseInput
		want usage.UsagePhase
	}{
		{"plan agent", PhaseInput{Subagent: true, AgentType: "Plan"}, usage.UsagePlan},
		{"spec check", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Check the spec of OVERSIRE-12 against the code"}, usage.UsageSpecCheck},
		{"implement", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Implement OVERSIRE-859 hook approver"}, usage.UsageWork},
		{"review task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Review the diff of OVERSIRE-859"}, usage.UsageReview},
		{"review type", PhaseInput{Subagent: true, AgentType: "code-reviewer", Task: "Look at it"}, usage.UsageReview},
		{"plan task role plan", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Plan CAR-18 app shell", Role: "plan"}, usage.UsagePlan},
		{"plan task role work", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Plan the fix of X-1", Role: "work"}, usage.UsagePlan},
		{"planning task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Planning X-6 rollout"}, usage.UsagePlan},
		{"plans task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Plans for X-7"}, usage.UsagePlan},
		{"design task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Design the API of X-2"}, usage.UsagePlan},
		{"specs task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Specs for X-8"}, usage.UsagePlan},
		{"research task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Research X-3 options"}, usage.UsagePlan},
		{"settle task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Settle questions X-1..6"}, usage.UsagePlan},
		{"spec check", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Spec check of X-4"}, usage.UsageSpecCheck},
		{"review plan", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Review the plan of X-5"}, usage.UsageReview},
		{"explore research", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Research the callers", Role: "work"}, usage.UsageOther},
		{"explore research plan", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Research the callers", Role: "plan"}, usage.UsagePlan},
		{"planner not plan word", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Planner fix X-9"}, usage.UsageWork},
		{"explore in plan", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Find the callers", Role: "plan"}, usage.UsagePlan},
		{"explore in work", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Find the callers", Role: "work"}, usage.UsageOther},
		{"task key only", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "OVERSIRE-7 notes"}, usage.UsageWork},
		{"main plan", PhaseInput{Role: "plan"}, usage.UsagePlan},
		{"main new", PhaseInput{Role: "new"}, usage.UsagePlan},
		{"main review", PhaseInput{Role: "review"}, usage.UsageReview},
		{"main delegates", PhaseInput{Delegates: true}, usage.UsageOrchestration},
		{"main work", PhaseInput{Role: "work"}, usage.UsageWork},
		{"main started item", PhaseInput{ItemState: "started"}, usage.UsageWork},
		{"main none", PhaseInput{}, usage.UsageOther},
	}
	for _, c := range cases {
		if got := Classify(c.in); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
