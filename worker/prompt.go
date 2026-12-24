package worker

import (
	"strings"

	"github.com/oversire/cli/ticket"
)

// PaceRule is the rule that makes a worker ask the pace at each safe point. The prompt of a worker ends with it,
// and the prompt of each step of an autopilot run too.
const PaceRule = "At each safe point (after a commit, before a test run), run `oversire pace gate`. When it says park, end your turn with the result PARKED."

// Prompt is the first prompt of a worker: the plan and the fixed worker contract. Run is the conductor run of the
// worker: it then reports with a JSON file.
type Prompt struct{ Key, Plan, Run string }

func (p Prompt) String() string {
	var b strings.Builder
	if plan := strings.TrimSpace(p.Plan); plan != "" {
		b.WriteString(plan)
		b.WriteString("\n\n---\n\n")
	}
	run, done := "", "  oversire worker done --verdict done|blocked --note \"<one short line>\"\n"
	if p.Run != "" {
		run, done = " of the run "+p.Run, "  oversire worker done --verdict done|blocked --report-file <file>\n"
	}
	b.WriteString("You are the worker for " + p.Key + run + ". An overseer reads your work and answers you.\n")
	b.WriteString("- Stay in the worktree group of this folder. Do not change files outside it.\n")
	b.WriteString("- " + ticket.ImpactedTests + "\n")
	b.WriteString("- Do not push. Do not merge. Do not open a pull request.\n")
	b.WriteString("- Do not end your turn to wait for a command. When a command moves to the background, read its output again until it ends, " +
		"and keep each wait below 10 minutes. When it makes no progress, stop it and run it again, or report blocked.\n")
	b.WriteString("- " + PaceRule + "\n")
	b.WriteString("- When the work is finished, or when you cannot go on, run:\n")
	b.WriteString(done)
	b.WriteString("- Then stop. Wait for the overseer.\n")
	return b.String()
}
