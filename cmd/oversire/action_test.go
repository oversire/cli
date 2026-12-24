package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("POST /v1/actions/{id}", "epic list")
	coverRoute("GET /v1/actions", "help")
	internalRoute("GET /v1/actions/{id}", "a browser runs a read with it; each action has its command")
	internalRoute("POST /v1/mcp", "a protocol for AI clients; each operation has its command")
	coverRoute("GET /v1/state-owner", "daemon status")
	coverRoute("POST /v1/state-owner", "group take-state")
}

// An action prints the same text with the same exit code by the route and by the app.
func TestActionRoute(t *testing.T) {
	closed := server.Route{Pattern: "GET /v1/app", Access: server.LoopbackOnly, Handle: func(w http.ResponseWriter, _ *http.Request) {
		server.WriteJSON(w, http.StatusOK, wire.AppOpenState{AutoOpen: true, CanOpen: true})
	}}
	for _, tc := range []struct {
		name string
		fail error // nil: the action is ok
		out  string
		err  string
	}{
		{name: "ok", out: "2 epics.\n"},
		{name: "failed", fail: errors.New("Plane answered 503."), err: "Plane answered 503."},
	} {
		for _, routed := range []bool{true, false} {
			c, out, _ := testCLI(t, "")
			errOut := &bytes.Buffer{}
			c.errOut = errOut
			extra := []server.Route{closed}
			if routed {
				book := action.NewBook(action.Options{Machine: "mbp", Log: c.log})
				book.Add(action.Spec{ID: "epic.list", Title: "List epics", Help: "Lists the epics.", Kind: action.Read, Command: "epic list",
					Run: func(context.Context, action.Call) (action.Answer, error) {
						return action.Answer{Summary: "2 epics."}, tc.fail
					}})
				extra = append(extra, book.Routes()...)
			}
			app := appDaemon(t, c, extra...)
			app.answer = func(call wire.AppCall) wire.AppCallResult {
				if tc.fail != nil {
					return wire.AppCallResult{ID: call.ID, Status: wire.AppCallFailed, Summary: tc.fail.Error()}
				}
				return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "2 epics."}
			}
			err := c.dispatch(context.Background(), []string{"epic", "list", "--project", "oversire"})
			got := ""
			if err != nil {
				got = err.Error()
			}
			e, _ := errors.AsType[*exitError](err)
			if out.String() != tc.out || got != tc.err || err != nil && (e == nil || e.code != 1) {
				t.Errorf("%s routed=%v: %q %v", tc.name, routed, out, err)
			}
			if note := strings.Contains(errOut.String(), msgOpeningApp); note == routed || (app.count() == 0) != routed {
				t.Errorf("%s routed=%v: opening note %v, app calls %d", tc.name, routed, note, app.count())
			}
		}
	}
}

func TestGroupTakeState(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stdin string
		args  []string
		calls int
		err   string
	}{
		{name: "yes to the question", stdin: "y\n", calls: 1},
		{name: "no to the question", stdin: "\n", err: "Stopped: the daemon does not take the state."},
		{name: "no question", args: []string{"--yes"}, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := testCLI(t, tc.stdin)
			calls := 0
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/state-owner", func(w http.ResponseWriter, _ *http.Request) {
				calls++
				server.WriteJSON(w, http.StatusOK, wire.StateOwner{Owner: wire.OwnerDaemon})
			})
			macDaemon(t, c, mux)
			err := c.group(context.Background(), append([]string{"take-state"}, tc.args...))
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.err || calls != tc.calls {
				t.Fatal(err, calls)
			}
		})
	}
}
