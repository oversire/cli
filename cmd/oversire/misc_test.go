package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreapp "github.com/oversire/cli/internal/core/app"
)

// runMisc runs the command against a fake app that answers ok. It gives the last call, its args as JSON, the output and the error.
func runMisc(t *testing.T, data string, args ...string) (call appCall, argJSON, out string, err error) {
	t.Helper()
	c, o, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "Done.", data)
	err = c.dispatch(context.Background(), args)
	if app.count() > 0 {
		call = app.last(t)
	}
	return call, string(call.Args), o.String(), err
}

func TestItemContext(t *testing.T) {
	call, args, out, err := runMisc(t, `{"key":"ACME-1","notes":[]}`, "item", "context", "acme-1")
	if err != nil || call.Action != "work.context" || args != `{"key":"ACME-1"}` {
		t.Fatal(err, call.Action, args)
	}
	if !strings.HasPrefix(out, "Done.\n") || !strings.Contains(out, `"key": "ACME-1"`) {
		t.Fatalf("%q", out)
	}
	if _, _, _, err := runMisc(t, ``, "item", "context"); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestItemFavorite(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"", `{"key":"ACME-2","on":true}`},
		{"--off", `{"key":"ACME-2","on":false}`},
	} {
		argv := append([]string{"item", "favorite", "ACME-2"}, strings.Fields(tc.args)...)
		call, args, _, err := runMisc(t, ``, argv...)
		if err != nil || call.Action != "item.favorite" || args != tc.want {
			t.Fatal(err, call.Action, args)
		}
	}
}

