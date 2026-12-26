package conduct

import (
	"slices"
	"strings"
	"testing"
)

func TestPlaybookEachHarness(t *testing.T) {
	for _, tc := range []struct {
		harness string
		want    []string
	}{
		{"opencode", []string{"`subagent` tool", "`sessionID`", "Harness: opencode.", "Workers: subagents of this session."}},
		{"opencode2", []string{"`subagent` tool", "Harness: opencode2."}},
		{"claude", []string{"Agent tool", "`run_in_background: true`", "SendMessage", "the workers stop too."}},
		{"codex", []string{"oversire worker start", "`spawn_agent`", "\n- Codex has native subagents", "Workers: oversire worker sessions."}},
		{"pi", []string{"oversire worker start", "oversire worker wait --run RUN --timeout 8m", "Harness: pi."}},
	} {
		text, err := Playbook(PlaybookInput{Version: "v1", Steps: Steps(tc.harness)})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range slices.Concat(tc.want, []string{"Never push", "oversire conduct finish", "exit 5"}) {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the playbook has no %q:\n%s", tc.harness, want, text)
			}
		}
		if strings.Contains(text, "{{") {
			t.Errorf("%s: the playbook has an action that did not render:\n%s", tc.harness, text)
		}
	}
}

func TestPlaybookRunFlag(t *testing.T) {
	with, err := Playbook(PlaybookInput{Run: "r-4a44bd", Steps: Steps("claude")})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"conductor of run r-4a44bd.", "1. Run `oversire conduct next --json --run r-4a44bd`."} {
		if !strings.Contains(with, want) {
			t.Errorf("the playbook has no %q:\n%s", want, with)
		}
	}
	// Without a run, the commands have no --run flag. The session steps name RUN as a place holder.
	without, err := Playbook(PlaybookInput{Steps: Steps("codex")})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"conductor of this run.", "1. Run `oversire conduct next --json`."} {
		if !strings.Contains(without, want) {
			t.Errorf("the playbook has no %q:\n%s", want, without)
		}
	}
	if strings.Contains(with, "conductor of this run") || strings.Contains(without, "--run r-") {
		t.Error("a playbook has the run of the other one")
	}
}

func TestStepsUnknownHarness(t *testing.T) {
	s := Steps("")
	if s.Kind != "session" || s.Harness != "unknown" || s.Spawn != sessionSteps.Spawn || s.Stops != sessionSteps.Stops || s.Note != "" {
		t.Fatalf("%+v", s)
	}
	// An unknown harness keeps its name: the playbook names it.
	if s = Steps("bogus"); s.Kind != "session" || s.Harness != "bogus" {
		t.Fatalf("%+v", s)
	}
}

func TestHarnesses(t *testing.T) {
	if got := Harnesses(); !slices.Equal(got, []string{"claude", "codex", "opencode", "opencode2"}) {
		t.Fatalf("%q", got)
	}
}
