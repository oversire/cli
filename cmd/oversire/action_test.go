package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
)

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
				webserver.WriteJSON(w, http.StatusOK, fleet.StateOwner{Owner: fleet.OwnerDaemon})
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
