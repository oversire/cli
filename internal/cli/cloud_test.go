package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/server/servertest"

	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/vendors"
)

const loginAnswer = `{"url":"https://c.example","device":"0A1B2C3D4E5F6071","role":"client"}`

func cloudCLI(t *testing.T, stdin string) (*CLI, *bytes.Buffer, *bytes.Buffer, *fakeApp) {
	t.Helper()
	c, out, _ := testCLI(t, stdin)
	errOut := &bytes.Buffer{}
	c.errOut = errOut
	return c, out, errOut, appDaemon(t, c)
}

func TestCloudLoginStdin(t *testing.T) {
	c, out, _, app := cloudCLI(t, "ABCD-EFGH\n")
	answerWith(app, coreapp.AppCallOK, "Connected to the cloud at https://c.example as device 0A1B2C3D4E5F6071 (client).", loginAnswer)
	if err := c.Dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "cloud.login" || string(call.Args) != `{"credential":"ABCD-EFGH","url":"https://c.example"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if strings.Contains(out.String(), "ABCD-EFGH") || !strings.Contains(out.String(), "Connected to the cloud") {
		t.Fatalf("out %q", out)
	}
}

func TestCloudLoginJSONHasNoCode(t *testing.T) {
	c, out, _, app := cloudCLI(t, "ABCD-EFGH\n")
	answerWith(app, coreapp.AppCallOK, "Connected.", loginAnswer)
	if err := c.Dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example", "--json"}); err != nil {
		t.Fatal(err)
	}
	var res coreapp.AppCallResult
	var got vendors.CloudLoginResult
	if json.Unmarshal(out.Bytes(), &res) != nil || json.Unmarshal(res.Data, &got) != nil || got.Device != "0A1B2C3D4E5F6071" || strings.Contains(out.String(), "ABCD-EFGH") {
		t.Fatalf("out %q", out)
	}
}

func TestCloudLoginURLFromStatus(t *testing.T) {
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	app.answer = func(call appCall) coreapp.AppCallResult {
		data := `{}`
		if call.Action == "cloud.status" {
			data = `{"url":"https://hub.example.com/"}`
		}
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "ok.", Data: json.RawMessage(data)}
	}
	if err := c.Dispatch(context.Background(), []string{"cloud", "login"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 2 || app.last(t).Action != "cloud.login" || string(app.last(t).Args) != `{"credential":"ABCD-EFGH"}` {
		t.Fatal(app.count(), string(app.last(t).Args))
	}
}

func TestCloudLoginNoURL(t *testing.T) {
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	answerWith(app, coreapp.AppCallOK, "ok.", `{"enabled":false,"connected":false,"state":"off"}`)
	err := c.Dispatch(context.Background(), []string{"cloud", "login"})
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "Give --url") {
		t.Fatal(err)
	}
	if app.count() != 1 {
		t.Fatal("the CLI must not send the code")
	}
}

func TestCloudLoginOpen(t *testing.T) {
	var opened []string
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	c.browse = func(url string) error { opened = append(opened, url); return nil }
	answerWith(app, coreapp.AppCallOK, "ok.", loginAnswer)
	if err := c.Dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example/", "--open"}); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 1 || opened[0] != "https://c.example/console" {
		t.Fatal(opened)
	}
}

func TestCloudLoginOpenFailureContinues(t *testing.T) {
	c, _, errOut, app := cloudCLI(t, "ABCD-EFGH\n")
	c.browse = func(string) error { return errors.New("no browser") }
	answerWith(app, coreapp.AppCallOK, "ok.", loginAnswer)
	if err := c.Dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example", "--open"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "Open https://c.example/console yourself.") || app.count() != 1 {
		t.Fatal(errOut.String(), app.count())
	}
}

func TestCloudLoginRefusesCodeArg(t *testing.T) {
	c, _, _, app := cloudCLI(t, "")
	err := c.Dispatch(context.Background(), []string{"cloud", "login", "ABCD-EFGH", "--url", "https://c.example"})
	if exitCode(err) != 2 || strings.Contains(err.Error(), "ABCD-EFGH") || app.count() != 0 {
		t.Fatal(err, app.count())
	}
}

func TestCloudLoginEmptyStdin(t *testing.T) {
	c, _, _, app := cloudCLI(t, "\n")
	if err := c.Dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example"}); exitCode(err) != 2 || app.count() != 0 {
		t.Fatal(err, app.count())
	}
}

func TestCloudLoginFailureShowsReason(t *testing.T) {
	c, _, _, app := cloudCLI(t, "BAD\n")
	why := "The pairing code is not valid or is too old. Get a new one in the console."
	answerWith(app, coreapp.AppCallFailed, why, ``)
	err := c.Dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example"})
	if exitCode(err) != 1 || err.Error() != why {
		t.Fatal(err)
	}
}

func TestIsTimeout(t *testing.T) {
	if !isTimeout(fmt.Errorf("call: %w", context.DeadlineExceeded)) || isTimeout(errors.New("x")) {
		t.Fatal("isTimeout")
	}
	if !isTimeout(&net.DNSError{IsTimeout: true}) {
		t.Fatal("net timeout")
	}
}

func TestCloudAgentRefused(t *testing.T) {
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	for _, args := range [][]string{{"login", "--url", "https://c.example"}, {"logout"}, {"on"}, {"off"}} {
		err := c.Dispatch(context.Background(), append([]string{"cloud"}, args...))
		if exitCode(err) != 1 || !strings.HasPrefix(err.Error(), "An agent cannot run oversire cloud "+args[0]) {
			t.Fatal(args, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("the CLI called the app")
	}
	answerWith(app, coreapp.AppCallOK, "ok.", `{}`)
	if err := c.Dispatch(context.Background(), []string{"cloud", "status"}); err != nil {
		t.Fatal(err)
	}
}

func TestCloudAppRefusesAnAgentCall(t *testing.T) {
	c, _, _, app := cloudCLI(t, "")
	answerWith(app, coreapp.AppCallNotAllowed, "Only a person changes the cloud connection. Ask the user to run it.", ``)
	err := c.Dispatch(context.Background(), []string{"cloud", "logout"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Only a person") {
		t.Fatal(err)
	}
}

func TestCloudLogout(t *testing.T) {
	c, out, _, app := cloudCLI(t, "")
	answerWith(app, coreapp.AppCallOK, "Disconnected from the cloud. This Mac polls.", ``)
	if err := c.Dispatch(context.Background(), []string{"cloud", "logout"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "cloud.logout" || string(call.Args) != `{}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if out.String() != "Disconnected from the cloud. This Mac polls.\n" {
		t.Fatalf("%q", out)
	}
}

