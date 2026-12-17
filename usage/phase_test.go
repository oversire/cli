package usage

import (
	"testing"

	"github.com/oversire/cli/wire"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		in   PhaseInput
		want wire.UsagePhase
	}{
		{"plan agent", PhaseInput{Subagent: true, AgentType: "Plan"}, wire.UsagePlan},
		{"spec check", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Check the spec of OVERSIRE-12 against the code"}, wire.UsageSpecCheck},
		{"implement", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Implement OVERSIRE-859 hook approver"}, wire.UsageWork},
		{"review task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Review the diff of OVERSIRE-859"}, wire.UsageReview},
		{"review type", PhaseInput{Subagent: true, AgentType: "code-reviewer", Task: "Look at it"}, wire.UsageReview},
		{"plan task role plan", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Plan CAR-18 app shell", Role: "plan"}, wire.UsagePlan},
		{"plan task role work", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Plan the fix of X-1", Role: "work"}, wire.UsagePlan},
		{"planning task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Planning X-6 rollout"}, wire.UsagePlan},
		{"plans task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Plans for X-7"}, wire.UsagePlan},
		{"design task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Design the API of X-2"}, wire.UsagePlan},
		{"specs task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Specs for X-8"}, wire.UsagePlan},
		{"research task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Research X-3 options"}, wire.UsagePlan},
		{"settle task", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Settle questions X-1..6"}, wire.UsagePlan},
		{"spec check", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Spec check of X-4"}, wire.UsageSpecCheck},
		{"review plan", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Review the plan of X-5"}, wire.UsageReview},
		{"explore research", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Research the callers", Role: "work"}, wire.UsageOther},
		{"explore research plan", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Research the callers", Role: "plan"}, wire.UsagePlan},
		{"planner not plan word", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "Planner fix X-9"}, wire.UsageWork},
		{"explore in plan", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Find the callers", Role: "plan"}, wire.UsagePlan},
		{"explore in work", PhaseInput{Subagent: true, AgentType: "Explore", Task: "Find the callers", Role: "work"}, wire.UsageOther},
		{"task key only", PhaseInput{Subagent: true, AgentType: "general-purpose", Task: "OVERSIRE-7 notes"}, wire.UsageWork},
		{"main plan", PhaseInput{Role: "plan"}, wire.UsagePlan},
		{"main new", PhaseInput{Role: "new"}, wire.UsagePlan},
		{"main review", PhaseInput{Role: "review"}, wire.UsageReview},
		{"main delegates", PhaseInput{Delegates: true}, wire.UsageOrchestration},
		{"main work", PhaseInput{Role: "work"}, wire.UsageWork},
		{"main started item", PhaseInput{ItemState: "started"}, wire.UsageWork},
		{"main none", PhaseInput{}, wire.UsageOther},
	}
	for _, c := range cases {
		if got := Classify(c.in); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
