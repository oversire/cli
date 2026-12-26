package ticket

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/session"
)

func TestBodyRendersEachVerb(t *testing.T) {
	s := NewSkill()
	c := Context{Version: "v1", Machine: "mba", Cwd: "/w", Session: "s1", Harness: "claude", Items: []string{"OVERSIRE-1", "OVERSIRE-2"}}
	main, err := s.Body("", c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"oversire v1", "Session: s1", "Machine: mba", "OVERSIRE-1, OVERSIRE-2"} {
		if !strings.Contains(main, want) {
			t.Errorf("main body has no %q", want)
		}
	}
	if len(s.Verbs()) != 12 {
		t.Fatalf("verbs %v", s.Verbs())
	}
	for _, v := range s.Verbs() {
		b, err := s.Body(v, c)
		if err != nil || strings.TrimSpace(b) == "" || strings.Contains(b, "{{") {
			t.Errorf("%s: %v %q", v, err, b)
		}
	}
	pb, _ := s.Body("plan", c)
	for _, want := range []string{"## Many tickets", "all but 3", "at most 5", "model: sonnet", "spec.md"} {
		if !strings.Contains(pb, want) {
			t.Errorf("plan body has no %q", want)
		}
	}
	eb, _ := s.Body("epic", c)
	for _, want := range []string{"oversire epic create", "oversire epic add", "oversire epic show", "### Plan with a subagent", "### Set the plan to Todo"} {
		if !strings.Contains(eb, want) {
			t.Errorf("epic body has no %q", want)
		}
	}
	gb, _ := s.Body("groom", c)
	for _, want := range []string{"merge, done, obsolete, fold, relate", "## Merged from"} {
		if !strings.Contains(gb, want) {
			t.Errorf("groom body has no %q", want)
		}
	}
	sb, _ := s.Body("sweep", c)
	for _, want := range []string{"Approved, not merged", "Do not merge"} {
		if !strings.Contains(sb, want) {
			t.Errorf("sweep body has no %q", want)
		}
	}
	nb, _ := s.Body("new", c)
	if !strings.Contains(nb, "planner subagent") {
		t.Error("new has no planning steps")
	}
	if !strings.Contains(nb, "- Epic:") || !strings.Contains(nb, "oversire epic add") {
		t.Error("new has no epic step")
	}
	ab, _ := s.Body("autopilot", c)
	for _, want := range []string{"oversire autopilot on --dry-run", "oversire autopilot pause", "Answer Yes"} {
		if !strings.Contains(ab, want) {
			t.Errorf("autopilot body has no %q", want)
		}
	}
	if strings.Contains(ab, "{{") {
		t.Error("autopilot body has an unrendered template action")
	}
	if !strings.Contains(main, "oversire project north-star") {
		t.Error("main has no north star command")
	}
	// The run body starts the conductor in this session, then it follows the playbook.
	rb, _ := s.Body("run", c)
	for _, want := range []string{"oversire conduct start <scope> --dry-run", "oversire conduct playbook", "use `oversire ticket skill ship`", "oversire conduct status", "oversire conduct resume"} {
		if !strings.Contains(rb, want) {
			t.Errorf("run body has no %q", want)
		}
	}
	if !strings.Contains(main, "`run <epic ID or KEY>`") || !strings.Contains(main, "run epic 4a44bd") {
		t.Error("main does not map a run to the run verb")
	}
}

// The autopilot body shows the dry run before the turn-on (OVERSIRE-1103).
func TestAutopilotBodyRunsDryRunFirst(t *testing.T) {
	b, err := NewSkill().Body("autopilot", Context{})
	if err != nil {
		t.Fatal(err)
	}
	dry := strings.Index(b, "`oversire autopilot on --dry-run`")
	on := strings.Index(b, "Run `oversire autopilot on`")
	if dry < 0 || on < 0 {
		t.Fatalf("dry run at %d, turn-on at %d in\n%s", dry, on, b)
	}
	if dry > on {
		t.Fatalf("the dry run (%d) comes after the turn-on (%d)", dry, on)
	}
}

