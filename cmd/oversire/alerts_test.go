package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/notify/alerts"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage/usagetest"
)

const testWebhook = "https://discord.com/api/webhooks/1/x"

func (oneGroup) Info() (string, string) { return "", "" }

// alertsDaemon runs the alert actions of a signed-in home, which reports already, against a fake cloud. calls gets
// each call that changes the cloud, and the history read.
func alertsDaemon(t *testing.T, stdin string) (c *cli, out *bytes.Buffer, run *noRun, calls *[]string) {
	t.Helper()
	answers := map[string]string{
		"/v1/alerts":                         alertsFixture(t, "alerts-state", "paid.json"),
		"/v1/alerts/settings":                alertsFixture(t, "alerts-state", "paid.json"),
		"/v1/alerts/history":                 alertsFixture(t, "alert-history-page", "week.json"),
		"/v1/alerts/channels":                alertsFixture(t, "alert-channel", "active.json"),
		"/v1/alerts/channels/test":           alertsFixture(t, "alert-test-result", "ok.json"),
		"/v1/alerts/channels/ch_7f3a91/test": alertsFixture(t, "alert-test-result", "ok.json"),
		"/v1/alerts/channels/ch_7f3a91":      `{"ok":true}`,
	}
	var mu sync.Mutex
	calls = &[]string{}
	cloud := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/alerts" {
			mu.Lock()
			*calls = append(*calls, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
			mu.Unlock()
		}
		fmt.Fprint(w, answers[r.URL.Path])
	}))
	t.Cleanup(cloud.Close)
	rows := usagetest.Open(t, time.Now)
	reporter := alerts.NewReporter(alerts.ReporterConfig{Machine: "mbp", Book: alerts.NewBook(time.Now), Group: oneGroup{}, Rows: rows,
		Log: slog.New(slog.DiscardHandler)})
	reporter.SetHub(hub.NewReports("", ""), "DEV1")
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: slog.New(slog.DiscardHandler)})
	acts.Add(alerts.NewSettings(alerts.SettingsOptions{Cloud: testAccount(t, cloud.URL, cloud.Client()), Reporter: reporter,
		Now: time.Now, Name: "mbp"}).Actions()...)
	c, out, run = testCLI(t, stdin)
	appDaemon(t, c, acts.Routes()...)
	return c, out, run, calls
}

// runAlerts runs the command with stdin against alertsDaemon.
func runAlerts(t *testing.T, stdin string, args ...string) (calls []string, out string, err error) {
	t.Helper()
	c, o, run, got := alertsDaemon(t, stdin)
	err = c.dispatch(context.Background(), args)
	for _, argv := range run.calls {
		if slices.ContainsFunc(argv, func(s string) bool { return strings.Contains(s, "discord.com") }) {
			t.Errorf("the URL is in the argv of a child: %v", argv)
		}
	}
	return *got, o.String(), err
}

