package main

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverAction("queue.list", "queue ls")
	coverAction("queue.add", "queue add")
	coverAction("queue.remove", "queue rm")
	coverAction("queue.pin", "queue pin")
	coverAction("queue.move", "queue move")
	coverAction("queue.start", "queue start")
	coverAction("queue.setSlots", "queue slots")
	coverAction("queue.setRules", "queue rules")
	coverAction("plan.list", "plan ls")
	coverAction("plan.accept", "plan accept")
	coverAction("plan.dismiss", "plan dismiss")
}

func TestQueueAddMove(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "SLING-3 is in the queue of SLING.", "")
	if err := c.dispatch(context.Background(), []string{"queue", "add", "sling-3", "--runbook", "ship"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "queue.add" || app.args(t)["key"] != "SLING-3" || app.args(t)["runbook"] != "ship" || !strings.Contains(out.String(), "is in the queue") {
		t.Fatal(app.last(t), out)
	}
	if err := c.dispatch(context.Background(), []string{"queue", "move", "SLING-3"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "queue.move" || app.args(t)["by"] != float64(-1) {
		t.Fatal(app.last(t), app.args(t))
	}
	if err := c.dispatch(context.Background(), []string{"queue", "move", "SLING-3", "--by", "2"}); err != nil {
		t.Fatal(err)
	}
	if app.args(t)["by"] != float64(2) {
		t.Fatal(app.args(t))
	}
	if err := c.dispatch(context.Background(), []string{"queue", "rm", "SLING-3"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "queue.remove" || app.args(t)["key"] != "SLING-3" {
		t.Fatal(app.last(t))
	}
	n := app.count()
	for _, bad := range [][]string{{"queue", "add"}, {"queue", "add", "nokey"}, {"queue", "move", "SLING-3", "--by", "0"}, {"queue", "rm", "A-1", "A-2"}, {"queue", "nope"}} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

// OVERSIRE-1089: queue add takes many keys. The app gets them as `keys`, in the given order.
func TestQueueAddManyKeys(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "SLING-2, SLING-3 and SLING-1 are in the queue of SLING with Ship.", "")
	if err := c.dispatch(context.Background(), []string{"queue", "add", "sling-2", "--runbook", "ship", "SLING-3", "SLING-1"}); err != nil {
		t.Fatal(err)
	}
	last := app.last(t)
	if last.Action != "queue.add" || string(last.Args) != `{"keys":["SLING-2","SLING-3","SLING-1"],"runbook":"ship"}` {
		t.Fatal(last, string(last.Args))
	}
	keys, _ := app.args(t)["keys"].([]any)
	if len(keys) != 3 || keys[0] != "SLING-2" || keys[1] != "SLING-3" || keys[2] != "SLING-1" {
		t.Fatal(app.args(t))
	}
	if _, ok := app.args(t)["key"]; ok {
		t.Fatal("many keys send no key", app.args(t))
	}
	if !strings.Contains(out.String(), "are in the queue of SLING with Ship.") {
		t.Fatal(out)
	}
	// An agent can add many keys: the call goes with its name.
	if err := c.dispatch(context.Background(), []string{"queue", "add", "SLING-1", "SLING-2", "--harness", "claude", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Agent != "claude s1" {
		t.Fatal(app.last(t))
	}
	n := app.count()
	for _, bad := range [][]string{{"queue", "add"}, {"queue", "add", "SLING-1", "nokey"}, {"queue", "add", "SLING-1", "--runbook"}} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

// OVERSIRE-1089: one key still goes as `key`, as an app before OVERSIRE-1089 needs.
func TestQueueAddOneKeySendsKey(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "SLING-1 is in the queue of SLING.", "")
	if err := c.dispatch(context.Background(), []string{"queue", "add", "sling-1"}); err != nil {
		t.Fatal(err)
	}
	if last := app.last(t); last.Action != "queue.add" || string(last.Args) != `{"key":"SLING-1"}` {
		t.Fatal(last, string(last.Args))
	}
}

// OVERSIRE-1089: only add takes many keys. rm, pin, move and start take one.
func TestQueueRmTakesOneKey(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "SLING-1 is out of the queue.", "")
	if err := c.dispatch(context.Background(), []string{"queue", "rm", "sling-1"}); err != nil {
		t.Fatal(err)
	}
	if last := app.last(t); last.Action != "queue.remove" || string(last.Args) != `{"key":"SLING-1"}` {
		t.Fatal(last, string(last.Args))
	}
	n := app.count()
	for _, bad := range [][]string{{"queue", "rm", "SLING-1", "SLING-2"}, {"queue", "rm"}, {"queue", "pin", "SLING-1", "SLING-2"},
		{"queue", "move", "SLING-1", "SLING-2"}, {"queue", "start", "SLING-1", "SLING-2"}} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestQueueLs(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "2 items in 1 lane.", `{"lanes":[{"project":"SLING","slots":3,"running":["SLING-1"],"entries":[
		{"key":"SLING-2","title":"Fix sync","condition":"ready","source":"user","position":1},
		{"key":"SLING-3","title":"Docs","condition":"waits","source":"user","waits":"Waits for SLING-1"}]}],"plans":[{"id":"s1","lane":"p1"}]}`)
	if err := c.dispatch(context.Background(), []string{"queue", "ls", "--project", "sling"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "queue.list" || app.args(t)["project"] != "SLING" {
		t.Fatal(app.last(t))
	}
	for _, want := range []string{"SLING: 3 slots, running: SLING-1", "SLING-3", "Waits for SLING-1", "Open plan changes: s1"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no %q in %q", want, out)
		}
	}
}

// OVERSIRE-1091: queue pin puts an item at the top of the queue of its project. --off removes the pin.
func TestQueuePin(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "SLING-3 is first in the queue of SLING.", "")
	if err := c.dispatch(context.Background(), []string{"queue", "pin", "sling-3"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "queue.pin" || string(app.last(t).Args) != `{"key":"SLING-3"}` {
		t.Fatal(app.last(t), string(app.last(t).Args))
	}
	if !strings.Contains(out.String(), "is first in the queue") {
		t.Fatal(out)
	}
	answerWith(app, wire.AppCallOK, "SLING-3 is not pinned.", "")
	if err := c.dispatch(context.Background(), []string{"queue", "pin", "--off", "SLING-3"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "queue.pin" || string(app.last(t).Args) != `{"key":"SLING-3","off":true}` {
		t.Fatal(app.last(t), string(app.last(t).Args))
	}
	// An agent can pin: the call goes with its name.
	if err := c.dispatch(context.Background(), []string{"queue", "pin", "SLING-3", "--harness", "claude", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Agent != "claude s1" {
		t.Fatal(app.last(t))
	}
	n := app.count()
	for _, bad := range [][]string{{"queue", "pin"}, {"queue", "pin", "nokey"}, {"queue", "pin", "A-1", "A-2"}} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
	// A move of an entry with no pin gets the hint of the app.
	answerWith(app, wire.AppCallNotAllowed, "SLING-3 follows the map order. Pin it first: oversire queue pin SLING-3.", "")
	err := c.dispatch(context.Background(), []string{"queue", "move", "SLING-3"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Pin it first: oversire queue pin SLING-3.") {
		t.Fatal(err, out)
	}
}

// OVERSIRE-1091: the table of a lane shows the pin of an entry and why it has its place.
func TestQueueListPrintsPinAndWhy(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "3 items in 1 lane.", `{"lanes":[{"project":"SLING","slots":3,"running":[],"startWhen":"slot","afterPlan":"ship",
		"pins":["SLING-5","SLING-2"],"ready":["SLING-2"],"entries":[
		{"key":"SLING-2","title":"Store schema","condition":"slot","source":"you","pinned":true,"why":"pinned"},
		{"key":"SLING-1","title":"Fix sync","condition":"slot","source":"you","pinned":false,"why":"critical"},
		{"key":"SLING-3","title":"Docs","condition":"slot","source":"label","pinned":false,"why":"slack 4 d"}]}],"plans":[]}`)
	if err := c.dispatch(context.Background(), []string{"queue", "ls", "--project", "sling"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"KEY", "PIN", "WHY", "Pins: SLING-5 SLING-2"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no %q in %q", want, out)
		}
	}
	for _, row := range []string{`SLING-2\s+2\s+pinned`, `SLING-1\s+-\s+critical`, `SLING-3\s+-\s+slack 4 d`} {
		if !regexp.MustCompile(row).MatchString(out.String()) {
			t.Fatalf("no %q in %q", row, out)
		}
	}
}

func TestQueueSlotsHumanOnly(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "SLING runs 2 sessions at a time.", "")
	if err := c.dispatch(context.Background(), []string{"queue", "slots", "sling", "2"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "queue.setSlots" || app.args(t)["project"] != "SLING" || app.args(t)["slots"] != float64(2) {
		t.Fatal(app.last(t), app.args(t))
	}
	n := app.count()
	for _, bad := range [][]string{{"queue", "slots", "SLING"}, {"queue", "slots", "SLING", "5"}, {"queue", "slots", "SLING", "x"}} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
	// The app refuses an agent call.
	answerWith(app, wire.AppCallNotAllowed, "An agent cannot run queue.setSlots. Ask the user to run it.", "")
	err := c.dispatch(context.Background(), []string{"queue", "slots", "SLING", "2", "--harness", "claude", "--session", "s1"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "An agent cannot run") || app.last(t).Agent != "claude s1" {
		t.Fatal(err, app.last(t))
	}
	answerWith(app, wire.AppCallNotAllowed, "An agent cannot run queue.start. Ask the user to run it.", "")
	err = c.dispatch(context.Background(), []string{"queue", "start", "SLING-2", "--root", "/work/sling"})
	if exitCode(err) != 1 || app.last(t).Action != "queue.start" || app.args(t)["root"] != "/work/sling" {
		t.Fatal(err, app.last(t))
	}
	_ = out
}

// OVERSIRE-1092: queue rules sets the start rule and the plan review rule of a project.
func TestQueueRules(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "SLING starts the next item after the one above passes CI. A plan that passes its review goes on to Ship.", "")
	if err := c.dispatch(context.Background(), []string{"queue", "rules", "sling", "--start", "ci"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "queue.setRules" || string(app.last(t).Args) != `{"project":"SLING","startWhen":"ciPassed"}` {
		t.Fatal(app.last(t), string(app.last(t).Args))
	}
	if !strings.Contains(out.String(), "after the one above passes CI") {
		t.Fatal(out)
	}
	if err := c.dispatch(context.Background(), []string{"queue", "rules", "--after-plan", "stop", "SLING", "--start", "done"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"afterPlan":"stop","project":"SLING","startWhen":"done"}` {
		t.Fatal(string(app.last(t).Args))
	}
	if err := c.dispatch(context.Background(), []string{"queue", "rules", "sling", "--after-plan", "ship"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"afterPlan":"ship","project":"SLING"}` {
		t.Fatal(string(app.last(t).Args))
	}
	n := app.count()
	for _, bad := range [][]string{
		{"queue", "rules", "sling"}, {"queue", "rules", "sling", "--start", "later"}, {"queue", "rules", "sling", "--start", ""},
		{"queue", "rules", "sling", "--after-plan", "maybe"}, {"queue", "rules", "sling", "--after-plan", ""}, {"queue", "rules"},
		{"queue", "rules", "SLING", "OTHER"}, {"queue", "rules", "s-l-i-n-g", "--start", "slot"},
	} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
	// The app refuses an agent call.
	answerWith(app, wire.AppCallNotAllowed, "An agent cannot run queue.setRules. Ask the user to run it.", "")
	err := c.dispatch(context.Background(), []string{"queue", "rules", "sling", "--start", "slot", "--harness", "claude", "--session", "s1"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "An agent cannot run") || app.last(t).Agent != "claude s1" {
		t.Fatal(err, app.last(t))
	}
}

func TestPlanAcceptDrop(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "The plan change is applied.", "")
	if err := c.dispatch(context.Background(), []string{"plan", "accept", "s1", "--drop", "1, 3"}); err != nil {
		t.Fatal(err)
	}
	drop, _ := app.args(t)["drop"].([]any)
	if app.last(t).Action != "plan.accept" || app.args(t)["id"] != "s1" || len(drop) != 2 || drop[0] != float64(1) || drop[1] != float64(3) {
		t.Fatal(app.last(t), app.args(t))
	}
	if err := c.dispatch(context.Background(), []string{"plan", "accept", "s1"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := app.args(t)["drop"]; ok {
		t.Fatal(app.args(t))
	}
	if err := c.dispatch(context.Background(), []string{"plan", "dismiss", "s1"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "plan.dismiss" || app.args(t)["id"] != "s1" {
		t.Fatal(app.last(t))
	}
	n := app.count()
	for _, bad := range [][]string{{"plan", "accept"}, {"plan", "accept", "s1", "--drop", "a"}, {"plan", "accept", "s1", "--drop", "-1"}, {"plan", "dismiss"}} {
		if err := c.dispatch(context.Background(), bad); exitCode(err) != 2 {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestPlanLs(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "1 open plan change.", `{"plans":[{"id":"s1","project":"SLING","title":"Plan change for SLING","overlaps":"lower the overlaps from 3 to 0",
		"lines":[{"index":0,"kind":"order","key":"SLING-3","text":"Move SLING-3 to the start.","reason":"Same area as SLING-1."},
		{"index":1,"kind":"area","key":"SLING-2","text":"Add area api on SLING-2.","reason":"Touches api."}]}]}`)
	if err := c.dispatch(context.Background(), []string{"plan", "ls"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "plan.list" {
		t.Fatal(app.last(t))
	}
	for _, want := range []string{"s1  SLING  Plan change for SLING (lower the overlaps from 3 to 0)", "  0  Move SLING-3 to the start.", "  1  Add area api"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no %q in %q", want, out)
		}
	}
	// --json prints the raw result.
	c2, out2, _ := testCLI(t, "")
	app2 := appDaemon(t, c2)
	answerWith(app2, wire.AppCallOK, "0 open plan changes.", `{"plans":[]}`)
	if err := c2.dispatch(context.Background(), []string{"plan", "ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2.String(), `"plans"`) {
		t.Fatal(out2)
	}
}
