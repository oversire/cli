package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/wire"
)

func init() {
	coverAction("cloud.status", "cloud status")
	coverAction("cloud.login", "cloud login")
	coverAction("cloud.logout", "cloud logout")
	coverAction("cloud.setEnabled", "cloud on")
}

const loginAnswer = `{"url":"https://c.example","device":"0A1B2C3D4E5F6071","role":"client"}`

func cloudCLI(t *testing.T, stdin string) (*cli, *bytes.Buffer, *bytes.Buffer, *fakeApp) {
	t.Helper()
	c, out, _ := testCLI(t, stdin)
	errOut := &bytes.Buffer{}
	c.errOut = errOut
	return c, out, errOut, appDaemon(t, c)
}

func TestCloudLoginStdin(t *testing.T) {
	c, out, _, app := cloudCLI(t, "ABCD-EFGH\n")
	answerWith(app, wire.AppCallOK, "Connected to the cloud at https://c.example as device 0A1B2C3D4E5F6071 (client).", loginAnswer)
	if err := c.dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example"}); err != nil {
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
	answerWith(app, wire.AppCallOK, "Connected.", loginAnswer)
	if err := c.dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example", "--json"}); err != nil {
		t.Fatal(err)
	}
	var res wire.AppCallResult
	var got wire.CloudLoginResult
	if json.Unmarshal(out.Bytes(), &res) != nil || json.Unmarshal(res.Data, &got) != nil || got.Device != "0A1B2C3D4E5F6071" || strings.Contains(out.String(), "ABCD-EFGH") {
		t.Fatalf("out %q", out)
	}
}

func TestCloudLoginURLFromStatus(t *testing.T) {
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	app.answer = func(call wire.AppCall) wire.AppCallResult {
		data := `{}`
		if call.Action == "cloud.status" {
			data = `{"url":"https://hub.example.com/"}`
		}
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "ok.", Data: json.RawMessage(data)}
	}
	if err := c.dispatch(context.Background(), []string{"cloud", "login"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 2 || app.last(t).Action != "cloud.login" || string(app.last(t).Args) != `{"credential":"ABCD-EFGH"}` {
		t.Fatal(app.count(), string(app.last(t).Args))
	}
}

func TestCloudLoginNoURL(t *testing.T) {
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	answerWith(app, wire.AppCallOK, "ok.", `{"enabled":false,"connected":false,"state":"off"}`)
	err := c.dispatch(context.Background(), []string{"cloud", "login"})
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "Give --url") {
		t.Fatal(err)
	}
	if app.count() != 1 {
		t.Fatal("the CLI must not send the code")
	}
}

func TestCloudLoginOpen(t *testing.T) {
	var opened []string
	old := openBrowser
	openBrowser = func(_ context.Context, url string) error { opened = append(opened, url); return nil }
	t.Cleanup(func() { openBrowser = old })
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	answerWith(app, wire.AppCallOK, "ok.", loginAnswer)
	if err := c.dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example/", "--open"}); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 1 || opened[0] != "https://c.example/console" {
		t.Fatal(opened)
	}
}

func TestCloudLoginOpenFailureContinues(t *testing.T) {
	old := openBrowser
	openBrowser = func(context.Context, string) error { return errors.New("no browser") }
	t.Cleanup(func() { openBrowser = old })
	c, _, errOut, app := cloudCLI(t, "ABCD-EFGH\n")
	answerWith(app, wire.AppCallOK, "ok.", loginAnswer)
	if err := c.dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example", "--open"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "Open https://c.example/console yourself.") || app.count() != 1 {
		t.Fatal(errOut.String(), app.count())
	}
}

func TestCloudLoginRefusesCodeArg(t *testing.T) {
	c, _, _, app := cloudCLI(t, "")
	err := c.dispatch(context.Background(), []string{"cloud", "login", "ABCD-EFGH", "--url", "https://c.example"})
	if exitCode(err) != 2 || strings.Contains(err.Error(), "ABCD-EFGH") || app.count() != 0 {
		t.Fatal(err, app.count())
	}
}

func TestCloudLoginEmptyStdin(t *testing.T) {
	c, _, _, app := cloudCLI(t, "\n")
	if err := c.dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example"}); exitCode(err) != 2 || app.count() != 0 {
		t.Fatal(err, app.count())
	}
}

func TestCloudLoginFailureShowsReason(t *testing.T) {
	c, _, _, app := cloudCLI(t, "BAD\n")
	why := "The pairing code is not valid or is too old. Get a new one in the console."
	answerWith(app, wire.AppCallFailed, why, ``)
	err := c.dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example"})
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
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s1")
	for _, args := range [][]string{{"login", "--url", "https://c.example"}, {"logout"}, {"on"}, {"off"}} {
		err := c.dispatch(context.Background(), append([]string{"cloud"}, args...))
		if exitCode(err) != 1 || !strings.HasPrefix(err.Error(), "An agent cannot run oversire cloud "+args[0]) {
			t.Fatal(args, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("the CLI called the app")
	}
	answerWith(app, wire.AppCallOK, "ok.", `{}`)
	if err := c.dispatch(context.Background(), []string{"cloud", "status"}); err != nil {
		t.Fatal(err)
	}
}

func TestCloudAppRefusesAnAgentCall(t *testing.T) {
	c, _, _, app := cloudCLI(t, "")
	answerWith(app, wire.AppCallNotAllowed, "Only a person changes the cloud connection. Ask the user to run it.", ``)
	err := c.dispatch(context.Background(), []string{"cloud", "logout"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Only a person") {
		t.Fatal(err)
	}
}

func TestCloudLogout(t *testing.T) {
	c, out, _, app := cloudCLI(t, "")
	answerWith(app, wire.AppCallOK, "Disconnected from the cloud. This Mac polls.", ``)
	if err := c.dispatch(context.Background(), []string{"cloud", "logout"}); err != nil {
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
		if err := c.dispatch(context.Background(), []string{"cloud", tc.word}); err != nil {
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
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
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
	c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("OVERSIRE_SESSION", "")
	for _, args := range [][]string{{"logout"}, {"on"}, {"off"}, {"login"}, {"login", "--url", "https://c.example"}} {
		if err := c.dispatch(context.Background(), append([]string{"cloud"}, args...)); exitCode(err) != 3 {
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
