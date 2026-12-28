package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
)

const accountRows = `[
 {"id":"plane:acme","provider":"plane","displayName":"Plane","layer":"tracker","values":{"workspace":"acme","host":"https://plane.example.com"},"auth":["token"],"secret":"set","state":"ok","user":"Ada","projects":["ACME","OPS"]},
 {"id":"bigtimer:bt.example.com","provider":"bigtimer","displayName":"Big Timer","layer":"tracker","values":{"server":"https://bt.example.com"},"auth":["token"],"secret":"missing","state":"failed","error":"The token is not valid","projects":[],"live":"off"}
]`

func accountCLI(t *testing.T, stdin string) (*cli, *bytes.Buffer, *fakeApp) {
	t.Helper()
	c, out, _ := testCLI(t, stdin)
	c.errOut = &bytes.Buffer{}
	return c, out, appDaemon(t, c)
}

func TestVendorAccountLs(t *testing.T) {
	c, out, app := accountCLI(t, "")
	answerWith(app, coreapp.AppCallOK, "2 vendor accounts.", accountRows)
	if err := c.dispatch(context.Background(), []string{"vendor", "account", "ls"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "vendorAccount.list" {
		t.Fatal(app.last(t))
	}
	want := `2 vendor accounts.
ACCOUNT                  PROVIDER  STATE   USER  PROJECTS  DETAIL
plane:acme               plane     ok      Ada   ACME,OPS  host=https://plane.example.com
bigtimer:bt.example.com  bigtimer  failed  -     -         The token is not valid
`
	if out.String() != want {
		t.Fatalf("got\n%s", out)
	}
}

func TestVendorAccountLsShowsMissingTokenAndFeed(t *testing.T) {
	r := vendors.VendorAccountRow{ID: "bigtimer:bt.example.com", Secret: "missing", Live: "live", Values: map[string]string{"server": "https://bt.example.com"}}
	if got := vendorAccountDetail(r); got != "server=https://bt.example.com no token feed live" {
		t.Fatal(got)
	}
}

func TestVendorAccountLsJSON(t *testing.T) {
	c, out, app := accountCLI(t, "")
	answerWith(app, coreapp.AppCallOK, "2 vendor accounts.", accountRows)
	if err := c.dispatch(context.Background(), []string{"vendor", "account", "ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var res coreapp.AppCallResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Summary != "2 vendor accounts." {
		t.Fatal(err, out)
	}
	var rows []vendors.VendorAccountRow
	if err := json.Unmarshal(res.Data, &rows); err != nil || len(rows) != 2 || rows[0].User != "Ada" {
		t.Fatal(err, rows)
	}
}

func TestVendorAccountAddTokenOnStdin(t *testing.T) {
	c, out, app := accountCLI(t, "tok\n")
	answerWith(app, coreapp.AppCallOK, "Account plane:acme added. Connected as Ada.", `{}`)
	if err := c.dispatch(context.Background(), []string{"vendor", "account", "add", "plane", "--workspace", "acme"}); err != nil {
		t.Fatal(err)
	}
	call := app.last(t)
	if call.Action != "vendorAccount.add" {
		t.Fatal(call)
	}
	var got vendors.VendorAccountAddArgs
	if err := json.Unmarshal(call.Args, &got); err != nil {
		t.Fatal(err)
	}
	want := vendors.VendorAccountAddArgs{Provider: "plane", Values: map[string]string{"workspace": "acme"}, Token: "tok"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if !strings.Contains(string(call.Args), `"replace":false`) {
		t.Fatal(string(call.Args))
	}
	if strings.Contains(out.String(), "tok") || !strings.Contains(out.String(), "Connected as Ada.") {
		t.Fatalf("out %q", out)
	}
}

func TestVendorAccountAddReplace(t *testing.T) {
	c, _, app := accountCLI(t, "tok")
	if err := c.dispatch(context.Background(), []string{"vendor", "account", "add", "Plane", "--replace", "--workspace=acme"}); err != nil {
		t.Fatal(err)
	}
	a := app.args(t)
	if a["replace"] != true || a["provider"] != "plane" || a["token"] != "tok" {
		t.Fatal(a)
	}
}

func TestVendorAccountAddRefusesTokenFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--token", "sekret"}, {"--api-key=sekret"}, {"--field", "token=sekret"}, {"--field", "API-KEY=sekret"},
	} {
		c, out, app := accountCLI(t, "tok\n")
		err := c.dispatch(context.Background(), append([]string{"vendor", "account", "add", "plane"}, args...))
		if exitCode(err) != 2 || !strings.Contains(err.Error(), "Give it on stdin") || strings.Contains(err.Error(), "sekret") {
			t.Fatalf("%v: %v", args, err)
		}
		if app.count() != 0 || out.Len() != 0 {
			t.Fatalf("%v: an app call or output", args)
		}
	}
}

func TestVendorAccountAddEmptyStdin(t *testing.T) {
	c, _, app := accountCLI(t, "\n")
	err := c.dispatch(context.Background(), []string{"vendor", "account", "add", "plane", "--workspace", "acme"})
	if exitCode(err) != 2 || app.count() != 0 {
		t.Fatal(err, app.count())
	}
}

func TestVendorAccountAddFieldForms(t *testing.T) {
	var seen []string
	for _, args := range [][]string{
		{"--server", "https://bt.example.com"},
		{"--field", "server=https://bt.example.com"},
		{"--field=server=https://bt.example.com", "--server", "https://bt.example.com"},
	} {
		c, _, app := accountCLI(t, "tok\n")
		if err := c.dispatch(context.Background(), append([]string{"vendor", "account", "add", "bigtimer"}, args...)); err != nil {
			t.Fatal(args, err)
		}
		seen = append(seen, string(app.last(t).Args))
	}
	if seen[0] != seen[1] || seen[1] != seen[2] || !strings.Contains(seen[0], `"values":{"server":"https://bt.example.com"}`) {
		t.Fatal(seen)
	}
	c, _, app := accountCLI(t, "tok\n")
	for _, args := range [][]string{{"--field", "bad"}, {"--field", "=x"}, {"--server", "a", "--field", "server=b"}, {}} {
		err := c.dispatch(context.Background(), append([]string{"vendor", "account", "add", "bigtimer"}, args...))
		if len(args) > 0 && exitCode(err) != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if app.count() != 1 {
		t.Fatalf("the empty case sends one call, got %d", app.count())
	}
	if err := c.dispatch(context.Background(), []string{"vendor", "account", "add"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestVendorAccountCheckFailed(t *testing.T) {
	c, _, app := accountCLI(t, "")
	answerWith(app, coreapp.AppCallFailed, "Account acme failed: The token is not valid.", ``)
	err := c.dispatch(context.Background(), []string{"vendor", "account", "check", "acme"})
	if exitCode(err) != 1 || err.Error() != "Account acme failed: The token is not valid." {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "vendorAccount.check" || string(call.Args) != `{"account":"acme"}` {
		t.Fatal(call.Action, string(call.Args))
	}
}

func TestVendorAccountRm(t *testing.T) {
	c, out, app := accountCLI(t, "")
	answerWith(app, coreapp.AppCallOK, "Account plane:acme removed.", `{}`)
	if err := c.dispatch(context.Background(), []string{"vendor", "account", "rm", "plane:acme"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "vendorAccount.remove" || string(call.Args) != `{"account":"plane:acme"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if out.String() != "Account plane:acme removed.\n" {
		t.Fatalf("%q", out)
	}
}

func TestVendorAccountAgentRefused(t *testing.T) {
	// The flags name an agent too.
	c, _, app := accountCLI(t, "")
	err := c.dispatch(context.Background(), []string{"vendor", "account", "rm", "--harness", "claude", "--session", "s1", "acme"})
	if exitCode(err) != 1 || app.count() != 0 {
		t.Fatal(err, app.count())
	}
	// A session in the environment gets the same refusal, before the CLI reads stdin or calls the app.
	c2, _, app2 := accountCLI(t, "tok\n")
	agentEnv(c2, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	for _, args := range [][]string{{"add", "plane", "--workspace", "acme"}, {"rm", "acme"}} {
		err := c2.dispatch(context.Background(), append([]string{"vendor", "account"}, args...))
		if exitCode(err) != 1 || !strings.HasPrefix(err.Error(), "An agent cannot run oversire vendor account "+args[0]) {
			t.Fatal(args, err)
		}
	}
	if app2.count() != 0 {
		t.Fatal("the CLI called the app")
	}
	// An agent can list and check.
	answerWith(app2, coreapp.AppCallOK, "ok.", `[]`)
	for _, args := range [][]string{{"ls"}, {"check", "acme"}} {
		if err := c2.dispatch(context.Background(), append([]string{"vendor", "account"}, args...)); err != nil {
			t.Fatal(args, err)
		}
	}
	if a := app2.last(t).Agent; a != "claude s1" {
		t.Fatal(a)
	}
}

func TestVendorAccountAppRefusesAddFromAnAgentCall(t *testing.T) {
	c, _, app := accountCLI(t, "tok\n")
	answerWith(app, coreapp.AppCallNotAllowed, "Only a person changes a vendor account. Ask the user to run it.", ``)
	err := c.dispatch(context.Background(), []string{"vendor", "account", "add", "plane", "--workspace", "acme"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Only a person") {
		t.Fatal(err)
	}
}

func TestVendorAccountNoDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "tok\n")
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	for _, args := range [][]string{{"ls"}, {"check", "acme"}, {"rm", "acme"}} {
		if err := c.dispatch(context.Background(), append([]string{"vendor", "account"}, args...)); exitCode(err) != 3 {
			t.Errorf("%v: %v", args, err)
		}
	}
	c, _, _ = testCLI(t, "tok\n")
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	if err := c.dispatch(context.Background(), []string{"vendor", "account", "add", "plane", "--workspace", "acme"}); exitCode(err) != 3 {
		t.Errorf("add: %v", err)
	}
}

func TestVendorAccountUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{{"vendor", "account"}, {"vendor", "account", "x"}, {"vendor", "account", "ls", "extra"}, {"vendor", "account", "check"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// The daemon of the home "mbp" runs the commands through the action route, with no app.
func TestVendorAccountDaemonAnswers(t *testing.T) {
	c, out, _ := testCLI(t, "tok\n")
	c.errOut = &bytes.Buffer{}
	answers := providertest.NewAnswers()
	answers.On("GET", "https://bt.example.com/v1/me",
		providertest.Answer{Body: `{"member":{"uuid":"u","name":"Ada"},"token":{"scopes":["write"]}}`},
		providertest.Answer{Body: `{"member":{"uuid":"u","name":"Ada"},"token":{"scopes":["write"]}}`},
		providertest.Answer{Status: http.StatusUnauthorized})
	yes := func() bool { return true }
	_, db := usagetest.OpenCore(t, nil)
	accounts, err := vendors.NewAccounts(t.Context(), vendors.Options{
		Vault: secret.NewKeychain(proc.Local{}, "linux", vendors.Service, t.TempDir(), func(string) (string, error) { return "", exec.ErrNotFound }),
		DB:    db, Home: yes, Plan: func() vendors.Plan { return vendors.Plan{} }, Log: c.log})
	if err != nil {
		t.Fatal(err)
	}
	book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	env := provider.Env{HTTP: answers, Gates: vendors.NewGates(vendors.GatesOptions{}), Now: time.Now, Log: c.log}
	book.Add(webserver.VendorAccountActions(vendors.NewDesk(vendors.DeskOptions{Accounts: accounts, Providers: providers(env, nil, nil),
		Rows: session.NewWriter(nil, nil, nil, "mbp", "", c.log), Machine: "mbp", Now: time.Now, Log: c.log,
		Forget:  func(context.Context, string) error { return nil },
		Dropped: func(context.Context, event.Actor, vendors.AccountID) error { return nil }}))...)
	app := appDaemon(t, c, book.Routes()...)
	for _, tc := range []struct {
		args []string
		want string // the output, or the error
		code int
	}{
		{[]string{"add", "bigtimer", "--server", "https://bt.example.com"}, "Account bigtimer:bt.example.com added. Connected as Ada.\n", 0},
		{[]string{"ls"}, `1 vendor account.
ACCOUNT                  PROVIDER  STATE  USER  PROJECTS  DETAIL
bigtimer:bt.example.com  bigtimer  ok     Ada   -         server=https://bt.example.com
`, 0},
		{[]string{"check", "bt.example.com"}, "Account bigtimer:bt.example.com is ok. Connected as Ada.\n", 0},
		{[]string{"check", "bt.example.com"}, "Account bt.example.com failed: The token is not valid.", 1},
		{[]string{"rm", "bt.example.com"}, "Account bigtimer:bt.example.com removed.\n", 0},
		{[]string{"rm", "bt.example.com"}, "OverSire has no account bt.example.com. Run oversire vendor account ls.", 1},
	} {
		out.Reset()
		err := c.dispatch(context.Background(), append([]string{"vendor", "account"}, tc.args...))
		got, code := out.String(), 0
		if err != nil {
			got, code = err.Error(), exitCode(err)
		}
		if got != tc.want || code != tc.code {
			t.Errorf("%v: exit %d %q", tc.args, code, got)
		}
	}
	if app.count() != 0 {
		t.Error("the app got a call")
	}

	ft := newFakeTarget(t, book.Routes()...)
	paired, _ := clientCLI(t, "")
	pairByCode(t, paired, ft)
	if err := runArgs(paired, "vendor", "account", "rm", "bt.example.com"); exitCode(err) != 1 ||
		err.Error() != "vendorAccount.remove runs only from a CLI on mbp." {
		t.Error(err)
	}
}
