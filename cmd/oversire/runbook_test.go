package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/cleanup"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/launch"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

func init() {
	coverRoute("POST /v1/runbook-runs", "runbook start")
	coverRoutes("runbook runs", "GET /v1/runbook-runs", "GET /v1/runbook-runs/{id}")
	coverRoute("POST /v1/runbook-runs/{id}/approve", "runbook approve")
	coverRoute("POST /v1/runbook-runs/{id}/pause", "runbook pause")
	coverRoute("POST /v1/runbook-runs/{id}/resume", "runbook resume")
	coverRoute("POST /v1/runbook-runs/{id}/stop", "runbook stop")
	coverRoute("POST /v1/runbook-runs/{id}/steps/{step}/retry", "runbook retry")
	coverRoute("POST /v1/runbook-runs/{id}/steps/{step}/skip", "runbook skip")
	coverRoute("PATCH /v1/runbook-runs/{id}/steps/{step}", "runbook step")

}

func writeTemp(t *testing.T, name, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// With no app, the daemon keeps the runbooks of the home.
func TestRunbookOfTheDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	book, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: noRows{}, Log: c.log})
	if err != nil {
		t.Fatal(err)
	}
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	acts.Add(runbook.NewDefinitions(runbook.DefOptions{Settings: book, Tracked: func() []settings.Project { return nil },
		Agents: func() []string { return []string{"claude"} }, Machine: "mbp", Rows: noRows{}}).Actions()...)
	app := appDaemon(t, c, acts.Routes()...)
	file := writeTemp(t, "r.json", `{"name":"Mine","steps":[{"name":"Do","agent":"claude","prompt":"Do {key}. {done}"}]}`)
	for _, args := range [][]string{{"runbook", "create", "--file", file}, {"runbook", "ls"}} {
		if err := c.dispatch(context.Background(), args); err != nil {
			t.Fatal(err)
		}
	}
	if got := out.String(); !strings.HasPrefix(got, "Mine is saved (id mine).\n") || !strings.Contains(got, "mine  ") || app.count() != 0 {
		t.Fatal(got, app.count())
	}
}

