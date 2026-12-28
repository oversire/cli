package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oversire/cli/internal/adapter/hub"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/secret"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/usage/usagetest"

	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider/providertest"
)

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
	answerWith(app, coreapp.AppCallOK, "Connected to the cloud at https://c.example as device 0A1B2C3D4E5F6071 (client).", loginAnswer)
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
	answerWith(app, coreapp.AppCallOK, "Connected.", loginAnswer)
	if err := c.dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example", "--json"}); err != nil {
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
	if err := c.dispatch(context.Background(), []string{"cloud", "login"}); err != nil {
		t.Fatal(err)
	}
	if app.count() != 2 || app.last(t).Action != "cloud.login" || string(app.last(t).Args) != `{"credential":"ABCD-EFGH"}` {
		t.Fatal(app.count(), string(app.last(t).Args))
	}
}

func TestCloudLoginNoURL(t *testing.T) {
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	answerWith(app, coreapp.AppCallOK, "ok.", `{"enabled":false,"connected":false,"state":"off"}`)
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
	c, _, _, app := cloudCLI(t, "ABCD-EFGH\n")
	c.browse = func(url string) error { opened = append(opened, url); return nil }
	answerWith(app, coreapp.AppCallOK, "ok.", loginAnswer)
	if err := c.dispatch(context.Background(), []string{"cloud", "login", "--url", "https://c.example/", "--open"}); err != nil {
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
	answerWith(app, coreapp.AppCallFailed, why, ``)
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
	agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	for _, args := range [][]string{{"login", "--url", "https://c.example"}, {"logout"}, {"on"}, {"off"}} {
		err := c.dispatch(context.Background(), append([]string{"cloud"}, args...))
		if exitCode(err) != 1 || !strings.HasPrefix(err.Error(), "An agent cannot run oversire cloud "+args[0]) {
			t.Fatal(args, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("the CLI called the app")
	}
	answerWith(app, coreapp.AppCallOK, "ok.", `{}`)
	if err := c.dispatch(context.Background(), []string{"cloud", "status"}); err != nil {
		t.Fatal(err)
	}
}

func TestCloudAppRefusesAnAgentCall(t *testing.T) {
	c, _, _, app := cloudCLI(t, "")
	answerWith(app, coreapp.AppCallNotAllowed, "Only a person changes the cloud connection. Ask the user to run it.", ``)
	err := c.dispatch(context.Background(), []string{"cloud", "logout"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Only a person") {
		t.Fatal(err)
	}
}

func TestCloudLogout(t *testing.T) {
	c, out, _, app := cloudCLI(t, "")
	answerWith(app, coreapp.AppCallOK, "Disconnected from the cloud. This Mac polls.", ``)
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
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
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

// testAccount is a sign-in that the app gave: the hub, the device A and its token.
func testAccount(t *testing.T, hubURL string, client *http.Client) *vendors.Cloud {
	t.Helper()
	dir := t.TempDir()
	rows, db := usagetest.OpenCore(t, time.Now)
	account, err := vendors.NewCloud(t.Context(), vendors.CloudOptions{
		DB:    db,
		Vault: secret.NewKeychain(nil, "", "oversire.cloud", filepath.Join(dir, "v"), func(string) (string, error) { return "", exec.ErrNotFound }),
		Hub:   hub.Caller{HTTP: client}, Name: "mbp", Human: "me@example.com", Home: func() (bool, string) { return true, "mbp" },
		Tracks: func() ([]string, []string) { return nil, nil }, Status: func() vendors.CloudLive { return vendors.CloudLive{State: "live"} },
		Rows: rows, Now: time.Now, Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ans, err := account.Take(context.Background(), vendors.CloudHandover{Hub: hubURL, Device: "A", Token: "account-token", On: true}); err != nil || !ans.Taken {
		t.Fatal(ans, err)
	}
	return account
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
	acts.Add(webserver.HookActions(account, vendors.NewHooks(vendors.HooksOptions{Cloud: account, Vendors: oneHost{providertest.NewFakeCodeHost()}, Now: time.Now,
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
		if err := c.dispatch(context.Background(), tc.args); err != nil {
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

// The hints use the sign-in of the account first, then the pairing of the config.
func TestHintsAccountBeforePairing(t *testing.T) {
	hits := make(chan string, 100)
	hit := func(name string) {
		select {
		case hits <- name:
		default:
		}
	}
	// The account hub is https, so a plain listener sees each dial.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			hit("account")
			conn.Close()
		}
	}()
	pairing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit("pairing")
		http.NotFound(w, r)
	}))
	t.Cleanup(pairing.Close)
	c, _, _ := testCLI(t, "")
	c.log = slog.New(slog.DiscardHandler)
	if err := c.paths.SaveConfig(config.Config{Hub: pairing.URL, Device: "P"}); err != nil {
		t.Fatal(err)
	}
	if err := c.secrets.Set(context.Background(), "P", "pairing-token"); err != nil {
		t.Fatal(err)
	}
	account := testAccount(t, "https://"+ln.Addr().String(), http.DefaultClient)
	hints := &homeHints{creds: hubCredentials{c.paths, c.secrets}, log: c.log, account: account, home: func() bool { return true }, changed: func() {}, kick: make(chan struct{}, 1)}
	account.Watch(hints.restart)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = hints.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	next := func() string {
		select {
		case name := <-hits:
			return name
		case <-time.After(5 * time.Second):
			return "nothing"
		}
	}
	if got := next(); got != "account" {
		t.Fatal(got)
	}
	if err := account.Logout(context.Background(), event.Actor{Type: event.ActorHuman, Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	got := next()
	for got == "account" {
		got = next()
	}
	if got != "pairing" {
		t.Fatal(got)
	}
}

// cloudHome is the group of the fake cloud: it serves the store.
type cloudHome struct{}

func (cloudHome) Snapshot() (fleet.Group, bool) { return fleet.Group{Home: "cloud"}, true }
func (cloudHome) Self() fleet.GroupMember       { return fleet.GroupMember{Machine: "cloud"} }

// The daemon with a sign-in syncs only while it owns the automatic work, and it reads before its jobs start.
func TestCloudStateSync(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("builds and runs the daemon")
	}
	dir, err := os.MkdirTemp("", "cloud-sync")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	data := filepath.Join(dir, "data")

	// The fake cloud: a real store, and the socket of the hints.
	log := fleettest.Records(t, t.TempDir(), webserver.RecordShapes(), time.Now)
	var mu sync.Mutex
	var calls []string
	var sock *websocket.Conn
	held := make(chan struct{}) // the first read waits for it
	mux := http.NewServeMux()
	for _, r := range webserver.StoreRoutes(log, cloudHome{}) {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			mu.Lock()
			calls = append(calls, req.Method)
			first := len(calls) == 1
			mu.Unlock()
			if first {
				<-held
			}
			r.Handle(w, req)
		})
	}
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"hooks":[]}`) })
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"events":[],"next":0,"head":0}`) })
	mux.HandleFunc("GET /v1/connect", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		mu.Lock()
		sock = c
		mu.Unlock()
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				return
			}
		}
	})
	cloud := httptest.NewServer(mux)
	t.Cleanup(cloud.Close)
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	storeCalls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	// An app used this home before and quit, so the daemon has no mark. The sign-in is there.
	leases, _ := json.Marshal(map[string]fleet.Lease{"automations": {Name: "automations", Holder: "app-1", HolderName: "mbp", Epoch: 1,
		Until: time.Now().Add(-time.Hour).UTC()}})
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"config.json":      fmt.Sprintf(`{"roles":["serve"],"serve":{"port":%d,"tailscale":false}}`, port),
		"data/leases.json": string(leases),
		"data/cloud.json":  `{"v":1,"hub":"` + cloud.URL + `","device":"A","on":true}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	vault := secret.NewKeychain(nil, "", "oversire.cloud", filepath.Join(data, "cloud-secrets"), func(string) (string, error) { return "", exec.ErrNotFound })
	if err := vault.Set(context.Background(), "A", "account-token"); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(dir, "oversire")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	logs := &bytes.Buffer{}
	cmd := exec.CommandContext(ctx, bin, "daemon", "run")
	cmd.Env = append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir, "HOME="+dir, "USERPROFILE="+dir, "SHELL=")
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("cloud calls %v\nlog:\n%s", storeCalls(), logs)
		}
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	call := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(25 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no " + what)
			}
		}
	}
	pin := func(id string) fleet.StoreOp {
		return fleet.StoreOp{Schema: fleet.StoreSchema, Collection: "pins", ID: id, Op: fleet.StorePut, Device: "mba",
			HLC: fmt.Sprintf("%015d-000000-mba", time.Now().UnixMilli()), Record: json.RawMessage(`{}`)}
	}
	inCloud := func(id string) bool { _, ok, _ := log.Record("pins", id); return ok }
	homeWrites := func(id string) {
		body, _ := json.Marshal(fleet.StoreOps{Ops: []fleet.StoreOp{pin(id)}})
		if code, text := call("POST", "/v1/store/ops", string(body)); code != http.StatusOK {
			t.Fatal(code, text)
		}
	}
	atHome := func(id string) bool {
		_, text := call("GET", "/v1/store/ops", "")
		return strings.Contains(text, `"id":"`+id+`"`)
	}
	var telemetry *corestore.DB // the daemon makes the file at its start
	catalogDoc := func() bool {
		var doc json.RawMessage
		ok, err := telemetry.Docs("code.catalog").Get(context.Background(), "home", &doc)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	until("daemon", func() bool { code, _ := call("GET", "/v1/whoami", ""); return code == http.StatusOK })
	telemetry, err = corestore.Open(context.Background(), filepath.Join(data, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Close() })
	until("socket of the hints", func() bool { mu.Lock(); defer mu.Unlock(); return sock != nil })
	time.Sleep(cloudSoonAndMore)
	if got := storeCalls(); len(got) != 0 {
		t.Fatal("no mark, so no call", got)
	}

	if _, err := log.Apply([]fleet.StoreOp{pin("old-app")}); err != nil {
		t.Fatal(err)
	}
	if code, text := call("POST", "/v1/state-owner", ""); code != http.StatusOK {
		t.Fatal(code, text)
	}
	until("read of the cloud", func() bool { return len(storeCalls()) == 1 })
	time.Sleep(time.Second)
	if catalogDoc() {
		t.Fatal("a job ran before the read ended")
	}
	release()
	until("catalog of the job", catalogDoc)
	until("record of the cloud at home", func() bool { return atHome("old-app") })
	homeWrites("from-home")
	until("record of the home in the cloud", func() bool { return inCloud("from-home") })
	// The frame of the socket starts a read. The next round by time comes much later.
	if _, err := log.Apply([]fleet.StoreOp{pin("poked")}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	conn := sock
	mu.Unlock()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"store","head":3}`)); err != nil {
		t.Fatal(err)
	}
	until("record after the frame", func() bool { return atHome("poked") })
	c, out, _ := testCLI(t, "")
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
	until("status", func() bool {
		out.Reset()
		return c.dispatch(context.Background(), []string{"cloud", "status"}) == nil && strings.Contains(out.String(), "State sync: up to date.")
	})

	time.Sleep(cloudSoonAndMore) // the rounds of the last writes end
	if code, text := call("POST", "/v1/leases/automations", `{"holder":"app-1","holderName":"mbp","ttlSeconds":600}`); code != http.StatusOK {
		t.Fatal(code, text)
	}
	before := len(storeCalls())
	homeWrites("after-app")
	time.Sleep(cloudSoonAndMore)
	if got := len(storeCalls()); got != before || inCloud("after-app") {
		t.Fatal("an app has the lease, so no call", before, got)
	}
}

// cloudSoonAndMore is longer than the wait from a change to its round.
const cloudSoonAndMore = 3 * time.Second

// oneHost gives one code host for each account.
type oneHost struct{ *providertest.FakeCodeHost }

func (oneHost) Accounts() []vendors.AccountID         { return nil }
func (oneHost) Layer(vendors.AccountID) vendors.Layer { return vendors.LayerCodeHost }
func (h oneHost) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return h.FakeCodeHost, nil
}
