package main

import (
	"context"
	"net/http"
	"testing"

	webserver "github.com/oversire/cli/internal/server"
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
				webserver.WriteJSON(w, http.StatusOK, wire.StateOwner{Owner: wire.OwnerDaemon})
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
