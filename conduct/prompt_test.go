package conduct

import (
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

// samplePrompt is the input of the prompt of a subagent of a run: its spec and the parent spec are files.
func samplePrompt() WorkerPromptInput {
	return WorkerPromptInput{Run: "r-4a44bd", Key: "OVERSIRE-1068", Title: "Map canvas", Parent: "OVERSIRE-1064",
		Spec: "/data/conduct-files/r-4a44bd/specs/OVERSIRE-1068.md", ParentSpec: "/data/conduct-files/r-4a44bd/specs/OVERSIRE-1064.md",
		RunBranch: "epic-4a44bd", Group: "/w/.wt/oversire-1068",
		Worktrees: []RepoDir{{Repo: "cli", Dir: "/w/.wt/oversire-1068/cli"}, {Repo: "oversire", Dir: "/w/.wt/oversire-1068/oversire"}},
		Linked:    []RepoDir{{Repo: "cloud", Dir: "../../epic-4a44bd/cloud"}, {Repo: "AGENTS.md", Dir: "../../AGENTS.md"}},
		Report:    "/data/conduct-files/r-4a44bd/reports/OVERSIRE-1068.json", Shots: "/data/conduct-files/r-4a44bd/shots/OVERSIRE-1068", Kind: "subagent"}
}

func TestWorkerPromptHasRules(t *testing.T) {
	text, err := WorkerPrompt(samplePrompt())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"You implement OVERSIRE-1068 (Map canvas). The spec is `/data/conduct-files/r-4a44bd/specs/OVERSIRE-1068.md`. The parent spec of OVERSIRE-1064 is " +
			"`/data/conduct-files/r-4a44bd/specs/OVERSIRE-1064.md`: it holds the signatures of the shared types. When the two disagree, the parent spec wins. Report the difference.",
		"Your group: `/w/.wt/oversire-1068`. Worktrees on branch `oversire-1068` from `epic-4a44bd`:\n- `cli` in `/w/.wt/oversire-1068/cli`\n- `oversire` in `/w/.wt/oversire-1068/oversire`\n",
		"Symlinks, read-only: `cloud` -> `../../epic-4a44bd/cloud`, `AGENTS.md` -> `../../AGENTS.md`. Never edit through a symlink.",
		"oversire pace gate", "PARKED OVERSIRE-1068 at <sha>", "oversire verify --", "Item: OVERSIRE-1068", "Do not push, merge or rebase.",
		"put the UI shots in `/data/conduct-files/r-4a44bd/shots/OVERSIRE-1068`",
		"Write `/data/conduct-files/r-4a44bd/reports/OVERSIRE-1068.json` as JSON", "oversire worker done --verdict done --report-file /data/conduct-files/r-4a44bd/reports/OVERSIRE-1068.json",
		"`DONE OVERSIRE-1068`", "The conductor reads the report, not prose.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the prompt has no %q:\n%s", want, text)
		}
	}
	// A worker that reads the run folder gets no spec in its prompt, and a prompt has no action that did not render.
	for _, not := range []string{"{{", "## The spec\n", "You are a session worker."} {
		if strings.Contains(text, not) {
			t.Errorf("the prompt has %q:\n%s", not, text)
		}
	}
}

// The prompt of a worker with no parent names no parent spec.
func TestWorkerPromptHasNoParent(t *testing.T) {
	in := samplePrompt()
	in.Parent, in.ParentSpec, in.Linked = "", "", nil
	text, err := WorkerPrompt(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := "The spec is `" + in.Spec + "`.\nThe tickets that block yours"; !strings.Contains(text, want) || strings.Contains(text, "parent spec") {
		t.Fatalf("the prompt names a parent spec, or not the spec:\n%s", text)
	}
	if !strings.Contains(text, "Symlinks, read-only: none.") {
		t.Fatalf("the prompt has no empty list of links:\n%s", text)
	}
}

// A worker on another machine cannot read the run folder: its prompt holds the spec and the parent spec.
func TestWorkerPromptInlineSpecs(t *testing.T) {
	in := samplePrompt()
	in.Spec, in.ParentSpec, in.SpecText, in.ParentText, in.Kind = "", "", "# OVERSIRE-1068\n\nDraw the map.", "## Overview\n\nThe canvas.", "session"
	text, err := WorkerPrompt(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"The spec and the parent spec are at the end of this text. The parent spec of OVERSIRE-1064 at the end of this text holds the signatures of the shared types.",
		"You are a session worker. The daemon sends the continue text after a park.",
		"The conductor reads the report, not prose.\n\n## The spec\n\n# OVERSIRE-1068\n\nDraw the map.\n\n## The parent spec\n\n## Overview\n\nThe canvas.\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the prompt has no %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "/specs/") {
		t.Errorf("the prompt names a file of the run folder:\n%s", text)
	}
}

func TestWorkerPromptNeedsKeyGroupReport(t *testing.T) {
	for _, tc := range []struct {
		name string
		drop func(*WorkerPromptInput)
	}{
		{"key", func(in *WorkerPromptInput) { in.Key = "" }},
		{"group", func(in *WorkerPromptInput) { in.Group = "" }},
		{"report", func(in *WorkerPromptInput) { in.Report = "" }},
	} {
		in := samplePrompt()
		tc.drop(&in)
		if _, err := WorkerPrompt(in); err == nil || err.Error() != "the prompt needs a key, a group and a report path" {
			t.Errorf("no %s: %v", tc.name, err)
		}
	}
}

func TestWorkerPromptSessionLine(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		session bool
	}{{"session", true}, {"subagent", false}} {
		in := samplePrompt()
		in.Kind = tc.kind
		text, err := WorkerPrompt(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(text, "You are a session worker."); got != tc.session {
			t.Errorf("%s: the prompt has the session line: %v", tc.kind, got)
		}
	}
}

func TestParentContextKeepsOverviewAndContext(t *testing.T) {
	const parent = "# OVERSIRE-1149\n\n## Overview\n\n**Problem.** Scripts.\n\n---\n\n## Technical plan\n\n### Context\n\nThe repro.\n\n### Changes\n\n- cli/conduct/kit.go\n\n---\n\n## Tests\n\n- Each.\n"
	// The parent spec keeps its Overview and its Context, and drops the rest.
	if got := ParentContext(parent); got != "## Overview\n\n**Problem.** Scripts.\n\n### Context\n\nThe repro." {
		t.Fatalf("%q", got)
	}
	if got := ParentContext("# A\n\n## Changes\n\n- x\n"); got != "" {
		t.Fatalf("a spec with no Overview and no Context gives %q", got)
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