// In pull request mode, autopilot refuses to turn on: the body stops before the dry run (OVERSIRE-1103).
func TestAutopilotBodyStopsInPRMode(t *testing.T) {
	b, err := NewSkill().Body("autopilot", reviewCtx("pr"))
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(b, "Autopilot refuses to turn on for this project")
	if i < 0 {
		t.Fatalf("no refusal text in\n%s", b)
	}
	for _, step := range []string{"oversire autopilot on --dry-run", "Run `oversire autopilot on`", "## 4. The dry run"} {
		if j := strings.Index(b[i:], step); j >= 0 {
			t.Errorf("the PR body has %q after the refusal", step)
		}
	}
	if strings.Contains(b, "{{") {
		t.Error("the PR body has an unrendered template action")
	}
}

// The main body maps the plain words of the user to autopilot (OVERSIRE-1103).
func TestMainBodyMapsAutoMode(t *testing.T) {
	b, err := NewSkill().Body("", Context{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"auto mode, work on this project", "pause autopilot", "pause all projects", "`autopilot [PROJECT]`"} {
		if !strings.Contains(b, want) {
			t.Errorf("main body has no %q", want)
		}
	}
}

func TestAutopilotBodyPausesAll(t *testing.T) {
	b, err := NewSkill().Body("autopilot", Context{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"oversire autopilot pause --all", "oversire autopilot resume --all", "oversire autopilot off"} {
		if !strings.Contains(b, want) {
			t.Errorf("autopilot body has no %q", want)
		}
	}
}

func TestBodyNoItems(t *testing.T) {
	b, _ := NewSkill().Body("", Context{})
	if !strings.Contains(b, "Session: unknown") || !strings.Contains(b, "Tickets of this session: none") {
		t.Fatal(b)
	}
}

func TestBodyUnknownVerb(t *testing.T) {
	for _, v := range []string{"enrich", "_planning", "main", "../x"} {
		if _, err := NewSkill().Body(v, Context{}); err == nil {
			t.Errorf("%s: no error", v)
		}
	}
}

// A planned ticket goes to Todo, so that OverSire ships it with no "Plan first" question (OVERSIRE-450).
func TestPlannedTicketGoesToTodo(t *testing.T) {
	s := NewSkill()
	c := Context{Version: "v1", Machine: "mba", Cwd: "/w", Session: "s1", Harness: "claude"}
	for _, v := range []string{"new", "plan"} {
		b, err := s.Body(v, c)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"oversire item status", "todo", "Todo", "backlog"} {
			if !strings.Contains(b, want) {
				t.Errorf("%s has no %q", v, want)
			}
		}
		if strings.Contains(b, "default state of the project") {
			t.Errorf("%s still uses the default state", v)
		}
	}
	nb, _ := s.Body("new", c)
	if !strings.Contains(nb, "In Progress") {
		t.Error("new lost the In Progress rule")
	}
	pb, _ := s.Body("plan", c)
	if !strings.Contains(pb, "oversire item status <KEY> todo") {
		t.Error("plan does not move the ticket")
	}
}

// The bodies change items with oversire, so that they work on each tracker.
func TestBodiesUseOversireItem(t *testing.T) {
	s := NewSkill()
	for _, v := range append([]string{""}, s.Verbs()...) {
		b, err := s.Body(v, Context{})
		if err != nil {
			t.Fatal(err)
		}
		for _, old := range []string{"wi update", "wi list", "wi relation", "attachment upload", "state list"} {
			if strings.Contains(b, old) {
				t.Errorf("%q still has %q", v, old)
			}
		}
		if strings.Contains(b, "Big Timer has no sub-items") {
			t.Errorf("%q says that Big Timer has no sub-items", v)
		}
	}
	main, _ := s.Body("", Context{})
	if !strings.Contains(main, "oversire item") {
		t.Error("main has no oversire item")
	}
}

func TestDelegateBodyHasTheRulesAndReports(t *testing.T) {
	b, err := NewSkill().Body("delegate", Context{Session: "main-1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sonnet", "round", "3", "Exit 4", "READY", "BLOCKED", "worker wait", "--timeout 8m", "worker brief", "[you]", "[overseer]", "[daemon]", "main-1", "worker escalate", "oversire review reply"} {
		if !strings.Contains(b, want) {
			t.Errorf("delegate body has no %q", want)
		}
	}
}

func TestDoneBodyStopsTheWorker(t *testing.T) {
	b, err := NewSkill().Body("done", Context{})
	if err != nil || !strings.Contains(b, "oversire worker stop") {
		t.Fatal(err, b)
	}
	if strings.Index(b, "oversire worker stop") > strings.Index(b, "oversire ticket done") {
		t.Fatal("the stop comes after ticket done")
	}
}

func TestBodiesHaveNoPlaneCLI(t *testing.T) {
	err := fs.WalkDir(NewSkill().Files(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := fs.ReadFile(NewSkill().Files(), p)
		if strings.Contains(string(b), "plane-cli") {
			t.Errorf("%s names plane-cli", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGroomBodyUsesIntakeCommands(t *testing.T) {
	b, _ := NewSkill().Body("groom", Context{})
	for _, want := range []string{"oversire intake list", "oversire intake decline", "oversire intake duplicate", "oversire intake accept", "oversire intake edit", "--comment-file", "--status all"} {
		if !strings.Contains(b, want) {
			t.Errorf("groom body has no %q", want)
		}
	}
}

func TestPlanBodyUsesCreatedSinceAndIntake(t *testing.T) {
	b, _ := NewSkill().Body("plan", Context{})
	for _, want := range []string{"--created-since", "oversire intake list"} {
		if !strings.Contains(b, want) {
			t.Errorf("plan body has no %q", want)
		}
	}
}

// The vendor run delete is only for Plane, which the OverSire command cannot do.
func TestDoneBodyReplacesTheTranscript(t *testing.T) {
	b, _ := NewSkill().Body("done", Context{})
	last := -1
	for _, want := range []string{"oversire item attachment ls", "oversire item attachment rm", "Plane has no delete", "oversire vendor run",
		"wi attachment delete", "oversire item attach <KEY> <path>..."} {
		i := strings.Index(b, want)
		if i < 0 || i < last {
			t.Fatalf("done body has %q missing or out of order", want)
		}
		last = i
	}
}

func TestMainBodyNamesThePassThrough(t *testing.T) {
	b, _ := NewSkill().Body("", Context{})
	for _, want := range []string{"oversire vendor run", "oversire vendor ls", "oversire intake", "oversire vendor skill"} {
		if !strings.Contains(b, want) {
			t.Errorf("main body has no %q", want)
		}
	}
}

func TestMainBodyHasNoVendorSkillLoad(t *testing.T) {
	b, _ := NewSkill().Body("", Context{})
	if strings.Contains(b, "Load the skill of that vendor CLI") {
		t.Error("main body still tells the agent to load the vendor skill")
	}
}

func TestMainBodyHasArtifactRules(t *testing.T) {
	b, _ := NewSkill().Body("", Context{Harness: "codex"})
	for _, want := range []string{"oversire artifact put", "publish_with_mcp", "`then`"} {
		if !strings.Contains(b, want) {
			t.Errorf("main body has no %q", want)
		}
	}
}

func TestMainBodyHasPullStep(t *testing.T) {
	b, _ := NewSkill().Body("", Context{Harness: "codex"})
	for _, want := range []string{"oversire artifact pull", "read_with_mcp", "save each file of the page in `save_to`", "run `then`"} {
		if !strings.Contains(b, want) {
			t.Errorf("main body has no %q", want)
		}
	}
}

// TestMainBodySaysCanvasForUIPreview: the first rule of the Artifacts section sends a UI preview to a canvas, for
// each harness.
func TestMainBodySaysCanvasForUIPreview(t *testing.T) {
	s := NewSkill()
	for _, harness := range []string{"codex", "claude"} {
		b, err := s.Body("", Context{Harness: harness})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"## Artifacts\n\n- A UI preview is a canvas: use `--kind canvas`", `"is_interactive": true`} {
			if !strings.Contains(b, want) {
				t.Errorf("%s: main body has no %q", harness, want)
			}
		}
	}
}

func TestMainBodyTellsClaudeToRunPending(t *testing.T) {
	s := NewSkill()
	claude, err := s.Body("", Context{Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(claude, "At the start of this session, run `oversire artifact pending --json` one time.") {
		t.Error("the claude body does not run pending")
	}
	codex, err := s.Body("", Context{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(codex, "oversire artifact pending") {
		t.Error("the codex body runs pending")
	}
}

func TestMainBodyHasReviewLoop(t *testing.T) {
	s := NewSkill()
	claude, err := s.Body("", Context{Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"run `oversire artifact feedback wait <id>` in the background", "oversire artifact feedback show --open", "Do not resolve a comment."} {
		if !strings.Contains(claude, text) {
			t.Errorf("the claude body has no review loop: %q", text)
		}
	}
	other, err := s.Body("", Context{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(other, "feedback wait") || !strings.Contains(other, "oversire artifact feedback show --open") {
		t.Error("the codex body waits for feedback or reads no open batch")
	}
}

func TestShipBodyOrder(t *testing.T) {
	b, err := NewSkill().Body("ship", Context{Session: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, want := range []string{"oversire ticket work", "oversire ticket skill plan", "oversire ticket skill work", "oversire review ready",
		"oversire review merge", "oversire ticket skill done", "oversire ticket done"} {
		i := strings.Index(b[at:], want)
		if i < 0 {
			t.Fatalf("ship body has no %q after offset %d", want, at)
		}
		at += i + len(want)
	}
	if strings.Contains(b, "--sub-items") {
		t.Error("ship body still merges the sub-items: they merge into the parent branch")
	}
	for _, want := range []string{"--remove-group", "Never push", "Exit 4", "Do not use `oversire ticket skill delegate`", "workspace root"} {
		if !strings.Contains(b, want) {
			t.Errorf("ship body has no %q", want)
		}
	}
}

// The skill tells agents never to stop their own session, and that sub-agents have no daemon session.
func TestSkillBodiesNeverStopOwnSession(t *testing.T) {
	s := NewSkill()
	for _, v := range []string{"work", "ship", "sweep"} {
		b, err := s.Body(v, Context{Session: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"Never run `oversire ticket stop` on your own session.",
			"In-process sub-agents have no daemon session.",
		} {
			if !strings.Contains(b, want) {
				t.Errorf("%s body has no %q", v, want)
			}
		}
	}
	ship, _ := s.Body("ship", Context{Session: "s1"})
	if !strings.Contains(ship, "do not stop it: run `oversire review ready` and hand off") {
		t.Error("ship body has no hand-off rule")
	}
	sweep, _ := s.Body("sweep", Context{Session: "s1"})
	if !strings.Contains(sweep, "`self: true`") {
		t.Error("sweep body has no self rule")
	}
}

// OVERSIRE-789: land became ship, with no alias.
func TestLandIsNotAVerb(t *testing.T) {
	s := NewSkill()
	if _, err := s.Body("land", Context{}); err == nil {
		t.Fatal("land is still a verb")
	}
	if !slices.Contains(s.Verbs(), "ship") {
		t.Fatal(s.Verbs())
	}
}

func TestShipBodyStops(t *testing.T) {
	b, _ := NewSkill().Body("ship", Context{})
	if !strings.Contains(b, "## Stops") {
		t.Fatal("no Stops heading")
	}
	for _, want := range []string{"S1.", "S2.", "S3.", "S4.", "S5.", "S6.", "open design", "conflict"} {
		if !strings.Contains(b, want) {
			t.Errorf("ship body has no %q", want)
		}
	}
}

func TestMainBodyListsShip(t *testing.T) {
	b, _ := NewSkill().Body("", Context{})
	for _, want := range []string{"`ship <KEY> [--slots N]`", "`work <KEY> [--slots N]`", "ship OVERSIRE-12", "Only `ship` merges"} {
		if !strings.Contains(b, want) {
			t.Errorf("main body has no %q", want)
		}
	}
}

func reviewCtx(mode string) Context {
	c := Context{Version: "v1", Machine: "mba", Cwd: "/w", Session: "s1", Harness: "claude"}
	switch mode {
	case "pr":
		c.Review = SkillReview{Mode: "pr", Base: "main", Merge: "squash", ShipMerges: true, Cleanup: true,
			Line: "- Review: pull request. Base: main. Merge: squash. Ship merges: yes."}
	case "local":
		c.Review = SkillReview{Mode: "local", Line: "- Review: in OverSire. Ship merges locally. No push."}
	case "unknown":
		c.Review = SkillReview{Mode: "unknown", Line: UnknownReviewLine}
	}
	return c
}

func TestSkillThisSessionReviewLine(t *testing.T) {
	for _, mode := range []string{"pr", "local", "unknown"} {
		c := reviewCtx(mode)
		b, err := NewSkill().Body("", c)
		if err != nil {
			t.Fatal(err)
		}
		want := "- Machine: mba. Folder: /w.\n" + c.Review.Line + "\n- Tickets of this session: none."
		if !strings.Contains(b, want) {
			t.Errorf("%s: no %q in\n%s", mode, want, b)
		}
	}
	b, _ := NewSkill().Body("", reviewCtx("pr"))
	if !strings.Contains(b, "Only `oversire review ready` pushes, and only in pull request mode. Do not run `git push`, `gh pr create` or `gh pr merge`.") {
		t.Error("the PR rule is missing")
	}
	// No line: the block is as before.
	b, _ = NewSkill().Body("", reviewCtx(""))
	if !strings.Contains(b, "- Machine: mba. Folder: /w.\n- Tickets of this session: none.") {
		t.Error(b)
	}
}

func TestSkillShipPRVariant(t *testing.T) {
	s := NewSkill()
	b, err := s.Body("ship", reviewCtx("pr"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"a merged pull request and Done",
		"Do not push by hand. Only `oversire review ready` pushes.",
		"into main",
		"oversire review merge <KEY> --remove-group`. It waits for CI",
		"Exit 5: CI failed. Run `oversire ci why <run>`",
		"at most three times, then stop S7",
		"Exit 6: CI did not finish.",
		"then stop S8",
		"Exit 4: stop S9",
		"OverSire sets Done after the PR merge.",
		"URL of each PR",
		"- S7.", "- S8.", "- S9.",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("no %q in\n%s", want, b)
		}
	}
	for _, old := range []string{"Never push.", "OverSire does not set Done", "Not pushed"} {
		if strings.Contains(b, old) {
			t.Errorf("the PR variant has %q", old)
		}
	}

	// Ship does not merge: --ci-only, and a person merges.
	c := reviewCtx("pr")
	c.Review.ShipMerges, c.Review.Cleanup = false, false
	b, _ = s.Body("ship", c)
	if !strings.Contains(b, "review merge <KEY> --ci-only") || strings.Contains(b, "--remove-group`. It waits") ||
		!strings.Contains(b, "A person merges the PR on GitHub.") || !strings.Contains(b, "a person merges each PR on GitHub") {
		t.Error(b)
	}
	// Cleanup off: no --remove-group.
	c = reviewCtx("pr")
	c.Review.Cleanup = false
	b, _ = s.Body("ship", c)
	if !strings.Contains(b, "Run `oversire review merge <KEY>`. It waits") {
		t.Error(b)
	}

	for _, v := range []string{"work", "delegate", "done"} {
		b, err := s.Body(v, reviewCtx("pr"))
		if err != nil || strings.Contains(b, "{{") {
			t.Fatal(v, err, b)
		}
		want := map[string]string{
			"work":     "It pushes the branch and opens a ready PR into main.",
			"delegate": "A person merges the PR on GitHub, or `ship` merges it.",
			"done":     "OverSire sets Done when the PR merges.",
		}[v]
		if !strings.Contains(b, want) {
			t.Errorf("%s has no %q", v, want)
		}
	}
}

// The local and the unknown modes keep the text from before OVERSIRE-615.
func TestSkillLocalUnchanged(t *testing.T) {
	s := NewSkill()
	old := map[string][]string{
		"": {"- Only `ship` merges, and only with `oversire review merge`. The other commands do not merge. No command pushes.\n"},
		"ship": {
			"Goal: one run takes a ticket from its text to a local merge and Done.",
			"- Never push. Do not run `git push`, `git merge` into a base, `gh pr merge` or `git rebase` on a base. The only merge is `oversire review merge`.\n",
			"## 4. Hand off\n\n- Run `oversire review ready --key <KEY> --kind code --note \"<what changed>\"`. It names the root for the daemon and shows the review in OverSire.\n",
			"- Go to the workspace root. Run `oversire review merge <KEY> --remove-group`.\n- Read the exit code:\n  - Exit 0: the merge is done. Go on.\n  - Exit 4: stop S3.\n",
			"- OverSire does not set Done after `oversire review merge`. This step sets it.",
			"- Give the URL, the merged head of each repo, and the \"Not pushed\" lines.\n",
			"- S6. An `oversire item` command exits with 3 (the daemon does not answer or is not ready). Show the error text.\n",
		},
		"work":     {"Else hand off as the rules of the repository tell.\n"},
		"delegate": {"- Tell the user the result in a few lines. Do not merge. The user merges. Then `oversire ticket skill done` stops the worker"},
		"done":     {"- Set the ticket to Done with `oversire item done <KEY>`."},
	}
	for _, mode := range []string{"", "local", "unknown"} {
		for verb, wants := range old {
			b, err := s.Body(verb, reviewCtx(mode))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range wants {
				if !strings.Contains(b, want) {
					t.Errorf("%s %q: no %q", mode, verb, want)
				}
			}
			for _, pr := range []string{"pull request mode", "--ci-only", "- S7.", "gh pr create", "In pull request mode"} {
				if strings.Contains(b, pr) {
					t.Errorf("%s %q has %q", mode, verb, pr)
				}
			}
		}
		// The ship body ends as before: with the S6 line and one newline.
		b, _ := s.Body("ship", reviewCtx(mode))
		if !strings.HasSuffix(b, "Show the error text.\n") {
			t.Errorf("%s: the ship body ends with %q", mode, b[len(b)-40:])
		}
	}
}

func TestWorkBodyRunsSubagentsInParallel(t *testing.T) {
	b, err := NewSkill().Body("work", Context{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"If the ticket has no sub-items, start one subagent in the parent group with the full spec.",
		"Run at most N subagents at one time. N is the `--slots N` of the arguments of the skill, else 3. N is 1 to 4.",
		`"one at a time"`,
		"oversire item context <SUB>",
		"`blockers`",
		"share no file",
		"in the background",
		"the names that they add",
		"on the branch `<key>` from the base",
		"cut the branch `<sub>` from the parent branch, not from the base",
		"Run only the smallest test set that proves the sub-item",
		"oversire verify -- CMD",
		"merge --no-ff <sub>",
		"git merge --abort",
		"worktree remove <root>/.wt/<sub>/<repo>",
		"A blocker is Done only after its merge into the parent branch.",
		session.ImpactedTests,
		"with no `--full`",
		"PromptFiles.swift",
		"Tests use fakes for the services of this machine",
		"port 7690",
		"Run its tests yourself only when the report shows no pass",
		"make the shared generated files one time",
		"makes one commit for each step",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("work body has no %q", want)
		}
	}
	for _, old := range []string{"Start one subagent at a time", "Two subagents in the same worktree make conflicts",
		"git commit -m <message> -- <paths>", "Run at most 3 subagents at one time."} {
		if strings.Contains(b, old) {
			t.Errorf("work body still has %q", old)
		}
	}
}

func TestShipBodyRunsSlotsSubagents(t *testing.T) {
	for _, mode := range []string{"local", "pr"} {
		b, err := NewSkill().Body("ship", reviewCtx(mode))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"At most N subagents at one time on sub-items that are not blocked and share no file. N is the `--slots N` of the arguments, else 3 (1 to 4)",
			"One group `.wt/<sub>/` for each sub-item, on the branch `<sub>` from the parent branch.",
			"only the smallest test set",
			"only the impacted tests",
			"merge each sub-item branch into the parent branch `<key>`, in the parent group",
			"oversire item relate <SUB> --blocked-by <OTHER>` for their relations",
		} {
			if !strings.Contains(b, want) {
				t.Errorf("ship body (%s) has no %q", mode, want)
			}
		}
		if strings.Contains(b, "one subagent at a time") {
			t.Errorf("ship body (%s) still has %q", mode, "one subagent at a time")
		}
	}
}

func TestPlanningNamesFilesAndRelations(t *testing.T) {
	for _, verb := range []string{"new", "plan", "epic"} {
		b, err := NewSkill().Body(verb, Context{})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"names each file that it changes",
			"Propose blocked-by relations among the sub-items",
			"Main makes them one time at the end",
			"Propose sub-items only for a reason of \"When to split\"",
		}
		if verb != "epic" {
			want = append(want, "oversire item relate <SUB> --blocked-by <OTHER>")
		}
		for _, w := range want {
			if !strings.Contains(b, w) {
				t.Errorf("%s body has no %q", verb, w)
			}
		}
	}
}