func TestItemReadEpicCloseSubItems(t *testing.T) {
	for _, tc := range []struct {
		argv         []string
		action, want string
	}{
		{[]string{"item", "read", "ACME-3"}, "item.markRead", `{"key":"ACME-3"}`},
		{[]string{"item", "epic", "ACME-3", "Invoicing"}, "item.setEpic", `{"epic":"Invoicing","key":"ACME-3"}`},
		{[]string{"item", "epic", "ACME-3", "none"}, "item.setEpic", `{"epic":"none","key":"ACME-3"}`},
		{[]string{"item", "close-sub-items", "ACME-3"}, "item.closeSubItems", `{"key":"ACME-3"}`},
		{[]string{"item", "close-sub-items", "ACME-3", "--only", "acme-4", "--only", "ACME-5"}, "item.closeSubItems", `{"key":"ACME-3","keys":["ACME-4","ACME-5"]}`},
	} {
		call, args, _, err := runMisc(t, ``, tc.argv...)
		if err != nil || call.Action != tc.action || args != tc.want {
			t.Fatal(tc.argv, err, call.Action, args)
		}
	}
	for _, argv := range [][]string{{"item", "read"}, {"item", "epic", "ACME-3"}, {"item", "close-sub-items", "ACME-3", "extra"}} {
		if call, _, _, err := runMisc(t, ``, argv...); exitCode(err) != 2 || call.Action != "" {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

func TestIntakeTriageAll(t *testing.T) {
	call, args, _, err := runMisc(t, ``, "intake", "triage-all", "acme")
	if err != nil || call.Action != "intake.triageAll" || args != `{"project":"ACME"}` {
		t.Fatal(err, call.Action, args)
	}
	if call, args, _, err = runMisc(t, ``, "intake", "triage-all", "--project", "acme"); err != nil || args != `{"project":"ACME"}` {
		t.Fatal(err, call.Action, args)
	}
	for _, argv := range [][]string{{"intake", "triage-all"}, {"intake", "triage-all", "ACME", "--project", "OTHER"}, {"intake", "triage-all", "a", "b"}} {
		if call, _, _, err := runMisc(t, ``, argv...); exitCode(err) != 2 || call.Action != "" {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

func TestIntakeEnhance(t *testing.T) {
	call, args, _, err := runMisc(t, ``, "intake", "enhance", "acme-7")
	if err != nil || call.Action != "enhance.start" || args != `{"item":"ACME-7","project":"ACME"}` {
		t.Fatal(err, call.Action, args)
	}
	if call, args, _, err = runMisc(t, ``, "intake", "enhance", "i1", "--project", "acme"); err != nil || args != `{"item":"i1","project":"ACME"}` {
		t.Fatal(err, call.Action, args)
	}
	for _, argv := range [][]string{{"intake", "enhance"}, {"intake", "enhance", "i1"}, {"intake", "enhance", "ACME-7", "--comment-file", "-"}} {
		if call, _, _, err := runMisc(t, ``, argv...); exitCode(err) != 2 || call.Action != "" {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

func TestIntakeDeleteHumanOnly(t *testing.T) {
	call, args, _, err := runMisc(t, ``, "intake", "delete", "ACME-7")
	if err != nil || call.Action != "intake.delete" || args != `{"id":"ACME-7","project":"ACME"}` {
		t.Fatal(err, call.Action, args)
	}
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallNotAllowed, "An agent cannot run intake.delete. Ask the user to run it.", "")
	err = c.dispatch(context.Background(), []string{"intake", "delete", "ACME-7"})
	if e, ok := err.(*exitError); !ok || e.code != 1 || !strings.Contains(err.Error(), "An agent cannot run") {
		t.Fatal(err)
	}
	if _, _, _, err := runMisc(t, ``, "intake", "delete", "ACME-7", "--comment-file", "-"); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestPeopleShow(t *testing.T) {
	data := `{"id":"u1","name":"Ann Lee","login":"ann","email":"ann@example.com","sources":["plane:acme","github:acme"],"machines":["mbp"]}`
	call, args, out, err := runMisc(t, data, "people", "show", "u1")
	if err != nil || call.Action != "people.get" || args != `{"id":"u1"}` {
		t.Fatal(err, call.Action, args)
	}
	for _, want := range []string{"Done.", "ann@example.com", "plane:acme,github:acme", "mbp"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	if _, _, _, err := runMisc(t, ``, "people", "show"); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestProjectSettingsPatch(t *testing.T) {
	dir := t.TempDir()
	desc := filepath.Join(dir, "d.md")
	patch := filepath.Join(dir, "p.json")
	_ = os.WriteFile(desc, []byte("New text.\n"), 0o644)
	_ = os.WriteFile(patch, []byte(`{"visibility":"private","name":"Old"}`), 0o644)
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"--name", "Acme"}, `{"patch":{"name":"Acme"},"project":"ACME"}`},
		{[]string{"--description-file", desc, "--lead", "u1", "--default-assignee", "none"},
			`{"patch":{"defaultAssignee":null,"description":"New text.\n","lead":"u1"},"project":"ACME"}`},
		{[]string{"--lead", "none"}, `{"patch":{"lead":null},"project":"ACME"}`},
		{[]string{"--patch-file", patch, "--name", "Acme"}, `{"patch":{"name":"Acme","visibility":"private"},"project":"ACME"}`},
	} {
		call, args, _, err := runMisc(t, ``, append([]string{"project", "settings", "acme"}, tc.argv...)...)
		if err != nil || call.Action != "project.updateSettings" || args != tc.want {
			t.Fatal(tc.argv, err, call.Action, args)
		}
	}
	call, args, _, err := runMisc(t, ``, "project", "settings", "--project", "acme", "--name", "X")
	if err != nil || call.Action != "project.updateSettings" || !strings.Contains(args, `"project":"ACME"`) {
		t.Fatal(err, args)
	}
	call, args, _, err = runMisc(t, ``, "project", "settings", "acme")
	if err != nil || call.Action != "project.trackerSettings" || args != `{"project":"ACME"}` {
		t.Fatal(err, call.Action, args)
	}
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte(`[1]`), 0o644)
	for _, argv := range [][]string{
		{"project", "settings", "acme", "--name", " "},
		{"project", "settings", "acme", "--lead", ""},
		{"project", "settings", "acme", "--patch-file", bad},
		{"project", "settings", "acme", "--patch-file", "-", "--description-file", "-"},
		{"project", "settings", "--name", "X"},
	} {
		if call, _, _, err := runMisc(t, ``, argv...); exitCode(err) != 2 || call.Action != "" {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

// A command with two bad flags always names the same one.
func TestTwoBadFlagsGiveOneError(t *testing.T) {
	c, _, _ := testCLI(t, "")
	appDaemon(t, c)
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"project", "settings", "acme", "--lead", "", "--default-assignee", ""}, "give a person id or none to --lead"},
		{[]string{"intake", "edit", "ACME-7", "--blocks", "bad one", "--relates-to", "bad two"}, "bad one"},
		{[]string{"item", "time", "ACME-7", "--since", "soon", "--until", "late"}, "soon"},
	} {
		// The order of a Go map is random, thus one call is not enough.
		for range 20 {
			if err := c.dispatch(context.Background(), tc.argv); exitCode(err) != 2 || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v: %v", tc.argv, err)
			}
		}
	}
}

func TestInsights(t *testing.T) {
	data := `{"runs":{"failing":2,"running":1,"passRate7d":0.875},"prs":{"open":4,"reviewsWaiting":1},
		"items":{"mineInProgress":3,"mineNotStarted":2,"closedThisWeek":5},"merged":{"thisWeek":null},
		"sessions":{"open":2,"working":1,"hoursThisWeek":4.5}}`
	call, args, out, err := runMisc(t, data, "insights")
	if err != nil || call.Action != "insights.summary" || args != `{}` {
		t.Fatal(err, call.Action, args)
	}
	out = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"Runs failing 2", "88%", "PRs open 4", "PRs merged this week -", "Session hours this week 4.5"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	_, _, out, err = runMisc(t, data, "insights", "--json")
	var res coreapp.AppCallResult
	if err != nil || json.Unmarshal([]byte(out), &res) != nil || !strings.Contains(string(res.Data), "passRate7d") {
		t.Fatal(err, out)
	}
	if _, _, _, err := runMisc(t, ``, "insights", "x"); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestAreaScan(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"area", "scan"}, `{}`},
		{[]string{"area", "scan", "acme"}, `{"project":"ACME"}`},
	} {
		call, args, _, err := runMisc(t, ``, tc.argv...)
		if err != nil || call.Action != "area.scan" || args != tc.want {
			t.Error(tc.argv, err, call.Action, args)
		}
	}
	if _, _, _, err := runMisc(t, ``, "area"); exitCode(err) != 2 {
		t.Fatal(err)
	}
}
