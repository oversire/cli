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
