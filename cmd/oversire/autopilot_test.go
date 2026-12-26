package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
)

// OVERSIRE-1102: the autopilot commands run the autopilot actions.

var autopilotNow = func() time.Time { return time.Date(2026, 12, 21, 12, 17, 0, 0, time.UTC) }

// autopilotFixture gives a contract fixture of the autopilot app calls.
func autopilotFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../contract/fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// autopilotAnswer makes the fake app answer the fixture for one action, and "ok." with no data for the others.
func autopilotAnswer(app *fakeApp, action, fixture string) {
	app.answer = func(call appCall) coreapp.AppCallResult {
		res := coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "ok."}
		if call.Action == action {
			res.Data = json.RawMessage(fixture)
		}
		return res
	}
}

// autopilotHas fails when the output has no match for each pattern.
func autopilotHas(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !regexp.MustCompile(want).MatchString(out) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

func TestAutopilotShowsTheState(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone = autopilotNow, time.UTC
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.get", autopilotFixture(t, "autopilot-status/on.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "--project", "oversire"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "autopilot.get" || string(call.Args) != `{"project":"OVERSIRE"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	autopilotHas(t, out.String(),
		`● Autopilot on · OverSire · on for 3h 05m · 2 of 2 slots busy · forecast ends 8 Jan`,
		`RUNNING`, `OVERSIRE-1099\s+ship\s+■□□ 1/3\s+Implement\s+claude\s+\.wt/oversire-1099\s+3h 03m`,
		`OVERSIRE-1101\s+plan\s+■■□□ 2/4\s+Review plan\s+codex`,
		`NEEDS YOU\s+\(no slot held\)\n  none`,
		`MERGED TODAY\s+\(1 merged\)`, `✓ OVERSIRE-1090\s+plan \+ code\s+at 08:30\s+took 2h 40m`,
		`NEXT\s+\(3 ready · 5 wait\)`, `◆ OVERSIRE-1102\s+critical\s+ship`, `OVERSIRE-1103\s+slack 2 d\s+ship`, `OVERSIRE-1094\s+pinned\s+plan → ship`,
		`pause: oversire autopilot pause 1h\|4h\|1d\|until 09:00\|until tomorrow\|until mon · off: oversire autopilot off`)

	// A paused project names the end of the pause and the resume command.
	out.Reset()
	autopilotAnswer(app, "autopilot.get", autopilotFixture(t, "autopilot-status/paused.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "--project", "oversire"}); err != nil {
		t.Fatal(err)
	}
	autopilotHas(t, out.String(), `‖ Paused until 14:12 · 1 running step finishes · resume: oversire autopilot resume`,
		`Paused until 14:12\. The running step finishes\. No new item starts\.`, `resume: oversire autopilot resume · pause:`)

	// The global pause holds the project: the head line says so, and the global line does not repeat it.
	out.Reset()
	autopilotAnswer(app, "autopilot.get", autopilotFixture(t, "autopilot-status/paused-all.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "--project", "oversire"}); err != nil {
		t.Fatal(err)
	}
	autopilotHas(t, out.String(), `‖ Paused until Tue 09:00 in all projects · 1 running step finishes`)
	if strings.Contains(out.String(), "‖ All paused") {
		t.Fatal(out.String())
	}

	// An off project shows the global pause and the on command. Data that is not a status prints as JSON.
	out.Reset()
	autopilotAnswer(app, "autopilot.get", autopilotFixture(t, "autopilot-status/off.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "--project", "oversire"}); err != nil {
		t.Fatal(err)
	}
	autopilotHas(t, out.String(), `‖ All paused until Tue 09:00 · resume: oversire autopilot resume --all`, `○ Autopilot off · OverSire`, `on: oversire autopilot on --slots N`)
	out.Reset()
	answerWith(app, coreapp.AppCallOK, "Odd.", `{"x":1}`)
	if err := c.dispatch(context.Background(), []string{"autopilot", "--project", "oversire"}); err != nil || !strings.Contains(out.String(), `"x": 1`) {
		t.Fatal(err, out.String())
	}
}

func TestAutopilotTakesTheProjectOfTheFolder(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone, c.wd = autopilotNow, time.UTC, t.TempDir()
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.list", autopilotFixture(t, "autopilot-overview/here.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot"}); err != nil {
		t.Fatal(err)
	}
	args := app.args(t)
	dirs, _ := args["dirs"].([]any)
	if app.last(t).Action != "autopilot.list" || app.count() != 1 || !reflect.DeepEqual(dirs, []any{c.wd}) {
		t.Fatal(app.last(t).Action, args)
	}
	if _, ok := args["project"]; ok {
		t.Fatal(args)
	}
	autopilotHas(t, out.String(), `‖ All paused until Tue 09:00 · resume: oversire autopilot resume --all`,
		`‖ Paused until Tue 09:00 in all projects · 1 running step finishes · resume: oversire autopilot resume`, `OVERSIRE-1099\s+merge`)
	if strings.Contains(out.String(), "PROJECT") {
		t.Fatal("the overview printed for the project of the folder:", out.String())
	}
}

func TestAutopilotWithNoProjectShowsAll(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone, c.wd = autopilotNow, time.UTC, t.TempDir()
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.list", autopilotFixture(t, "autopilot-overview/all-paused.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "autopilot.list" {
		t.Fatal(app.last(t))
	}
	autopilotHas(t, out.String(), `‖ All paused until Tue 09:00 · resume: oversire autopilot resume --all`,
		`PROJECT\s+STATE\s+SLOTS\s+NEEDS YOU\s+MERGED TODAY`, `OVERSIRE\s+‖ all paused\s+1 of 2\s+2\s+1`, `CAR\s+○ off\s+0 of 1\s+-\s+-`)
	// A project with its own pause names its end.
	answerWith(app, coreapp.AppCallOK, "ok.", `{"projects":[{"project":"CAR","state":"paused","pausedBy":"project","until":"2026-12-21T16:45:00Z","slots":2,"busy":2},{"project":"SLING","state":"on","slots":1,"busy":1,"mergedToday":3}]}`)
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"autopilot"}); err != nil {
		t.Fatal(err)
	}
	autopilotHas(t, out.String(), `CAR\s+‖ paused until 16:45\s+2 of 2\s+-\s+-`, `SLING\s+● on\s+1 of 1\s+-\s+3`)
	// --json prints the result of the app.
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"autopilot", "--json"}); err != nil || !strings.Contains(out.String(), `"pausedBy": "project"`) {
		t.Fatal(err, out.String())
	}
	if strings.Contains(out.String(), "‖ paused") {
		t.Fatal("--json printed text:", out.String())
	}
	// No project has a switch.
	answerWith(app, coreapp.AppCallOK, "ok.", `{"projects":[]}`)
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"autopilot"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Autopilot is off in all projects. Turn it on with oversire autopilot on --project P.") {
		t.Fatal(out.String())
	}
}

func TestAutopilotAllIgnoresTheFolder(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.wd = t.TempDir()
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.list", autopilotFixture(t, "autopilot-overview/none-on.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "--all"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "autopilot.list" || string(call.Args) != "{}" {
		t.Fatal(call.Action, string(call.Args))
	}
	n := app.count()
	for _, bad := range [][]string{{"autopilot", "--all", "--project", "CAR"}, {"autopilot", "--all", "extra"}} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestAutopilotPauseAllAndResumeAll(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone = autopilotNow, time.UTC
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.pauseAll", autopilotFixture(t, "autopilot-overview/all-paused.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "pause", "--all", "4h"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "autopilot.pauseAll" || string(call.Args) != `{"for":"4h"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	autopilotHas(t, out.String(), `‖ All paused until Tue 09:00 · resume: oversire autopilot resume --all`, `OVERSIRE\s+‖ all paused`)
	if err := c.dispatch(context.Background(), []string{"autopilot", "pause", "until", "mon", "--all"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"for":"until mon"}` {
		t.Fatal(string(app.last(t).Args))
	}
	autopilotAnswer(app, "autopilot.resumeAll", autopilotFixture(t, "autopilot-overview/none-on.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "resume", "--all"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "autopilot.resumeAll" || string(call.Args) != "{}" {
		t.Fatal(call.Action, string(call.Args))
	}
	n := app.count()
	for _, bad := range [][]string{{"pause", "--all", "--project", "CAR", "4h"}, {"pause", "--all"}, {"resume", "--all", "4h"}, {"on", "--all"}, {"off", "--all"}, {"pause", "--all", "0h"}} {
		if err := c.dispatch(context.Background(), append([]string{"autopilot"}, bad...)); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestAutopilotOnSendsTheOptions(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone, c.wd = autopilotNow, time.UTC, t.TempDir()
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.set", autopilotFixture(t, "autopilot-status/on.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "on", "--project", "CAR", "--slots", "2", "--epic", "DISC", "--plans", "review"}); err != nil {
		t.Fatal(err)
	}
	args := app.args(t)
	if app.last(t).Action != "autopilot.set" || args["on"] != true || args["project"] != "CAR" || args["slots"] != float64(2) || args["epic"] != "DISC" || args["plans"] != "review" {
		t.Fatal(app.last(t).Action, args)
	}
	if !strings.Contains(out.String(), "● Autopilot on · OverSire") {
		t.Fatal(out.String())
	}
	// An epic key is in upper case. An option that is not given is not sent.
	if err := c.dispatch(context.Background(), []string{"autopilot", "on", "--epic", "oversire-1097"}); err != nil {
		t.Fatal(err)
	}
	args = app.args(t)
	dirs, _ := args["dirs"].([]any)
	if args["epic"] != "OVERSIRE-1097" || !reflect.DeepEqual(dirs, []any{c.wd}) || args["on"] != true || len(args) != 3 {
		t.Fatal(args)
	}
	if err := c.dispatch(context.Background(), []string{"autopilot", "on", "--project", "CAR"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"on":true,"project":"CAR"}` {
		t.Fatal(string(app.last(t).Args))
	}
	n := app.count()
	for range 20 { // a random flag can be right by chance
		err := c.dispatch(context.Background(), []string{"autopilot", "off", "--since", "2h", "--slots", "2", "--plans", "auto", "--epic", "E", "--keys", "CAR-1"})
		if codeOf(err) != 2 || !strings.Contains(err.Error(), "--epic does not go with autopilot off") {
			t.Fatal(err)
		}
	}
	for _, bad := range [][]string{{"on", "--epic", "E", "--keys", "CAR-1"}, {"on", "--epic", ""}, {"on", "--slots", "5"}, {"on", "--slots", "0"}, {"on", "--plans", "x"},
		{"on", "--keys", "nope"}, {"on", "--keys", ""}, {"on", "extra"}, {"on", "--project", "s-l-i-n-g"}, {"on", "--since", "2h"}} {
		if err := c.dispatch(context.Background(), append([]string{"autopilot"}, bad...)); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestAutopilotOnKeys(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	if err := c.dispatch(context.Background(), []string{"autopilot", "on", "--project", "car", "--keys", "CAR-1,car-2"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"keys":["CAR-1","CAR-2"],"on":true,"project":"CAR"}` {
		t.Fatal(string(app.last(t).Args))
	}
}

func TestAutopilotOnDryRunCallsPreview(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone = autopilotNow, time.UTC
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.preview", autopilotFixture(t, "autopilot-preview/two-slots.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "on", "--project", "oversire", "--slots", "2", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "autopilot.preview" || string(call.Args) != `{"project":"OVERSIRE","slots":2}` || app.count() != 1 {
		t.Fatal(call.Action, string(call.Args), app.count())
	}
	autopilotHas(t, out.String(), `2 slots · forecast ends 8 Jan`, `Order now \(critical first, then least slack\)`,
		`1  OVERSIRE-1102 ◆\s+ship\s+critical\s+unblocks 3\s+Autopilot and critical path`, `OVERSIRE-1103\s+ship\s+slack 2 d\s+unblocks 1\s+Queue page`,
		`OVERSIRE-1094\s+plan → ship\s+-\s+\.wt/oversire-1094`, `… 2 more ready, then 4 as their blockers merge`,
		`Runbooks\s+Plan \(4 steps\), Ship \(3 steps\)`, `Merge\s+local · rebase · into main · then the next item rebases`,
		`Stops for you\s+a decision at a gate · a failed test · review gaps after 1 round · a merge conflict · an account limit`,
		`Only that item waits\. The other slots go on\.`)
	if strings.Contains(out.String(), "● Autopilot on") {
		t.Fatal("the dry run printed a state:", out.String())
	}
}

func TestAutopilotOnDryRunRefusal(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.preview", autopilotFixture(t, "autopilot-preview/refused-pr-mode.json"))
	err := c.dispatch(context.Background(), []string{"autopilot", "on", "--project", "car", "--dry-run"})
	if exitCode(err) != 1 || !strings.Contains(out.String(), "CAR is in pull request review mode. Autopilot merges locally and never pushes.") {
		t.Fatal(err, out.String())
	}
	if strings.Contains(out.String(), "Order now") {
		t.Fatal(out.String())
	}
}

func TestAutopilotOnWaitsForTheConfirm(t *testing.T) {
	asks := autopilotFixture(t, "autopilot-status/asks.json")
	confirmed := strings.Replace(autopilotFixture(t, "autopilot-status/on.json"), `"state": "on",`, `"state": "on", "ask": {"state": "confirmed", "agent": "claude s1"},`, 1)
	c, out, _ := testCLI(t, "")
	c.clock, c.zone = autopilotNow, time.UTC
	app := appDaemon(t, c)
	app.answer = func(call appCall) coreapp.AppCallResult {
		data := asks
		if call.Action == "autopilot.get" {
			data = confirmed
		}
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "asks.", Data: json.RawMessage(data)}
	}
	autopilotPoll, autopilotAskWait = 2*time.Millisecond, time.Second
	t.Cleanup(func() { autopilotPoll, autopilotAskWait = 2*time.Second, 10*time.Minute })
	if err := c.dispatch(context.Background(), []string{"autopilot", "on", "--project", "oversire"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 2 || app.last(t).Action != "autopilot.get" || string(app.last(t).Args) != `{"project":"OVERSIRE"}` {
		t.Fatal(app.count(), app.last(t).Action, string(app.last(t).Args))
	}
	for _, want := range []string{"asks.\nWaits for your yes in OverSire…", "● Autopilot on · OverSire"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no %q in:\n%s", want, out)
		}
	}
	// With no --project, the poll sends the folders.
	c.wd = t.TempDir()
	if err := c.dispatch(context.Background(), []string{"autopilot", "on"}); err != nil {
		t.Fatal(err)
	}
	if args := app.args(t); args["project"] != nil || !reflect.DeepEqual(args["dirs"], []any{c.wd}) {
		t.Fatal(args)
	}
}

func TestAutopilotOnDeclined(t *testing.T) {
	asks := autopilotFixture(t, "autopilot-status/asks.json")
	declined := strings.Replace(asks, `"waits"`, `"declined"`, 1)
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call appCall) coreapp.AppCallResult {
		data := asks
		if call.Action == "autopilot.get" {
			data = declined
		}
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "asks.", Data: json.RawMessage(data)}
	}
	autopilotPoll, autopilotAskWait = 2*time.Millisecond, time.Second
	t.Cleanup(func() { autopilotPoll, autopilotAskWait = 2*time.Second, 10*time.Minute })
	err := c.dispatch(context.Background(), []string{"autopilot", "on", "--project", "oversire"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "You said no in OverSire.") {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Waits for your yes in OverSire") {
		t.Fatal(out.String())
	}
}

func TestAutopilotOnAskTimesOut(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "asks.", autopilotFixture(t, "autopilot-status/asks.json"))
	autopilotPoll, autopilotAskWait = 2*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { autopilotPoll, autopilotAskWait = 2*time.Second, 10*time.Minute })
	err := c.dispatch(context.Background(), []string{"autopilot", "on", "--project", "oversire"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "No answer yet. The question stays open in OverSire. Run oversire autopilot to see the state.") {
		t.Fatal(err)
	}
	if app.count() < 2 {
		t.Fatal("the command did not poll:", app.count())
	}
}

func TestAutopilotOffResumeSkipAnswer(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone = autopilotNow, time.UTC
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.set", autopilotFixture(t, "autopilot-status/off.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "off", "--project", "car"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "autopilot.set" || string(call.Args) != `{"on":false,"project":"CAR"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if !strings.Contains(out.String(), "○ Autopilot off · OverSire") {
		t.Fatal(out.String())
	}
	autopilotAnswer(app, "autopilot.resume", autopilotFixture(t, "autopilot-status/paused.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "resume", "--project", "car"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "autopilot.resume" || string(call.Args) != `{"project":"CAR"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if err := c.dispatch(context.Background(), []string{"autopilot", "skip", "car-12"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "autopilot.skip" || string(call.Args) != `{"key":"CAR-12"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	for _, row := range []struct {
		args         []string
		action, sent string
	}{
		{[]string{"answer", "always", "--project", "car"}, "autopilot.answer", `{"answer":"always","project":"CAR"}`},
		{[]string{"agents", "on", "--project", "car"}, "autopilot.agents", `{"on":true,"project":"CAR"}`},
		{[]string{"agents", "off", "--project", "car"}, "autopilot.agents", `{"on":false,"project":"CAR"}`},
	} {
		if err := c.dispatch(context.Background(), append([]string{"autopilot"}, row.args...)); err != nil {
			t.Fatal(row.args, err)
		}
		if call := app.last(t); call.Action != row.action || string(call.Args) != row.sent {
			t.Fatal(call.Action, string(call.Args))
		}
	}
	// With no --project, the folders go.
	c.wd = t.TempDir()
	if err := c.dispatch(context.Background(), []string{"autopilot", "off"}); err != nil {
		t.Fatal(err)
	}
	args := app.args(t)
	if args["on"] != false || !reflect.DeepEqual(args["dirs"], []any{c.wd}) {
		t.Fatal(args)
	}
	n := app.count()
	for _, bad := range [][]string{{"skip"}, {"skip", "A-1", "A-2"}, {"skip", "nokey"}, {"skip", "CAR-1", "--project", "CAR"}, {"off", "extra"}, {"resume", "extra"}, {"off", "--dry-run"}, {"answer"}, {"answer", "maybe"}, {"agents"}, {"agents", "yes"}} {
		if err := c.dispatch(context.Background(), append([]string{"autopilot"}, bad...)); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestAutopilotPauseSpecs(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone = autopilotNow, time.UTC
	app := appDaemon(t, c)
	autopilotAnswer(app, "autopilot.pause", autopilotFixture(t, "autopilot-status/paused.json"))
	for _, spec := range []string{"1h", "4h", "72h", "1d", "7d", "until 09:00", "until 9:00", "until tomorrow", "until mon", "until Mon"} {
		if err := c.dispatch(context.Background(), append([]string{"autopilot", "pause", "--project", "CAR"}, strings.Fields(spec)...)); err != nil {
			t.Fatalf("%s: %v", spec, err)
		}
		if args := app.args(t); app.last(t).Action != "autopilot.pause" || args["for"] != strings.ToLower(spec) || args["project"] != "CAR" {
			t.Fatalf("%s: %s %v", spec, app.last(t).Action, args)
		}
	}
	autopilotHas(t, out.String(), `‖ Paused until 14:12 · 1 running step finishes · resume: oversire autopilot resume`)
	// A flag before the spec.
	if err := c.dispatch(context.Background(), []string{"autopilot", "pause", "--project", "CAR", "until", "mon"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"for":"until mon","project":"CAR"}` {
		t.Fatal(string(app.last(t).Args))
	}
	n := app.count()
	for _, bad := range [][]string{{"pause", "--project", "CAR"}, {"pause", "--project", "CAR", "0h"}, {"pause", "--project", "CAR", "73h"}, {"pause", "--project", "CAR", "8d"},
		{"pause", "--project", "CAR", "until", "24:00"}, {"pause", "--project", "CAR", "until", "someday"}, {"pause", "--project", "CAR", "until"}, {"pause", "--project", "CAR", "1h", "4h"},
		{"pause", "--project", "CAR", "h"}, {"pause", "--project", "CAR", "1.5h"}} {
		if err := c.dispatch(context.Background(), append([]string{"autopilot"}, bad...)); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestAutopilotUsageErrors(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	for _, bad := range [][]string{{"autopilot", "nope"}, {"autopilot", "autopilot"}, {"autopilot", "on", "--plans", "x"}, {"autopilot", "log", "--slots", "2"}, {"autopilot", "log", "extra"}} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 || !strings.Contains(err.Error(), "usage:") {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("a usage error called the app")
	}
	if err := c.dispatch(context.Background(), []string{"autopilot", "on", "--help"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestAutopilotLogFiltersTheProject(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone = func() time.Time { return time.Date(2026, 12, 21, 12, 30, 0, 0, time.UTC) }, time.UTC
	row := func(seq int64, hour, min int, kind, project, summary string) event.Record {
		return event.Record{Seq: seq, EventDraft: event.Draft{ID: "t:" + kind, At: time.Date(2026, 12, 21, hour, min, 0, 0, time.UTC),
			Kind: kind, Project: project, ActorType: event.ActorHuman, Actor: "fritz", Summary: summary}}
	}
	var queries []string
	app := appDaemon(t, c, webserver.Route{Pattern: "GET /v1/events/rows", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Path+"?"+r.URL.RawQuery)
		if r.URL.Query().Get("after") == "0" {
			writeJSON(w, event.EventPage{Events: []event.Record{
				row(1, 9, 12, "autopilot.turned_on", "car", "Autopilot of CAR on"),
				row(2, 9, 30, "autopilot.paused", "oversire", "Autopilot of OVERSIRE paused"),
				row(3, 10, 0, "autopilot.paused_all", "", "All projects paused until Tue 09:00"),
			}, Next: 3, Head: 6, More: true})
			return
		}
		writeJSON(w, event.EventPage{Events: []event.Record{
			row(4, 10, 30, "autopilot.item_started", "car", "CAR-1 started"),
			row(5, 11, 0, "autopilot.resumed", "oversire", "Autopilot of OVERSIRE resumed"),
			row(6, 11, 30, "autopilot.item_merged", "car", "CAR-1 merged"),
		}, Next: 6, Head: 6})
	}})
	if err := c.dispatch(context.Background(), []string{"autopilot", "log", "--project", "car"}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(queries, []string{"/v1/events/rows?after=0&kinds=autopilot.%2A&limit=1000", "/v1/events/rows?after=3&kinds=autopilot.%2A&limit=1000"}) {
		t.Fatal(queries)
	}
	if app.count() != 0 {
		t.Fatal("log --project called the app")
	}
	got := out.String()
	last := 0
	for _, want := range []string{`autopilot\.turned_on\s+Autopilot of CAR on`, `autopilot\.paused_all\s+All projects paused until Tue 09:00`,
		`autopilot\.item_started\s+CAR-1 started`, `autopilot\.item_merged\s+CAR-1 merged`} {
		loc := regexp.MustCompile(want).FindStringIndex(got[last:])
		if loc == nil {
			t.Fatalf("no %q after %d in:\n%s", want, last, got)
		}
		last += loc[1]
	}
	for _, no := range []string{`OVERSIRE paused`, `OVERSIRE resumed`, `autopilot\.paused\s+[A-Z]`, `autopilot\.resumed\s+[A-Z]`} {
		if regexp.MustCompile(no).MatchString(got) {
			t.Fatalf("%q is in the log of CAR:\n%s", no, got)
		}
	}
	if !strings.HasPrefix(got, "2026-12-21 09:12") {
		t.Fatal(got)
	}

	// --since 2h drops the rows before 10:30. A row at the start stays.
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"autopilot", "log", "--project", "car", "--since", "2h"}); err != nil {
		t.Fatal(err)
	}
	got = out.String()
	autopilotHas(t, got, `autopilot\.item_started\s+CAR-1 started`, `autopilot\.item_merged\s+CAR-1 merged`)
	if strings.Contains(got, "turned_on") || strings.Contains(got, "paused_all") {
		t.Fatal(got)
	}
	// --json prints the rows.
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"autopilot", "log", "--project", "car", "--since", "today", "--json"}); err != nil {
		t.Fatal(err)
	}
	var rows []event.Record
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 4 || rows[0].Kind != "autopilot.turned_on" || rows[3].Seq != 6 {
		t.Fatalf("%v %s", err, out.String())
	}
	// A bad --since is a usage error.
	n := len(queries)
	if err := c.dispatch(context.Background(), []string{"autopilot", "log", "--project", "car", "--since", "yesterday"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
	if len(queries) != n {
		t.Fatal("a usage error read the events")
	}
}

func TestAutopilotLogTakesTheProjectOfTheFolder(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock, c.zone, c.wd = autopilotNow, time.UTC, t.TempDir()
	app := appDaemon(t, c, webserver.Route{Pattern: "GET /v1/events/rows", Access: webserver.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, event.EventPage{Events: []event.Record{{Seq: 1, EventDraft: event.Draft{ID: "t:1", At: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC),
			Kind: "autopilot.turned_on", Project: "oversire", ActorType: event.ActorHuman, Actor: "fritz", Summary: "Autopilot of OVERSIRE on"}}}, Next: 1, Head: 1})
	}})
	autopilotAnswer(app, "autopilot.get", autopilotFixture(t, "autopilot-status/on.json"))
	if err := c.dispatch(context.Background(), []string{"autopilot", "log"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 1 || app.last(t).Action != "autopilot.get" || !reflect.DeepEqual(app.args(t)["dirs"], []any{c.wd}) {
		t.Fatal(app.count(), app.last(t).Action, app.args(t))
	}
	if !strings.Contains(out.String(), "Autopilot of OVERSIRE on") {
		t.Fatal(out.String())
	}
	// No project has the folder: the answer of the app ends the command with exit 1.
	answerWith(app, coreapp.AppCallNotAllowed, "Give --project. No project has this folder as your workspace.", "")
	err := c.dispatch(context.Background(), []string{"autopilot", "log"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "No project has this folder") {
		t.Fatal(err)
	}
}

func TestAutopilotNoApp(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/actions/") {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"Open the OverSire app."}`))
	}))
	for _, args := range [][]string{{"autopilot", "--project", "CAR"}, {"autopilot", "on", "--project", "CAR"}, {"autopilot", "pause", "--all", "1h"}, {"autopilot", "skip", "CAR-1"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 3 || err.Error() != "Open the OverSire app." {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestAutopilotElsewhere(t *testing.T) {
	c, _, _ := testCLI(t, "")
	if c.autopilotElsewhere("") != "" || c.autopilotElsewhere("far-host") != "far-host" || c.autopilotElsewhere(config.ShortHost()) != "" {
		t.Fatal("the home is elsewhere")
	}
	_ = c.paths.SaveConfig(config.Config{Name: "mba"})
	if c.autopilotElsewhere("MBA") != "" || c.autopilotElsewhere("far-host") != "far-host" {
		t.Fatal("the home of the config is this machine")
	}
}

func TestAutopilotSince(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		s    string
		want time.Time
	}{
		{"", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		{"today", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		{"2h", time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)},
		{"3d", time.Date(2026, 12, 18, 12, 30, 0, 0, time.UTC)},
		{"2026-12-20", time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)},
	} {
		if got, err := autopilotSince(tc.s, now, time.UTC); err != nil || !got.Equal(tc.want) {
			t.Errorf("%q: %v %v", tc.s, got, err)
		}
	}
	for _, s := range []string{"yesterday", "0h", "h", "12", "2026-13-01", "2hh"} {
		if _, err := autopilotSince(s, now, time.UTC); err == nil {
			t.Errorf("%q is a --since value", s)
		}
	}
}