func TestCloudOnOff(t *testing.T) {
	for _, tc := range []struct{ word, want string }{{"on", `{"on":true}`}, {"off", `{"on":false}`}} {
		c, _, _, app := cloudCLI(t, "")
		if err := c.Dispatch(context.Background(), []string{"cloud", tc.word}); err != nil {
			t.Fatal(err)
		}
		if call := app.last(t); call.Action != "cloud.setEnabled" || string(call.Args) != tc.want {
			t.Fatal(call.Action, string(call.Args))
		}
	}
}

func TestCloudUsage(t *testing.T) {
	c, _, _, app := cloudCLI(t, "")
	for _, args := range [][]string{{"cloud", "logout", "x"}, {"cloud", "on", "x"}, {"cloud", "login", "--bad"}} {
		if err := c.Dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("an app call")
	}
}

func TestCloudNoDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "ABCD-EFGH\n")
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	for _, args := range [][]string{{"logout"}, {"on"}, {"off"}, {"login"}, {"login", "--url", "https://c.example"}} {
		if err := c.Dispatch(context.Background(), append([]string{"cloud"}, args...)); exitCode(err) != 3 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestCloudStatus(t *testing.T) {
	data := `{"enabled":true,"connected":true,"state":"live","url":"https://hub.example.com",
		"hub":{"version":"1.2","events":10,"retentionHours":48,"rowsWrittenToday":3,"devices":[{"name":"mbp","connected":true,"lag":0}]},
		"credits":{"plan":"pro","balanceUSD":1.5},"runners":[{"device":"mba","online":true,"version":"0.4"}],"orders":{"done":2,"queued":1}}`
	call, args, out, err := runMisc(t, data, "cloud", "status")
	if err != nil || call.Action != "cloud.status" || args != `{}` {
		t.Fatal(err, call.Action, args)
	}
	out = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"State live", "https://hub.example.com", "Device mbp, connected yes, lag 0", "pro, $1.50", "Runner mba, online yes, 0.4", "done 2, queued 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	for _, argv := range [][]string{{"cloud"}, {"cloud", "frob"}, {"cloud", "status", "x"}} {
		if _, _, _, err := runMisc(t, ``, argv...); exitCode(err) != 2 {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

// testAccount is a sign-in that the app gave: the hub, the device A and its token.
func testAccount(t *testing.T, hubURL string, client *http.Client) *vendors.Cloud {
	t.Helper()
	return servertest.Account(t, TestAdapters.HubCaller(client), hubURL)
}

// The commands run the actions of the home daemon, with no app.
func TestCloudCommandsOfTheDaemon(t *testing.T) {
	cloud := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/whoami":
			fmt.Fprint(w, `{"deviceId":"A","hookRoute":"r1"}`)
		case "/v1/health", "/v1/webhook-secret", "/v1/config", "/v1/hooks/acme/app":
			fmt.Fprint(w, `{}`)
		case "/v1/pairing":
			fmt.Fprint(w, `{"code":"RUNNER99"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(cloud.Close)
	var paired map[string]string
	runnerHub := fakePair(t, "runner", &paired)
	c, out, _ := testCLI(t, "ABCD-EFGH\n")
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: slog.New(slog.DiscardHandler)})
	account := testAccount(t, cloud.URL, cloud.Client())
	acts.Add(webserver.CloudActions(account)...)
	acts.Add(webserver.HookActions(account, vendors.NewHooks(vendors.HooksOptions{Cloud: account, Vendors: oneHost{TestAdapters.CodeHost()}, Now: time.Now,
		Owns: func() bool { return true }, Unset: func() bool { return false }, Log: slog.New(slog.DiscardHandler),
		Plan: func() (vendors.HookPlan, bool) { return vendors.HookPlan{Repos: []string{"acme/app"}}, true }}))...)
	app := appDaemon(t, c, acts.Routes()...)
	agent := map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}
	for _, tc := range []struct {
		args []string
		env  map[string]string
		want string // in the output, else in the error
	}{
		{args: []string{"cloud", "status"}, want: "State      live"},
		{args: []string{"cloud", "status", "--json"}, want: `"signedIn": true`},
		{args: []string{"cloud", "off"}, want: "Live updates are off."},
		{args: []string{"cloud", "on"}, want: "Live updates are on."},
		{args: []string{"cloud", "login", "--url", cloud.URL}, want: "connected to the cloud at " + cloud.URL + " already"},
		{args: []string{"hub", "pair", "--account"}, env: agent, want: "An agent cannot run cloud.runnerCode."},
		{args: []string{"hub", "pair", "--account", "--hub", runnerHub.URL, "--name", "mini"}, want: "Paired as mini (device DEV1)."},
		{args: []string{"cloud", "hooks"}, env: agent, want: "acme/app  github  error  No hook"},
		{args: []string{"cloud", "hooks", "repair"}, env: agent, want: "An agent cannot run oversire cloud hooks repair."},
		{args: []string{"cloud", "hooks", "repair", "acme/app"}, want: "1 of 1 webhooks are in place."},
		{args: []string{"cloud", "retention", "48"}, env: agent, want: "The cloud keeps events for 48 h."},
		{args: []string{"cloud", "retention", "soon"}, want: "oversire cloud retention HOURS"},
		{args: []string{"cloud", "logout"}, want: "Disconnected from the cloud. This Mac polls."},
	} {
		out.Reset()
		agentEnv(c, tc.env)
		got := ""
		if err := c.Dispatch(context.Background(), tc.args); err != nil {
			got = err.Error()
		}
		if got += out.String(); !strings.Contains(got, tc.want) {
			t.Errorf("%v: %q lacks %q", tc.args, got, tc.want)
		}
	}
	if paired["code"] != "runner99" || app.count() != 0 {
		t.Error(paired, app.count())
	}
	// A command from another machine reads and sets, but it does not repair.
	for id, want := range map[string]string{
		"cloud.hooks":        "This Mac is not connected to the cloud.", // the sign-out of the last row
		"cloud.repairHooks":  "cloud.repairHooks runs only from a CLI on mbp.",
		"cloud.setRetention": "This Mac is not connected to the cloud.",
	} {
		res, err := acts.Command(context.Background(), event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mba"}, id, coreapp.ActionRequest{Args: json.RawMessage(`{"hours":1}`)})
		if err != nil || !strings.HasPrefix(res.Summary, want) {
			t.Error(id, res.Summary, err)
		}
	}
}

// oneHost gives one code host for each account.
type oneHost struct{ host vendors.Adapter }

func (oneHost) Accounts() []vendors.AccountID         { return nil }
func (oneHost) Layer(vendors.AccountID) vendors.Layer { return vendors.LayerCodeHost }
func (h oneHost) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return h.host, nil
}
