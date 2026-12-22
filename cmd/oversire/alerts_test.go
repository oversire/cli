package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverAction("alerts.show", "alerts show")
	coverAction("alerts.history", "alerts history")
	coverAction("alerts.set", "alerts set")
	coverAction("alerts.channelAdd", "alerts channel add")
	coverAction("alerts.channelTest", "alerts channel test")
	coverAction("alerts.channelRemove", "alerts channel remove")
}

const testWebhook = "https://discord.com/api/webhooks/1/x"

// runAlerts runs the command with stdin against a fake app that answers ok with data.
func runAlerts(t *testing.T, stdin, data string, args ...string) (app *fakeApp, out string, err error) {
	t.Helper()
	c, o, run := testCLI(t, stdin)
	app = appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Done.", data)
	err = c.dispatch(context.Background(), args)
	for _, argv := range run.calls {
		if slices.ContainsFunc(argv, func(s string) bool { return strings.Contains(s, "discord.com") }) {
			t.Errorf("the URL is in the argv of a child: %v", argv)
		}
	}
	return app, o.String(), err
}

func alertsFixture(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(moduleRoot, "contract/fixtures", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAlertsShowPrintsTheState(t *testing.T) {
	var o map[string]any
	if err := json.Unmarshal([]byte(alertsFixture(t, "alerts-state", "paid.json")), &o); err != nil {
		t.Fatal(err)
	}
	o["statusLine"] = "On. Reporter mbp, 1 min ago."
	data, _ := json.Marshal(o)
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Cloud alerts on: On. Reporter mbp, 1 min ago.", string(data))
	if err := c.dispatch(context.Background(), []string{"alerts", "show"}); err != nil {
		t.Fatal(err)
	}
	if a := app.last(t); a.Action != "alerts.show" || string(a.Args) != `{}` {
		t.Fatal(a.Action, string(a.Args))
	}
	s := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{"Cloud alerts on: On. Reporter mbp", "Plan pro", "After 5 min", "permission, question, plan, turnQuestion",
		"ch_7f3a91 Agents discord active https://discord.com/api/webhooks/1316000000000000000/****", "paused (HTTP 404)"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %q", want, s)
		}
	}
}

func TestAlertsSetBuildsThePatch(t *testing.T) {
	app, _, err := runAlerts(t, "", alertsFixture(t, "alerts-state", "paid.json"),
		"alerts", "set", "--on", "--after", "15", "--for", "permission,plan,verifyQueue", "--text", "off")
	if err != nil {
		t.Fatal(err)
	}
	if a := app.last(t); a.Action != "alerts.set" || a.Agent != "" {
		t.Fatal(a.Action, a.Agent)
	}
	got, _ := json.Marshal(app.args(t))
	if want := `{"delayMin":15,"enabled":true,"includeText":false,"requests":["permission","plan","verifyQueue"]}`; string(got) != want {
		t.Fatalf("%s, want %s", got, want)
	}
}

func TestAlertsSetRefusesABadKind(t *testing.T) {
	for _, argv := range [][]string{
		{"alerts", "set", "--for", "permission,frob"},
		{"alerts", "set"},
		{"alerts", "set", "--on", "--off"},
		{"alerts", "set", "--after", "0"},
		{"alerts", "set", "--text", "maybe"},
	} {
		app, _, err := runAlerts(t, "", "", argv...)
		if exitCode(err) != 2 || app.count() != 0 {
			t.Errorf("%v: %v, %d calls", argv, err, app.count())
		}
	}
}

func TestAlertsChannelAddReadsTheURLFromStdin(t *testing.T) {
	app, out, err := runAlerts(t, testWebhook+"\n", alertsFixture(t, "alert-channel", "active.json"),
		"alerts", "channel", "add", "--kind", "discord", "--name", "Agents")
	if err != nil {
		t.Fatal(err)
	}
	a := app.last(t)
	if a.Action != "alerts.channelAdd" || strings.Contains(a.Command, "discord.com") {
		t.Fatal(a.Action, a.Command)
	}
	if m := app.args(t); m["url"] != testWebhook || m["kind"] != "discord" || m["name"] != "Agents" {
		t.Fatal(m)
	}
	if !strings.Contains(out, "ch_7f3a91") || strings.Contains(out, testWebhook) {
		t.Fatal(out)
	}

	app, _, err = runAlerts(t, "", "", "alerts", "channel", "add", "--kind", "discord", "--name", "Agents")
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "pbpaste | oversire alerts channel add") || app.count() != 0 {
		t.Fatal(err)
	}
}