func TestRunbookLs(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Ship, Plan", `[
		{"id":"ship","name":"Ship","steps":["Plan","Build","Review"],"defaultOf":["OVERSIRE","TREBI"]},
		{"id":"plan","name":"Plan","steps":["Plan"],"defaultOf":[]}]`)
	if err := c.dispatch(context.Background(), []string{"runbook", "ls"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "runbook.list" {
		t.Fatal(app.last(t).Action)
	}
	want := "Ship, Plan ID NAME STEPS DEFAULT OF ship Ship Plan > Build > Review OVERSIRE TREBI plan Plan Plan -"
	if got := strings.Join(strings.Fields(out.String()), " "); got != want {
		t.Fatalf("got\n%s", out)
	}

	out.Reset()
	answerWith(app, wire.AppCallOK, "Ship: Plan", `{"id":"ship","name":"Ship","agents":["claude","codex"],"steps":[
		{"id":"plan","name":"Plan","agent":"claude","prompt":"Plan {key}. {done}"},
		{"id":"review","name":"Review","agent":"codex","prompt":"Review. {done}","pauseBefore":true,"review":{"fix":"plan","rounds":2}}]}`)
	if err := c.dispatch(context.Background(), []string{"runbook", "show", "ship"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "runbook.get" || app.args(t)["id"] != "ship" {
		t.Fatalf("%v", app.last(t))
	}
	if !strings.Contains(out.String(), "Agents: claude, codex") || !strings.Contains(out.String(), "fix plan, 2 rounds") {
		t.Fatal(out.String())
	}
}

func TestRunbookCheck(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Step Build has no {done}.", `{"valid":false,"problems":[{"step":"build","text":"no {done}"}]}`)
	err := c.dispatch(context.Background(), []string{"runbook", "check", "--file", writeTemp(t, "r.json", `{"name":"X","steps":[]}`)})
	if exitCode(err) != 1 {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	if app.last(t).Action != "runbook.validate" || app.args(t)["runbook"] == nil || app.args(t)["id"] != nil {
		t.Fatalf("%s", app.last(t).Args)
	}
	if !strings.Contains(out.String(), "no {done}") {
		t.Fatal(out.String())
	}
	answerWith(app, wire.AppCallOK, "Valid.", `{"valid":true,"problems":[]}`)
	if err := c.dispatch(context.Background(), []string{"runbook", "check", "ship"}); err != nil {
		t.Fatal(err)
	}
	if app.args(t)["id"] != "ship" {
		t.Fatalf("%s", app.last(t).Args)
	}
	// An id and a file together are a usage error.
	n := app.count()
	err = c.dispatch(context.Background(), []string{"runbook", "check", "ship", "--file", "x.json"})
	if exitCode(err) != 2 || app.count() != n {
		t.Fatalf("exit %d", exitCode(err))
	}
}

func TestRunbookCreateFromFile(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Mine is saved (id mine).", `{"id":"mine","name":"Mine"}`)
	file := writeTemp(t, "r.json", `{"name":"Mine","steps":[{"name":"Do","agent":"claude","prompt":"Do {key}. {done}"}]}`)
	if err := c.dispatch(context.Background(), []string{"runbook", "create", "--file", file}); err != nil {
		t.Fatal(err)
	}
	call := app.last(t)
	rb, _ := app.args(t)["runbook"].(map[string]any)
	if call.Action != "runbook.create" || rb["name"] != "Mine" || len(rb["steps"].([]any)) != 1 {
		t.Fatalf("%s %s", call.Action, call.Args)
	}
	if !strings.HasPrefix(out.String(), "Mine is saved") {
		t.Fatal(out.String())
	}

	// stdin, and a bad file
	c2, _, _ := testCLI(t, `{"name":"Two","steps":[]}`)
	app2 := appDaemon(t, c2)
	if err := c2.dispatch(context.Background(), []string{"runbook", "create", "--file", "-"}); err != nil {
		t.Fatal(err)
	}
	if rb, _ := app2.args(t)["runbook"].(map[string]any); rb["name"] != "Two" {
		t.Fatalf("%s", app2.last(t).Args)
	}
	n := app.count()
	for _, bad := range []string{`[1]`, `{"name":`} {
		err := c.dispatch(context.Background(), []string{"runbook", "create", "--file", writeTemp(t, "b.json", bad)})
		if exitCode(err) != 2 {
			t.Fatalf("%s: exit %d", bad, exitCode(err))
		}
	}
	if app.count() != n {
		t.Fatal("a bad file made an app call")
	}
}

func TestRunbookUpdateDefaultUndoRm(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	ctx := context.Background()
	patch := writeTemp(t, "p.json", `[{"op":"rename","name":"New"}]`)
	if err := c.dispatch(ctx, []string{"runbook", "update", "ship", "--patch-file", patch}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "runbook.update" || app.args(t)["id"] != "ship" || len(app.args(t)["patch"].([]any)) != 1 || app.args(t)["runbook"] != nil {
		t.Fatalf("%s", app.last(t).Args)
	}
	if err := c.dispatch(ctx, []string{"runbook", "update", "ship", "--file", writeTemp(t, "f.json", `{"name":"N","steps":[]}`)}); err != nil {
		t.Fatal(err)
	}
	if app.args(t)["runbook"] == nil || app.args(t)["patch"] != nil {
		t.Fatalf("%s", app.last(t).Args)
	}
	if err := c.dispatch(ctx, []string{"runbook", "update", "ship"}); exitCode(err) != 2 {
		t.Fatalf("exit %d", exitCode(err))
	}
	if err := c.dispatch(ctx, []string{"runbook", "default", "oversire", "ship"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "runbook.setDefault" || app.args(t)["project"] != "OVERSIRE" || app.args(t)["id"] != "ship" {
		t.Fatalf("%s", app.last(t).Args)
	}
	if err := c.dispatch(ctx, []string{"runbook", "undo"}); err != nil || app.last(t).Action != "runbook.undo" {
		t.Fatal(err)
	}
	if err := c.dispatch(ctx, []string{"runbook", "rm", "old"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "runbook.delete" || app.args(t)["id"] != "old" {
		t.Fatalf("%s", app.last(t).Args)
	}
}

// With no app, the daemon reads and stops a run of the group, and takes a start.
func TestRunbookRunsOfTheDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	set, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: noRows{}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := mirror.Open(filepath.Join(t.TempDir(), "mirror.db"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	machines := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), &memSecrets{m: map[string]string{}}, peer.New(http.DefaultClient), nil)
	book := docs.New(docs.Config{Store: m})
	board := work.NewBoard(work.Options{Docs: book, Log: c.log})
	starter := runbook.NewStarter(runbook.StartOptions{Desk: launch.NewDesk(launch.Options{Board: board, Settings: set, Group: machines}), Board: board})
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	acts.Add(runbook.NewRuns(machines, starter, nil).Actions()...)
	acts.Add(webserver.NewCleanupActions(cleanup.NewCleaner(cleanup.Options{Board: board, Docs: book, Log: c.log})).Actions()...)
	findings, err := finding.OpenStore(filepath.Join(t.TempDir(), "findings.db"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { findings.Close() })
	fixer := finding.NewFixer(finding.FixOptions{Findings: finding.NewRunner(findings, nil, nil, nil, nil, nil)})
	acts.Add(webserver.NewFindingRoutes(findings, nil, fixer).Actions()...)

	events := session.NewBook("mbp", "", vendors.NewHints(10), nil)
	engine := runbook.NewEngine(runbook.NewStore(t.TempDir()), &bookLauncher{book: events}, onePicker{}, events, "mbp", func(context.Context, wire.RunbookRun) {}, nil)
	engine.Log = c.log
	app := appDaemon(t, c, append(acts.Routes(), runbook.NewRoutes(engine, func() string { return "" }).Routes()...)...)
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := machines.EnsureCreated(wire.GroupMember{Machine: "mbp", Host: "mbp", Port: cfg.Serve.Port, Roles: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Start(t.Context(), wire.RunbookStart{Item: wire.ItemRef{Key: "OVERSIRE-12"}, Repo: t.TempDir(),
		Runbook: wire.Runbook{ID: "one", Name: "One", Steps: []wire.RunbookStep{{ID: "do", Name: "Do", Agent: "claude", Prompt: "Do {done}"}}},
		Agents:  map[string]wire.AgentLaunch{"claude": {CLI: "claude"}}}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		args, want string // want: a part of the output, or of the error
	}{
		{"runbook start OVERSIRE-13", "OverSire has no loaded item OVERSIRE-13."},
		{"runbook start OVERSIRE-13 --harness claude --session s1", "An agent cannot run runbook.start."},
		{"runbook status OVERSIRE-12", "One on OVERSIRE-12: Do (step 1 of 1), "},
		{"runbook stop OVERSIRE-12 --harness claude --session s1", "An agent cannot run runbook.stop."},
		{"runbook stop OVERSIRE-12", "stopped."},
		// The cleanup and the fix of a finding are actions of the daemon too (OVERSIRE-1272).
		{"worktree rm OVERSIRE-13", "OverSire has no loaded item OVERSIRE-13."},
		{"worktree rm OVERSIRE-13 --dry-run", "OverSire has no loaded item OVERSIRE-13."},
		{"worktree rm OVERSIRE-13 --harness claude --session s1", "An agent cannot run worktree.remove."},
		{"verify findings fix vf_none --mode item", "No finding has this id."},
		{"verify findings fix vf_none --harness claude --session s1", "An agent cannot run finding.fix."},
	} {
		out.Reset()
		got := ""
		if err := c.dispatch(context.Background(), strings.Fields(tc.args)); err != nil {
			got = err.Error()
		}
		if got += out.String(); !strings.Contains(got, tc.want) || app.count() != 0 {
			t.Errorf("%s: %d app calls\n%s", tc.args, app.count(), got)
		}
	}
}

func TestRunbookStartStatus(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	ctx := context.Background()
	answerWith(app, wire.AppCallOK, "Ship on OVERSIRE-12: Plan (step 1 of 2), running.", `{"id":"rb_1","key":"OVERSIRE-12","runbook":"Ship","state":"running","current":"plan","steps":[
		{"id":"plan","name":"Plan","agent":"claude","state":"working"},
		{"id":"build","name":"Build","agent":"codex","state":"waits"}]}`)
	if err := c.dispatch(ctx, []string{"runbook", "start", "oversire-12", "--runbook", "ship", "--at", "plan", "--root", "/code/x"}); err != nil {
		t.Fatal(err)
	}
	a := app.args(t)
	if app.last(t).Action != "runbook.start" || a["key"] != "OVERSIRE-12" || a["id"] != "ship" || a["at"] != "plan" || a["root"] != "/code/x" {
		t.Fatalf("%s", app.last(t).Args)
	}
	if !strings.Contains(out.String(), "STEP") || !strings.Contains(out.String(), "working") {
		t.Fatal(out.String())
	}
	if err := c.dispatch(ctx, []string{"runbook", "status", "OVERSIRE-12"}); err != nil || app.last(t).Action != "runbook.status" {
		t.Fatal(err)
	}
	n := app.count()
	if err := c.dispatch(ctx, []string{"runbook", "status", "nokey"}); exitCode(err) != 2 || app.count() != n {
		t.Fatalf("exit %d", exitCode(err))
	}
}

func TestRunbookPauseResume(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	for _, sub := range []string{"approve", "pause", "resume"} {
		if err := c.dispatch(context.Background(), []string{"runbook", sub, "OVERSIRE-12"}); err != nil {
			t.Fatal(err)
		}
		if app.last(t).Action != "runbook."+sub || app.args(t)["key"] != "OVERSIRE-12" || app.args(t)["step"] != nil {
			t.Fatalf("%s: %s", sub, app.last(t).Args)
		}
	}
	// no key, and a step flag that these commands do not take
	n := app.count()
	if err := c.dispatch(context.Background(), []string{"runbook", "pause"}); exitCode(err) != 2 {
		t.Fatalf("exit %d", exitCode(err))
	}
	if err := c.dispatch(context.Background(), []string{"runbook", "pause", "OVERSIRE-12", "--step", "x"}); exitCode(err) != 2 || app.count() != n {
		t.Fatalf("exit %d", exitCode(err))
	}
}

func TestRunbookRetryStep(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"runbook", "retry", "OVERSIRE-12", "--step", "build", "--harness", "claude", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "runbook.retry" || app.args(t)["step"] != "build" || call.Agent != "claude s1" {
		t.Fatalf("%s %q", call.Args, call.Agent)
	}
	if err := c.dispatch(ctx, []string{"runbook", "skip", "OVERSIRE-12"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "runbook.skip" || app.args(t)["step"] != nil {
		t.Fatalf("%s", app.last(t).Args)
	}
	answerWith(app, wire.AppCallNotAllowed, "OVERSIRE-12 has no open runbook run.", "")
	if err := c.dispatch(ctx, []string{"runbook", "retry", "OVERSIRE-12"}); exitCode(err) != 1 {
		t.Fatalf("exit %d", exitCode(err))
	}
}

func TestRunbookStopHumanOnly(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallNotAllowed, "An agent cannot run runbook.stop.", "")
	for _, args := range [][]string{{"runbook", "stop", "OVERSIRE-12"}, {"runbook", "start", "OVERSIRE-12"}, {"runbook", "rm", "ship"}} {
		err := c.dispatch(context.Background(), args)
		if exitCode(err) != 1 || !strings.Contains(err.Error(), "cannot run") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if app.count() != 3 {
		t.Fatal(app.count())
	}
}

func TestRunbookUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{{"runbook"}, {"runbook", "nope"}, {"runbook", "ls", "x"}, {"runbook", "default", "OVERSIRE"}, {"runbook", "step", "r"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Fatalf("%v: exit %d", args, exitCode(err))
		}
	}
}

// TestRunbookStepPatch runs the two daemon commands (runs and step) against a real engine.
func TestRunbookStepPatch(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, frames := stepDaemon(t, c)
	ctx := context.Background()
	d, _ := c.daemonClient()
	start := wire.RunbookStart{
		Item: wire.ItemRef{Project: wire.ProjectRef{Account: wire.AccountID{Provider: "plane", ID: "ocral"}, ID: "p1", Key: "OVERSIRE"}, ID: "i1", Key: "OVERSIRE-341"},
		Repo: "/r/app", Agents: map[string]wire.AgentLaunch{"claude": {CLI: "claude"}},
		Runbook: wire.Runbook{ID: "two", Name: "Two", Steps: []wire.RunbookStep{
			{ID: "plan", Name: "Plan", Agent: "claude", Prompt: "Plan {key}. {done}"},
			{ID: "build", Name: "Build", Agent: "claude", Prompt: "Build {key}. {done}"},
		}},
	}
	var run wire.RunbookRun
	if err := d.call(ctx, "POST", "/v1/runbook-runs", start, &run); err != nil {
		t.Fatal(err)
	}
	await(t, frames, working("plan"))

	if err := c.dispatch(ctx, []string{"runbook", "runs"}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.HasPrefix(s, "1 runs.\n") || !strings.Contains(s, run.ID) || !strings.Contains(s, "OVERSIRE-341") {
		t.Fatal(s)
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"runbook", "runs", "--item", "oversire-999", "--open"}); err != nil || !strings.HasPrefix(out.String(), "0 runs.") {
		t.Fatalf("%v %q", err, out)
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"runbook", "runs", "--json"}); err != nil {
		t.Fatal(err)
	}
	var list []wire.RunbookRun
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list) != 1 {
		t.Fatalf("%v %s", err, out)
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"runbook", "runs", run.ID}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "Two on OVERSIRE-341") || !strings.Contains(s, "working") || !strings.Contains(s, "waits") {
		t.Fatal(s)
	}
	if err := c.dispatch(ctx, []string{"runbook", "runs", "rb_00000000"}); err == nil || err.Error() != "There is no run rb_00000000." {
		t.Fatal(err)
	}

	// PATCH a step that did not start.
	prompt := writeTemp(t, "p.md", "Build {key} with care. {done}")
	if err := c.dispatch(ctx, []string{"runbook", "step", run.ID, "build", "--prompt-file", prompt}); err != nil {
		t.Fatal(err)
	}
	var got wire.RunbookRun
	if err := d.call(ctx, "GET", "/v1/runbook-runs/"+run.ID, nil, &got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Runbook.Step("build").Prompt, "with care") {
		t.Fatal(got.Runbook.Step("build").Prompt)
	}
	// An agent that the run does not have needs a launch.
	if err := c.dispatch(ctx, []string{"runbook", "step", run.ID, "build", "--agent", "codex"}); err == nil {
		t.Fatal("no error for an agent without a launch")
	}
	launch := writeTemp(t, "l.json", `{"cli":"codex","profile":""}`)
	if err := c.dispatch(ctx, []string{"runbook", "step", run.ID, "build", "--agent", "codex", "--launch-file", launch}); err != nil {
		t.Fatal(err)
	}
	if err := c.dispatch(ctx, []string{"runbook", "step", run.ID, "plan", "--prompt-file", prompt}); err == nil {
		t.Fatal("no error for a step that started")
	}
}

// OVERSIRE-1073: --in picks the place of the steps of one run.
func TestRunbookStartIn(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	ctx := context.Background()
	answerWith(app, wire.AppCallOK, "Ship on OVERSIRE-12: Plan (step 1 of 2), running.", `{"id":"rb_1","key":"OVERSIRE-12","runbook":"Ship","state":"running","current":"plan","steps":[
		{"id":"plan","name":"Plan","agent":"claude","state":"working"}]}`)
	for _, place := range []string{"tab", "workspace"} {
		if err := c.dispatch(ctx, []string{"runbook", "start", "oversire-12", "--in", place}); err != nil {
			t.Fatal(err)
		}
		a := app.args(t)
		if app.last(t).Action != "runbook.start" || a["key"] != "OVERSIRE-12" || a["in"] != place || len(a) != 2 {
			t.Fatalf("%s %v", app.last(t).Action, a)
		}
	}
	n := app.count()
	if err := c.dispatch(ctx, []string{"runbook", "start", "OVERSIRE-12", "--in", "both"}); exitCode(err) != 2 || app.count() != n {
		t.Fatalf("exit %d, calls %d", exitCode(err), app.count())
	}
	if !strings.Contains(runbookUsage, "[--in tab|workspace]") || !usageHas("runbook", "start") {
		t.Fatal("the usage does not name --in")
	}
}

// OVERSIRE-1080: runbook fix sends the step, or all, to runbook.fix.
func TestRunbookFix(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	ctx := context.Background()
	answerWith(app, wire.AppCallOK, "Ship fixed: Use claude-sonnet.", `{"fixed":["Use claude-sonnet"],"problems":[]}`)
	for _, args := range [][]string{
		{"runbook", "fix", "ship", "--step", "implement"},
		{"runbook", "fix", "--step", "implement", "ship"},
	} {
		if err := c.dispatch(ctx, args); err != nil {
			t.Fatal(err)
		}
		a := app.args(t)
		if app.last(t).Action != "runbook.fix" || a["id"] != "ship" || a["step"] != "implement" || len(a) != 2 {
			t.Fatalf("%s %v", app.last(t).Action, a)
		}
	}
	if !strings.HasPrefix(out.String(), "Ship fixed: Use claude-sonnet.") {
		t.Fatal(out.String())
	}
	if err := c.dispatch(ctx, []string{"runbook", "fix", "ship", "--all"}); err != nil {
		t.Fatal(err)
	}
	if a := app.args(t); a["id"] != "ship" || a["all"] != true || len(a) != 2 {
		t.Fatalf("%v", a)
	}
	if err := c.dispatch(ctx, []string{"runbook", "fix", "ship", "--step", "review", "--pick", "1"}); err != nil {
		t.Fatal(err)
	}
	if a := app.args(t); a["pick"] != float64(1) || a["step"] != "review" || a["all"] != nil || len(a) != 3 {
		t.Fatalf("%v", a)
	}
	if err := c.dispatch(ctx, []string{"runbook", "fix", "ship", "--step", "review", "--pick", "0"}); err != nil {
		t.Fatal(err)
	}
	if a := app.args(t); a["pick"] != nil || len(a) != 2 {
		t.Fatalf("pick 0 is the default: %v", a)
	}

	// Exactly one of --step and --all. --pick needs --step.
	n := app.count()
	for _, args := range [][]string{
		{"runbook", "fix", "ship"},
		{"runbook", "fix", "ship", "--step", "implement", "--all"},
		{"runbook", "fix", "ship", "--all", "--pick", "1"},
		{"runbook", "fix", "ship", "--step", "implement", "--pick", "-1"},
		{"runbook", "fix"},
		{"runbook", "fix", "ship", "extra"},
	} {
		if err := c.dispatch(ctx, args); exitCode(err) != 2 {
			t.Fatalf("%v: exit %d", args, exitCode(err))
		}
	}
	if app.count() != n {
		t.Fatal("a usage error made an app call")
	}
	if !strings.Contains(runbookUsage, "oversire runbook fix ID [--step STEP [--pick N] | --all]") || !usageHas("runbook", "fix") {
		t.Fatal("the usage does not name runbook fix")
	}
	answerWith(app, wire.AppCallNotAllowed, "review has no problem with a fix.", "")
	out.Reset()
	if err := c.dispatch(ctx, []string{"runbook", "fix", "ship", "--step", "review"}); exitCode(err) != 1 || !strings.Contains(err.Error(), "review has no problem with a fix.") {
		t.Fatalf("exit %d, %v", exitCode(err), err)
	}
}

// OVERSIRE-1080: check prints each warning with "▲" and the command of its fix. A warning keeps the exit code 0.
func TestRunbookCheckPrintsWarningsAndFixes(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	ctx := context.Background()
	answerWith(app, wire.AppCallOK, "▲ Implement: there is no agent clause-sonnet. The step runs claude, the default.", `{"valid":true,"problems":[
		{"step":"implement","level":"warning","agent":"clause-sonnet","fallback":"claude","fixes":["Use claude-sonnet"],
		 "text":"Implement: there is no agent clause-sonnet. The step runs claude, the default."}]}`)
	if err := c.dispatch(ctx, []string{"runbook", "check", "ship"}); err != nil {
		t.Fatalf("a warning keeps the exit code 0: %v", err)
	}
	want := "▲ Implement: there is no agent clause-sonnet. The step runs claude, the default.\n"
	want += "  fix: Use claude-sonnet (oversire runbook fix ship --step implement)\n"
	if out.String() != want {
		t.Fatalf("got\n%s", out)
	}
	if app.last(t).Action != "runbook.validate" || app.args(t)["id"] != "ship" {
		t.Fatalf("%s %s", app.last(t).Action, app.last(t).Args)
	}

	// Two fixes: the second one names --pick 1. An error prints with "!" and exits with 1.
	out.Reset()
	answerWith(app, wire.AppCallOK, "x", `{"valid":false,"problems":[
		{"step":"review","level":"warning","agent":"claude-max","fallback":"claude","fixes":["Make claude-max (opus · max)","Use claude"],
		 "text":"Review: there is no agent claude-max. The step runs claude, the default."},
		{"step":"implement","level":"error","fixes":[],"text":"Implement: the prompt has no {done}."}]}`)
	err := c.dispatch(ctx, []string{"runbook", "check", "ship"})
	if exitCode(err) != 1 {
		t.Fatalf("exit %d", exitCode(err))
	}
	want = "▲ Review: there is no agent claude-max. The step runs claude, the default.\n"
	want += "  fix: Make claude-max (opus · max) (oversire runbook fix ship --step review)\n"
	want += "  fix: Use claude (oversire runbook fix ship --step review --pick 1)\n"
	want += "! Implement: the prompt has no {done}.\n"
	if out.String() != want {
		t.Fatalf("got\n%s", out)
	}

	// A file has no id: the fix prints with no command. A whole-runbook error has no fix line.
	out.Reset()
	answerWith(app, wire.AppCallOK, "! The runbook has no steps.", `{"valid":false,"problems":[{"level":"error","fixes":[],"text":"The runbook has no steps."}]}`)
	if err := c.dispatch(ctx, []string{"runbook", "check", "--file", writeTemp(t, "r.json", `{"name":"X","steps":[]}`)}); exitCode(err) != 1 || out.String() != "! The runbook has no steps.\n" {
		t.Fatalf("exit %d, %q", exitCode(err), out.String())
	}
	out.Reset()
	answerWith(app, wire.AppCallOK, "▲ Implement: there is no agent clause. The step runs claude, the default.", `{"valid":true,"problems":[
		{"step":"implement","level":"warning","fixes":["Use claude"],"text":"Implement: there is no agent clause. The step runs claude, the default."}]}`)
	if err := c.dispatch(ctx, []string{"runbook", "check", "--file", writeTemp(t, "r2.json", `{"name":"X","steps":[]}`)}); err != nil ||
		out.String() != "▲ Implement: there is no agent clause. The step runs claude, the default.\n  fix: Use claude\n" {
		t.Fatalf("%v %q", err, out.String())
	}

	// A valid runbook prints its summary. --json prints the whole answer.
	out.Reset()
	answerWith(app, wire.AppCallOK, "✓ Valid: Plan → Review.", `{"valid":true,"problems":[]}`)
	if err := c.dispatch(ctx, []string{"runbook", "check", "ship"}); err != nil || out.String() != "✓ Valid: Plan → Review.\n" {
		t.Fatalf("%v %q", err, out.String())
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"runbook", "check", "ship", "--json"}); err != nil || !strings.Contains(out.String(), `"valid": true`) {
		t.Fatalf("%v %q", err, out.String())
	}
}
