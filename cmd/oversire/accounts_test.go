package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/agent"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	webserver "github.com/oversire/cli/internal/server"
)

// squeeze gives the lines of a table with one space between the words.
func squeeze(s string) []string {
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		lines = append(lines, strings.Join(strings.Fields(l), " "))
	}
	return lines
}

// agentAccountsRoute answers GET /v1/agent-accounts with one defined account.
func agentAccountsRoute() webserver.Route {
	page := agent.AgentAccountsPage{
		Accounts: []agent.AgentAccount{{ID: "claude:obs", Level: agent.AgentLevelWarn}},
		Defined: []agent.AgentAccountView{{
			Def:      agent.AgentAccountDef{ID: "claude:btd", Harness: "claude", Provider: "anthropic", Login: "subscription"},
			Agents:   []string{"build"},
			Observed: []string{"claude:obs"},
		}},
	}
	return webserver.Route{Pattern: "GET /v1/agent-accounts", Access: webserver.LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
		jsonReply(w, 200, page)
	}}
}

func accountsApp(t *testing.T) (*cli, *bytes.Buffer, *bytes.Buffer, *fakeApp) {
	t.Helper()
	c, out, _ := testCLI(t, "")
	errOut := &bytes.Buffer{}
	c.errOut = errOut
	app := appDaemon(t, c, agentAccountsRoute())
	app.answer = func(call appCall) coreapp.AppCallResult {
		res := coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "ok."}
		switch call.Action {
		case "vendorAccount.list":
			res.Data = json.RawMessage(`[{"id":"plane:acme","provider":"plane","displayName":"Plane","layer":"tracker","values":{"workspace":"acme"},"auth":["token"],"secret":"set","state":"ok","user":"Ada","projects":["ACME"]}]`)
		case "cloud.status":
			res.Data = json.RawMessage(`{"enabled":true,"connected":true,"state":"live","url":"https://hub.example.com","hub":{"devices":[{"name":"mbp"},{"name":"mba"}]}}`)
		}
		return res
	}
	return c, out, errOut, app
}

func TestAccountsMergesKinds(t *testing.T) {
	c, out, errOut, app := accountsApp(t)
	if err := c.dispatch(context.Background(), []string{"accounts"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"KIND ACCOUNT PROVIDER STATE DETAIL",
		"vendor plane:acme plane ok user Ada",
		"cloud cloud:hub.example.com cloud live live updates on, 2 devices",
		"agent claude:btd anthropic warn claude subscription secret none agents build",
	}
	if got := squeeze(out.String()); !reflect.DeepEqual(got, want) || errOut.Len() != 0 {
		t.Fatalf("got\n%s\nerr %q", out, errOut)
	}
	var actions []string
	for _, call := range app.calls {
		actions = append(actions, call.Action)
	}
	if strings.Join(actions, ",") != "vendorAccount.list,cloud.status" {
		t.Fatal(actions)
	}
}

func TestAccountsLoggedOutCloud(t *testing.T) {
	c, out, _, app := accountsApp(t)
	inner := app.answer
	app.answer = func(call appCall) coreapp.AppCallResult {
		if call.Action == "cloud.status" {
			return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "ok.", Data: json.RawMessage(`{"enabled":false,"connected":false,"state":"off"}`)}
		}
		return inner(call)
	}
	if err := c.dispatch(context.Background(), []string{"accounts"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(squeeze(out.String()), "\n"), "cloud cloud cloud loggedOut run oversire cloud login") {
		t.Fatalf("got\n%s", out)
	}
}

func TestAccountsAppMissing(t *testing.T) {
	c, out, errOut, app := accountsApp(t)
	app.answer = func(call appCall) coreapp.AppCallResult {
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallFailed, Summary: "The app did not answer."}
	}
	err := c.dispatch(context.Background(), []string{"accounts"})
	if exitCode(err) != 1 {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(squeeze(out.String()), "\n"), "agent claude:btd") || strings.Contains(out.String(), "plane:acme") {
		t.Fatalf("out\n%s", out)
	}
	for _, want := range []string{"The vendor accounts did not answer: The app did not answer.", "The cloud accounts did not answer: The app did not answer."} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("no %q in %q", want, errOut)
		}
	}
}

func TestAccountsAgentRouteMissing(t *testing.T) {
	c, out, _ := testCLI(t, "")
	errOut := &bytes.Buffer{}
	c.errOut = errOut
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "ok.", `[]`)
	err := c.dispatch(context.Background(), []string{"accounts", "--json"})
	if exitCode(err) != 1 {
		t.Fatal(err)
	}
	var got struct {
		Accounts []accountRow
		Errors   map[string]string
	}
	if json.Unmarshal(out.Bytes(), &got) != nil || got.Errors["agent"] == "" || got.Errors["vendor"] != "" {
		t.Fatalf("out %q", out)
	}
}

func TestAccountsJSON(t *testing.T) {
	c, out, _, _ := accountsApp(t)
	if err := c.dispatch(context.Background(), []string{"accounts", "--json"}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Accounts []accountRow
		Errors   map[string]string
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err, out)
	}
	if len(got.Accounts) != 3 || got.Accounts[0].Kind != "vendor" || got.Accounts[1].Kind != "cloud" || got.Accounts[2].Kind != "agent" {
		t.Fatalf("%+v", got.Accounts)
	}
	if !strings.Contains(out.String(), `"errors":{}`) {
		t.Fatalf("%q", out)
	}
}

func TestAccountsAgentMayRun(t *testing.T) {
	c, _, _, app := accountsApp(t)
	agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	if err := c.dispatch(context.Background(), []string{"accounts"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Agent != "claude s1" {
		t.Fatal(app.last(t).Agent)
	}
}

func TestAccountsNoDaemonAndUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	if err := c.dispatch(context.Background(), []string{"accounts"}); exitCode(err) != 3 {
		t.Fatal(err)
	}
	if err := c.dispatch(context.Background(), []string{"accounts", "x"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}
