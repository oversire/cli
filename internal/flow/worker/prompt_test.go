package worker

import (
	"strings"
	"testing"

	"github.com/oversire/cli/internal/session"
)

// OVERSIRE-1147: the worker asks the pace at each safe point, and parks when the gate says so.
func TestPromptHasThePaceRule(t *testing.T) {
	p := Prompt{Key: "OVERSIRE-1", Plan: "Do it."}.String()
	if want := "- At each safe point (after a commit, before a test run), run `oversire pace gate`. " +
		"When it says park, end your turn with the result PARKED.\n- When the work is finished"; !strings.Contains(p, want) {
		t.Fatalf("prompt %q", p)
	}
	if !strings.Contains(p, "- "+session.ImpactedTests+"\n") || !strings.Contains(p, "Do not end your turn to wait for a command.") {
		t.Fatalf("prompt %q", p)
	}
}

// OVERSIRE-1156: a worker of a run reports with a JSON file, not with a note.
func TestPromptOfARunAsksForTheReportFile(t *testing.T) {
	p := Prompt{Key: "OVERSIRE-1", Run: "r-4a44bd"}.String()
	if !strings.Contains(p, "You are the worker for OVERSIRE-1 of the run r-4a44bd. An overseer reads your work and answers you.\n") ||
		!strings.Contains(p, "run:\n  oversire worker done --verdict done|blocked --report-file <file>\n") || strings.Contains(p, "--note") {
		t.Fatalf("prompt %q", p)
	}
}
