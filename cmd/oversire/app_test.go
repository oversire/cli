package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoutes("app auto-open", "GET /v1/app", "PUT /v1/app/settings")
	coverRoute("POST /v1/app/open", "app open")
	coverAction("app.loginItem", "app login-item")
	coverAction("app.setLoginItem", "app login-item")
}

// appFake is a daemon with the app routes. state answers GET and PUT; open answers POST /v1/app/open.
type appFake struct {
	mu       sync.Mutex
	state    wire.AppOpenState
	puts     []wire.AppOpenSettings
	opens    []wire.AppOpenRequest
	openCode int
	openErr  string // the error text of POST /v1/app/open when openCode is not 200; empty: the timeout text
	calls    []wire.AppCall
	noApp    bool // answer 404 on the app routes, as an old daemon does
}

func (a *appFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	if a.noApp && strings.HasPrefix(r.URL.Path, "/v1/app/") || a.noApp && r.URL.Path == "/v1/app" {
		http.NotFound(w, r)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/app":
		reply(200, a.state)
	case "PUT /v1/app/settings":
		var s wire.AppOpenSettings
		json.NewDecoder(r.Body).Decode(&s)
		a.puts = append(a.puts, s)
		a.state.AutoOpen = s.AutoOpen
		reply(200, a.state)
	case "POST /v1/app/open":
		var q wire.AppOpenRequest
		json.NewDecoder(r.Body).Decode(&q)
		a.opens = append(a.opens, q)
		if a.openCode != 0 && a.openCode != 200 {
			text := a.openErr
			if text == "" {
				text = "The OverSire app did not connect in 30 s. Open it, then try again."
			}
			reply(a.openCode, map[string]string{"error": text})
			return
		}
		a.state.Connected = true
		reply(200, a.state)
	case "POST /v1/app-calls":
		var call wire.AppCall
		json.NewDecoder(r.Body).Decode(&call)
		a.calls = append(a.calls, call)
		reply(200, wire.AppCallResult{ID: "c-1", Status: wire.AppCallOK, Summary: "ok."})
	default:
		http.NotFound(w, r)
	}
}

func newAppFake(t *testing.T) (*cli, *bytes.Buffer, *bytes.Buffer, *appFake) {
	t.Helper()
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("OVERSIRE_SESSION", "")
	c, out, _ := testCLI(t, "")
	errOut := &bytes.Buffer{}
	c.errOut = errOut
	f := &appFake{state: wire.AppOpenState{CanOpen: true, AutoOpen: true}}
	fakeDaemon(t, c, f)
	return c, out, errOut, f
}

