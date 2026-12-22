package worker

import (
	"strings"
	"testing"
)

// OVERSIRE-1147: the worker asks the pace at each safe point, and parks when the gate says so.
func TestPromptHasThePaceRule(t *testing.T) {
	p := Prompt{Key: "OVERSIRE-1", Plan: "Do it."}.String()
	if want := "- At each safe point (after a commit, before a test run), run `oversire pace gate`. " +
		"When it says park, end your turn with the result PARKED.\n- When the work is finished"; !strings.Contains(p, want) {
		t.Fatalf("prompt %q", p)
	}
}