func TestAlertsChannelAddRefusesAURLArgument(t *testing.T) {
	for _, argv := range [][]string{
		{"alerts", "channel", "add", "--kind", "discord", "--name", "Agents", testWebhook},
		{"alerts", "channel", "add", "--kind", "discord", "--name", testWebhook},
		{"alerts", "channel", "add", "--kind", "discord", "--url=" + testWebhook},
		{"alerts", "channel", "test", testWebhook},
	} {
		app, _, err := runAlerts(t, testWebhook, "", argv...)
		if exitCode(err) != 2 || !strings.Contains(err.Error(), msgAlertsURLArg) || app.count() != 0 {
			t.Errorf("%v: %v", argv[3:], err)
		}
		if err != nil && strings.Contains(err.Error(), testWebhook) {
			t.Errorf("the error shows the URL: %v", err)
		}
	}
}

func TestAlertsChannelTestWithIDOrStdin(t *testing.T) {
	ok := alertsFixture(t, "alert-test-result", "ok.json")
	app, out, err := runAlerts(t, "", ok, "alerts", "channel", "test", "ch_7f3a91")
	if err != nil || app.last(t).Action != "alerts.channelTest" || string(app.last(t).Args) != `{"id":"ch_7f3a91"}` {
		t.Fatal(err, string(app.last(t).Args))
	}
	if !strings.Contains(out, "HTTP status: 204") {
		t.Fatal(out)
	}
	app, _, err = runAlerts(t, testWebhook+"\n", ok, "alerts", "channel", "test", "--kind", "discord")
	if err != nil {
		t.Fatal(err)
	}
	if m := app.args(t); m["kind"] != "discord" || m["url"] != testWebhook || m["id"] != nil {
		t.Fatal(m)
	}
	for _, argv := range [][]string{
		{"alerts", "channel", "test"},
		{"alerts", "channel", "test", "ch_1", "--kind", "discord"},
		{"alerts", "channel", "test", "ch_1", "ch_2"},
	} {
		if app, _, err := runAlerts(t, testWebhook, "", argv...); exitCode(err) != 2 || app.count() != 0 {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

func TestAlertsChannelRemove(t *testing.T) {
	app, _, err := runAlerts(t, "", "", "alerts", "channel", "remove", "ch_7f3a91")
	if err != nil || app.last(t).Action != "alerts.channelRemove" || string(app.last(t).Args) != `{"id":"ch_7f3a91"}` {
		t.Fatal(err)
	}
	for _, argv := range [][]string{{"alerts", "channel", "remove"}, {"alerts", "channel"}, {"alerts", "frob"}, {"alerts"}} {
		if _, _, err := runAlerts(t, "", "", argv...); exitCode(err) != 2 {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

func TestAlertsHumanOnlyFromAnAgent(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call wire.AppCall) wire.AppCallResult {
		if call.Agent != "" {
			return wire.AppCallResult{ID: call.ID, Status: wire.AppCallNotAllowed, Summary: "A human must run alerts.set."}
		}
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "ok."}
	}
	err := c.dispatch(context.Background(), []string{"alerts", "set", "--off", "--harness", "claude", "--session", "s1"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "A human must run") {
		t.Fatal(err)
	}
	if a := app.last(t); a.Agent != "claude s1" {
		t.Fatal(a.Agent)
	}
}

func TestAlertsHistoryPrintsTheResults(t *testing.T) {
	app, out, err := runAlerts(t, "", alertsFixture(t, "alert-history-page", "week.json"), "alerts", "history", "--days", "3")
	if err != nil {
		t.Fatal(err)
	}
	if a := app.last(t); a.Action != "alerts.history" || string(a.Args) != `{"days":3}` {
		t.Fatal(a.Action, string(a.Args))
	}
	s := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"STARTED REQUEST MACHINE ITEM STATE DETAIL", "turnQuestion mini OVERSIRE-835 waiting",
		"permission mbp oversire/cli held", "reason answered, ended by answer after 4 min"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %q", want, s)
		}
	}
	if _, _, err := runAlerts(t, "", "", "alerts", "history", "--days", "8"); exitCode(err) != 2 {
		t.Fatal(err)
	}
}
