package main

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func TestData(t *testing.T) {
	acme := vendors.AccountID{Provider: "plane", ID: "acme"}
	for _, tc := range []struct {
		name  string
		args  []string
		state wire.VendorDataState
		fail  []vendors.VendorFailure
		code  int
		want  []string
		sent  vendors.VendorRefresh
	}{
		{name: "the daemon reads", args: []string{"status"},
			state: wire.VendorDataState{Ready: true, Reader: "daemon", Accounts: []vendors.VendorAccountState{{Account: acme, Error: "no\nnetwork"}}},
			want:  []string{"Reader: daemon (the daemon is ready)", "plane:acme", "no network"}},
		{name: "nobody reads", args: []string{"status"}, state: wire.VendorDataState{Reader: "none", Missing: []string{"This machine is not home."}},
			code: 1, want: []string{"not ready", "Missing: This machine is not home."}},
		{name: "a refresh of all", args: []string{"refresh"}, want: []string{"The reads ended."}, sent: vendors.VendorRefresh{Wait: 30}},
		{name: "a failed read", args: []string{"refresh", "--project", "KEY", "--repo", "o/r", "--wait", "5"},
			fail: []vendors.VendorFailure{{Place: "o/r", Error: "no network"}}, code: 1, want: []string{"o/r: no network"},
			sent: vendors.VendorRefresh{Projects: []session.ProjectRef{{Key: "KEY"}}, Repos: []string{"o/r"}, Wait: 5}},
		{name: "a bad wait", args: []string{"refresh", "--wait", "61"}, code: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, "")
			var sent vendors.VendorRefresh
			appDaemon(t, c,
				server.Route{Pattern: "GET /v1/vendor-data", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
					server.WriteJSON(w, 200, tc.state)
				}},
				server.Route{Pattern: "POST /v1/vendor-data/refresh", Access: server.HostOnly, Handle: func(w http.ResponseWriter, req *http.Request) {
					if server.Decode(w, req, 1<<20, "bad json: ", &sent) {
						server.WriteJSON(w, 200, vendors.VendorRefreshAnswer{Done: true, Failed: tc.fail})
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