func alertsFixture(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(moduleRoot, "contract/fixtures", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Each command runs its action of the home daemon and prints the answer.
func TestAlerts(t *testing.T) {
	add := []string{"alerts", "channel", "add", "--kind", "discord", "--name", "Agents"}
	channelTest := `POST /v1/alerts/channels/test {"kind":"discord","url":"` + testWebhook + `"}`
	for _, tc := range []struct {
		args  []string
		stdin string
		calls []string
		want  []string // in the output
	}{
		{args: []string{"alerts", "show"}, want: []string{"Cloud alerts on: Sends through OverSire cloud", "Plan pro", "After 5 min",
			"permission, question, plan, turnQuestion", "ch_7f3a91 Agents discord active https://discord.com/api/webhooks/1316000000000000000/****",
			"paused (HTTP 404)"}},
		{args: []string{"alerts", "set", "--on", "--after", "15", "--for", "permission,plan,verifyQueue", "--text", "off"},
			calls: []string{`PUT /v1/alerts/settings {"enabled":true,"delayMin":15,"requests":["permission","plan","verifyQueue"],"includeText":false}`},
			want:  []string{"Cloud alerts saved: on, after 5 min."}},
		{args: []string{"alerts", "history", "--days", "3"}, calls: []string{"GET /v1/alerts/history?days=3"},
			want: []string{"STARTED REQUEST MACHINE ITEM STATE DETAIL", "turnQuestion mini OVERSIRE-835 waiting",
				"permission mbp oversire/cli held", "reason answered, ended by answer after 4 min"}},
		{args: add, stdin: testWebhook + "\n",
			calls: []string{`POST /v1/alerts/channels {"kind":"discord","name":"Agents","url":"` + testWebhook + `"}`},
			want:  []string{"Channel Agents added.", "ID: ch_7f3a91"}},
		{args: []string{"alerts", "channel", "test", "ch_7f3a91"}, calls: []string{"POST /v1/alerts/channels/ch_7f3a91/test"},
			want: []string{"Discord got the test message.", "HTTP status: 204"}},
		{args: []string{"alerts", "channel", "test", "--kind", "discord"}, stdin: testWebhook + "\n", calls: []string{channelTest},
			want: []string{"HTTP status: 204"}},
		{args: []string{"alerts", "channel", "remove", "ch_7f3a91"}, calls: []string{"DELETE /v1/alerts/channels/ch_7f3a91"},
			want: []string{"Channel ch_7f3a91 removed."}},
	} {
		calls, out, err := runAlerts(t, tc.stdin, tc.args...)
		if err != nil || !slices.Equal(calls, tc.calls) {
			t.Errorf("%v: %v, calls %q", tc.args, err, calls)
		}
		s := strings.Join(strings.Fields(out), " ")
		for _, want := range tc.want {
			if !strings.Contains(s, want) {
				t.Errorf("%v: no %q in %q", tc.args, want, s)
			}
		}
		if strings.Contains(out, testWebhook) {
			t.Errorf("%v: the output shows the URL", tc.args)
		}
	}
}

func TestAlertsRefuses(t *testing.T) {
	for _, tc := range []struct {
		args []string
		env  map[string]string
		code int
		want string // in the error
	}{
		{args: []string{"alerts"}, code: 2},
		{args: []string{"alerts", "frob"}, code: 2},
		{args: []string{"alerts", "channel"}, code: 2},
		{args: []string{"alerts", "set"}, code: 2},
		{args: []string{"alerts", "set", "--for", "permission,frob"}, code: 2},
		{args: []string{"alerts", "set", "--on", "--off"}, code: 2},
		{args: []string{"alerts", "set", "--after", "0"}, code: 2},
		{args: []string{"alerts", "set", "--text", "maybe"}, code: 2},
		{args: []string{"alerts", "history", "--days", "8"}, code: 2},
		{args: []string{"alerts", "channel", "add", "--kind", "discord", "--name", "Agents"}, code: 2, want: "pbpaste | oversire alerts channel add"},
		{args: []string{"alerts", "channel", "add", "--kind", "discord", "--name", "Agents", testWebhook}, code: 2, want: msgAlertsURLArg},
		{args: []string{"alerts", "channel", "add", "--kind", "discord", "--name", testWebhook}, code: 2, want: msgAlertsURLArg},
		{args: []string{"alerts", "channel", "add", "--kind", "discord", "--url=" + testWebhook}, code: 2, want: msgAlertsURLArg},
		{args: []string{"alerts", "channel", "test", testWebhook}, code: 2, want: msgAlertsURLArg},
		{args: []string{"alerts", "channel", "test"}, code: 2},
		{args: []string{"alerts", "channel", "test", "ch_1", "--kind", "discord"}, code: 2},
		{args: []string{"alerts", "channel", "test", "ch_1", "ch_2"}, code: 2},
		{args: []string{"alerts", "channel", "remove"}, code: 2},
		{args: []string{"alerts", "channel", "remove", "ch_1"}, env: map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, code: 1,
			want: "An agent cannot run alerts.channelRemove."},
	} {
		c, _, _, calls := alertsDaemon(t, "")
		agentEnv(c, tc.env)
		err := c.dispatch(context.Background(), tc.args)
		if exitCode(err) != tc.code || !strings.Contains(err.Error(), tc.want) || len(*calls) != 0 {
			t.Errorf("%v: %v, calls %q", tc.args, err, *calls)
		}
		if err != nil && tc.want != "" && strings.Contains(err.Error(), testWebhook) {
			t.Errorf("%v: the error shows the URL", tc.args)
		}
	}
}