func TestAppAutoOpenShowAndSet(t *testing.T) {
	c, out, _, f := newAppFake(t)
	at := time.Date(2026, 12, 9, 0, 17, 0, 0, time.UTC)
	f.state.Last = &wire.AppOpenRecord{At: at, Command: "item create", Result: wire.AppOpenOK, WaitMs: 6000}
	if err := c.dispatch(context.Background(), []string{"app", "auto-open"}); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.HasPrefix(s, "Open OverSire for agent calls: on.\n") || !strings.Contains(s, "Last time: "+at.Local().Format("15:04")+", for oversire item create. The app was ready in 6 s.") {
		t.Fatalf("%q", s)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"app", "auto-open", "off"}); err != nil {
		t.Fatal(err)
	}
	if len(f.puts) != 1 || f.puts[0] != (wire.AppOpenSettings{AutoOpen: false, Via: "cli"}) {
		t.Fatal(f.puts)
	}
	if !strings.HasPrefix(out.String(), "Open OverSire for agent calls: off.") {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"app", "auto-open", "--json"}); err != nil {
		t.Fatal(err)
	}
	var st wire.AppOpenState
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || st.AutoOpen {
		t.Fatal(err, out.String())
	}
	if err := c.dispatch(context.Background(), []string{"app", "auto-open", "maybe"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestAppAutoOpenRefusesAgent(t *testing.T) {
	c, _, _, f := newAppFake(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s1")
	err := c.dispatch(context.Background(), []string{"app", "auto-open", "off"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "An agent cannot change this setting.") {
		t.Fatal(err)
	}
	if len(f.puts) != 0 {
		t.Fatal("a PUT went out")
	}
	// An agent can read.
	if err := c.dispatch(context.Background(), []string{"app", "auto-open"}); err != nil {
		t.Fatal(err)
	}
}

func TestAppAutoOpenOldDaemon(t *testing.T) {
	c, _, _, f := newAppFake(t)
	f.noApp = true
	for _, args := range [][]string{{"app", "auto-open"}, {"app", "auto-open", "on"}} {
		err := c.dispatch(context.Background(), args)
		if exitCode(err) != 3 || !strings.Contains(err.Error(), "Update it: oversire update") {
			t.Fatal(args, err)
		}
	}
}

func TestAppOpenWaits(t *testing.T) {
	c, out, _, f := newAppFake(t)
	if err := c.dispatch(context.Background(), []string{"app", "open"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "The OverSire app is open.\n" || len(f.opens) != 1 || f.opens[0].Command != "app open" {
		t.Fatalf("%q %+v", out, f.opens)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"app", "open"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "The OverSire app was open already.\n" || len(f.opens) != 1 {
		t.Fatalf("%q %+v", out, f.opens)
	}
}

func TestAppOpenTimeoutExit3(t *testing.T) {
	c, _, _, f := newAppFake(t)
	f.openCode = http.StatusServiceUnavailable
	err := c.dispatch(context.Background(), []string{"app", "open"})
	if exitCode(err) != 3 || err.Error() != "The OverSire app did not connect in 30 s. Open it, then try again." {
		t.Fatal(err)
	}
}

func TestAppOpenNotOnThisMacExit3(t *testing.T) {
	c, _, _, f := newAppFake(t)
	f.openCode = http.StatusServiceUnavailable
	f.openErr = "The OverSire app is not on this Mac. Install it, then try again."
	err := c.dispatch(context.Background(), []string{"app", "open"})
	if exitCode(err) != 3 || err.Error() != "The OverSire app is not on this Mac. Install it, then try again." {
		t.Fatal(err)
	}
}

func TestLastOpenLineFailed(t *testing.T) {
	at := time.Date(2026, 12, 9, 0, 17, 0, 0, time.UTC)
	l := wire.AppOpenRecord{At: at, Command: "item create", Result: wire.AppOpenFailed}
	if s := lastOpenLine(l); !strings.HasSuffix(s, " The app did not open.") {
		t.Fatal(s)
	}
}

func TestAppLoginItemShowAndSet(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Open OverSire at login: on.", `{"state":"on"}`)
	if err := c.dispatch(context.Background(), []string{"app", "login-item"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "app.loginItem" || string(call.Args) != `{}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if out.String() != "Open OverSire at login: on.\n" {
		t.Fatalf("%q", out)
	}
	if err := c.dispatch(context.Background(), []string{"app", "login-item", "off"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "app.setLoginItem" || string(call.Args) != `{"on":false}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if err := c.dispatch(context.Background(), []string{"app", "login-item", "x"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestAppCallPrintsOpeningLine(t *testing.T) {
	c, _, errOut, f := newAppFake(t)
	if err := c.dispatch(context.Background(), []string{"app", "run", "epic.list"}); err != nil {
		t.Fatal(err)
	}
	if want := "The OverSire app is closed. Opening it… (up to 30 s)\n"; errOut.String() != want {
		t.Fatalf("%q", errOut)
	}
	if len(f.calls) != 1 {
		t.Fatal(f.calls)
	}
}

func TestAppCallNoLineWhenNotOpening(t *testing.T) {
	for name, set := range map[string]func(*appFake){
		"connected": func(f *appFake) { f.state.Connected = true },
		"off":       func(f *appFake) { f.state.AutoOpen = false },
		"cannot":    func(f *appFake) { f.state.CanOpen = false },
	} {
		c, _, errOut, f := newAppFake(t)
		set(f)
		if err := c.dispatch(context.Background(), []string{"app", "run", "epic.list"}); err != nil {
			t.Fatal(name, err)
		}
		if errOut.Len() != 0 || len(f.calls) != 1 {
			t.Errorf("%s: %q", name, errOut)
		}
	}
}

func TestAppCallOldDaemonNoLine(t *testing.T) {
	c, _, errOut, f := newAppFake(t)
	f.noApp = true
	if err := c.dispatch(context.Background(), []string{"app", "run", "epic.list"}); err != nil {
		t.Fatal(err)
	}
	if errOut.Len() != 0 || len(f.calls) != 1 {
		t.Fatalf("%q %d", errOut, len(f.calls))
	}
}

func TestAppCallSendsCommand(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	if err := c.dispatch(context.Background(), []string{"item", "create", "--project", "acme", "--title", "New"}); err != nil {
		t.Fatal(err)
	}
	if got := app.last(t).Command; got != "item create" {
		t.Fatal(got)
	}
}
