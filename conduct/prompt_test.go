package conduct

import (
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestPromptHasTheRulesAndTheSpec(t *testing.T) {
	const parent = "# OVERSIRE-1149\n\n## Overview\n\n**Problem.** Scripts.\n\n---\n\n## Technical plan\n\n### Context\n\nThe repro.\n\n### Changes\n\n- cli/conduct/kit.go\n\n---\n\n## Tests\n\n- Each.\n"
	p := WorkerPrompt{Run: "r-4a44bd", Key: "OVERSIRE-1072", Title: "Queue map order", Spec: "#### cli/conduct/kit.go\n- New Kit.",
		ParentKey: "OVERSIRE-1149", ParentSpec: ParentContext(parent), Group: "/w/.wt/oversire-1072", Branch: "oversire-1072", RunBranch: "epic-4a44bd",
		Files: "/data/conduct-files/r-4a44bd", Repos: []string{"cli"}, Links: []string{"AGENTS.md", "oversire"}, Kind: wire.ConductSubagent}
	text := p.String()
	// The parent spec keeps its Overview and its Context, and drops the rest.
	if p.ParentSpec != "## Overview\n\n**Problem.** Scripts.\n\n### Context\n\nThe repro." {
		t.Fatalf("%q", p.ParentSpec)
	}
	for _, want := range []string{
		"worker of the conductor run r-4a44bd (epic-4a44bd). You do one ticket: OVERSIRE-1072 Queue map order.",
		"#### cli/conduct/kit.go\n- New Kit.", "**Problem.** Scripts.", "### Context\n\nThe repro.", "The parent spec wins on a signature; report the difference.",
		"Folder: /w/.wt/oversire-1072. Branch: oversire-1072, from epic-4a44bd.", "Worktrees: cli.", "Read-only links: AGENTS.md, oversire.",
		"/data/conduct-files/r-4a44bd/shots/OVERSIRE-1072",
		"through `oversire verify --`", "Do not run the full suites.",
		"`oversire pace gate` before each test or build run, after each commit", "end your turn with `PARKED`",
		`-m "Item: OVERSIRE-1072"`, "You do not merge, you do not push, you do not rebase", "Do not change a hook setting.",
		"`oversire worker done --verdict done --report-file <that file>`", "`DONE` or `BLOCKED`",
		"/data/conduct-files/r-4a44bd/reports/OVERSIRE-1072.json",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the prompt has no %q", want)
		}
	}
	if strings.Contains(text, "## Tests") || strings.Contains(text, "### Changes") {
		t.Fatal("the parent spec keeps a section that the worker does not need")
	}
}

func TestConductorPromptNamesTheStartFlags(t *testing.T) {
	s := startOf()
	s.Agent, s.AgentAccount, s.Workers, s.Gates.Extra = "codex general", "codex:glm", wire.ConductSession, []string{"cli:go test ./..."}
	s.WorkerMachines, s.Launch = []string{"mini"}, true
	text := ConductorPrompt(s)
	for _, want := range []string{
		"conductor of a run of epic 4a44bd \"Critical path\".", "`oversire conduct start 4a44bd` with these flags: --conductor opencode --machine mbp --slots 4 --workers session",
		"--agent \"codex general\" --repos oversire,cli --worker-machines mini --gate-merge touched --finish merge --finish-check \"cli:go test ./...\".",
		"`oversire conduct playbook --run r-4a44bd` with the id that the start command gives, and follow it.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the prompt has no %q:\n%s", want, text)
		}
	}
}
