package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoutes("app open", "GET /v1/app", "POST /v1/app/open")
}

// appFake is a daemon with the app routes. state answers GET; open answers POST /v1/app/open.
type appFake struct {
	mu       sync.Mutex
	state    wire.AppOpenState
	opens    []wire.AppOpenRequest
	openCode int
	openErr  string // the error text of POST /v1/app/open when openCode is not 200; empty: the timeout text
}

func (a *appFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/app":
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
	default:
		http.NotFound(w, r)
	}
}

func newAppFake(t *testing.T) (*cli, *bytes.Buffer, *appFake) {
	t.Helper()
	c, out, _ := testCLI(t, "")
	f := &appFake{state: wire.AppOpenState{CanOpen: true}}
	fakeDaemon(t, c, f)
	return c, out, f
}

// The app owns the login item, and no command opens the app for a call.
func TestAppRemovedCommands(t *testing.T) {
	for args, want := range map[string]string{
		"login-item":    "Change Open OverSire at login in OverSire, Settings, General.",
		"login-item on": "Change Open OverSire at login in OverSire, Settings, General.",
		"auto-open off": "No command opens the app now.",
	} {
		c, _, _ := testCLI(t, "")
		err := c.dispatch(context.Background(), append([]string{"app"}, strings.Fields(args)...))
		if exitCode(err) != 1 || err.Error() != want {
			t.Errorf("%s: %v", args, err)
		}
	}
}

func TestAppOpenWaits(t *testing.T) {
	c, out, f := newAppFake(t)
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
	c, _, f := newAppFake(t)
	f.openCode = http.StatusServiceUnavailable
	err := c.dispatch(context.Background(), []string{"app", "open"})
	if exitCode(err) != 3 || err.Error() != "The OverSire app did not connect in 30 s. Open it, then try again." {
		t.Fatal(err)
	}
}

func TestAppOpenNotOnThisMacExit3(t *testing.T) {
	c, _, f := newAppFake(t)
	f.openCode = http.StatusServiceUnavailable
	f.openErr = "The OverSire app is not on this Mac. Install it, then try again."
	err := c.dispatch(context.Background(), []string{"app", "open"})
	if exitCode(err) != 3 || err.Error() != "The OverSire app is not on this Mac. Install it, then try again." {
		t.Fatal(err)
	}
}

func TestActionSendsCommand(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	if err := c.dispatch(context.Background(), []string{"item", "create", "--project", "acme", "--title", "New"}); err != nil {
		t.Fatal(err)
	}
	if got := app.last(t).Command; got != "item create" {
		t.Fatal(got)
	}
}
