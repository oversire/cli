package main

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/vendor-data", "data status")
	coverRoute("POST /v1/vendor-data/refresh", "data refresh")
}

func TestData(t *testing.T) {
	acme := wire.AccountID{Provider: "plane", ID: "acme"}
	for _, tc := range []struct {
		name  string
		args  []string
		state wire.VendorDataState
		fail  []wire.VendorFailure
		code  int
		want  []string
		sent  wire.VendorRefresh
	}{
		{name: "the daemon reads", args: []string{"status"},
			state: wire.VendorDataState{Ready: true, Reader: "daemon", Accounts: []wire.VendorAccountState{{Account: acme, Error: "no\nnetwork"}}},
			want:  []string{"Reader: daemon (the daemon is ready)", "plane:acme", "no network"}},
		{name: "nobody reads", args: []string{"status"}, state: wire.VendorDataState{Reader: "none", Missing: []string{"This machine is not home."}},
			code: 1, want: []string{"not ready", "Missing: This machine is not home."}},
		{name: "a refresh of all", args: []string{"refresh"}, want: []string{"The reads ended."}, sent: wire.VendorRefresh{Wait: 30}},
		{name: "a failed read", args: []string{"refresh", "--project", "KEY", "--repo", "o/r", "--wait", "5"},
			fail: []wire.VendorFailure{{Place: "o/r", Error: "no network"}}, code: 1, want: []string{"o/r: no network"},
			sent: wire.VendorRefresh{Projects: []wire.ProjectRef{{Key: "KEY"}}, Repos: []string{"o/r"}, Wait: 5}},
		{name: "a bad wait", args: []string{"refresh", "--wait", "61"}, code: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, "")
			var sent wire.VendorRefresh
			appDaemon(t, c,
				webserver.Route{Pattern: "GET /v1/vendor-data", Access: webserver.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
					webserver.WriteJSON(w, 200, tc.state)
				}},
				webserver.Route{Pattern: "POST /v1/vendor-data/refresh", Access: webserver.HostOnly, Handle: func(w http.ResponseWriter, req *http.Request) {
					if webserver.Decode(w, req, 1<<20, "bad json: ", &sent) {
						webserver.WriteJSON(w, 200, wire.VendorRefreshAnswer{Done: true, Failed: tc.fail})
					}
				}})
			err := c.data(context.Background(), tc.args)
			code := 0
			if e, ok := errors.AsType[*exitError](err); ok {
				code = e.code
			} else if err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("no %q in %q", w, out)
				}
			}
			if code != tc.code || !reflect.DeepEqual(sent, tc.sent) {
				t.Errorf("exit %d, sent %+v", code, sent)
			}
		})
	}
}
