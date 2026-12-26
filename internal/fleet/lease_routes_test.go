package fleet_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oversire/cli/internal/fleet"

	webserver "github.com/oversire/cli/internal/server"
)

type leaseGroup struct {
	g    fleet.Group
	ok   bool
	self string
}

func (f *leaseGroup) Snapshot() (fleet.Group, bool) { return f.g, f.ok }
func (f *leaseGroup) Self() fleet.GroupMember       { return fleet.GroupMember{Machine: f.self} }

// The callers of the routes on the home daemon mbp.
var (
	loopback  = webserver.Caller{Loopback: true}
	appMBP    = webserver.Caller{DeviceID: "app-mbp", Name: "OverSire on mbp", Kind: "app", Machine: "mbp"}
	appMini   = webserver.Caller{DeviceID: "app-mini", Name: "OverSire on mini", Kind: "app", Machine: "mini"}
	daemonMBP = webserver.Caller{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: string(fleet.DeviceDaemon), Machine: "mbp"}
	cliMBP    = webserver.Caller{DeviceID: "cli-mbp", Name: "oversire CLI on mbp", Kind: string(fleet.DeviceCLI), Machine: "mbp"}
)

// refused is the 403 body of a caller that cannot hold the automations.
type refused struct{ Error, Home string }

// serveAs serves the routes with c as the caller of each request. ok false sends no caller. It gives the book.
func serveAs(t *testing.T, g *leaseGroup, c webserver.Caller, ok bool) (*httptest.Server, *fleet.LeaseBook) {
	t.Helper()
	b, _, _ := newBook(t)
	mux := http.NewServeMux()
	for _, r := range webserver.LeaseRoutes(b, g) {
		if r.Access != webserver.Member {
			t.Fatalf("%s: access %v", r.Pattern, r.Access)
		}
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			if ok {
				req = req.WithContext(webserver.WithCaller(req.Context(), c))
			}
			r.Handle(w, req)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, b
}

// serve serves the routes as the loopback listener of the daemon does.
func serve(t *testing.T, g *leaseGroup) *httptest.Server {
	t.Helper()
	srv, _ := serveAs(t, g, loopback, true)
	return srv
}

func call(t *testing.T, srv *httptest.Server, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r, _ := http.NewRequest(method, srv.URL+path, rd)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

const automations = "/v1/leases/automations"

func TestLeaseRoutesOnHome(t *testing.T) {
	srv := serve(t, &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp", Cloud: &fleet.GroupCloud{Hub: "h", Account: "a"}}, ok: true, self: "mbp"})

	if code, _ := call(t, srv, "GET", automations, nil); code != 404 {
		t.Fatalf("free lease: %d", code)
	}
	code, data := call(t, srv, "POST", automations, req("a", false))
	var l fleet.Lease
	if code != 200 || json.Unmarshal(data, &l) != nil || l.Holder != "a" || l.Epoch != 1 {
		t.Fatalf("acquire: %d %s", code, data)
	}
	// The route sets take: a holder from before the rule is replaced, also when the body does not ask for it.
	code, data = call(t, srv, "POST", automations, req("b", false))
	if code != 200 || json.Unmarshal(data, &l) != nil || l.Holder != "b" || l.Epoch != 2 {
		t.Fatalf("replace: %d %s", code, data)
	}
	if code, data = call(t, srv, "POST", automations, req("b", true)); code != 200 || json.Unmarshal(data, &l) != nil || l.Epoch != 2 {
		t.Fatalf("renew: %d %s", code, data)
	}
	if code, _ := call(t, srv, "DELETE", automations+"?holder=a", nil); code != 403 {
		t.Fatalf("release by a non-holder: %d", code)
	}
	if code, _ := call(t, srv, "DELETE", automations+"?holder=b", nil); code != 204 {
		t.Fatalf("release: %d", code)
	}
	if code, _ := call(t, srv, "POST", automations, map[string]any{"holder": "a", "holderName": "x", "ttlSeconds": 90, "take": false, "extra": 1}); code != 400 {
		t.Fatalf("an unknown field: %d", code)
	}
	if code, _ := call(t, srv, "POST", automations, fleet.LeaseRequest{Holder: "a", HolderName: "x", TTLSeconds: 5}); code != 400 {
		t.Fatalf("a short ttl: %d", code)
	}
}

func TestRoutesNotHome(t *testing.T) {
	srv := serve(t, &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp"}, ok: true, self: "mba"})
	code, data := call(t, srv, "POST", automations, req("a", false))
	var e struct{ Home string }
	if code != 409 || json.Unmarshal(data, &e) != nil || e.Home != "mbp" {
		t.Fatalf("not home: %d %s", code, data)
	}

	srv = serve(t, &leaseGroup{self: "mba"})
	if code, data = call(t, srv, "GET", automations, nil); code != 409 {
		t.Fatalf("no group: %d %s", code, data)
	}
}

func TestAcquireOnlyForTheHomeApp(t *testing.T) {
	home := &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp"}, ok: true, self: "mbp"}
	for _, tc := range []struct {
		name   string
		caller webserver.Caller
		ok     bool
		want   int
	}{
		{"loopback", loopback, true, 200},
		{"app of the home", appMBP, true, 200},
		{"app of another machine", appMini, true, 403},
		{"daemon of the home", daemonMBP, true, 403},
		{"cli", cliMBP, true, 403},
		{"no caller", webserver.Caller{}, false, 403},
	} {
		srv, _ := serveAs(t, home, tc.caller, tc.ok)
		code, data := call(t, srv, "POST", automations, req("h", false))
		if code != tc.want {
			t.Errorf("%s: %d, want %d: %s", tc.name, code, tc.want, data)
		}
		if tc.want == 403 {
			var e refused
			if json.Unmarshal(data, &e) != nil || e != (refused{Error: "Only the app on mbp runs the automations.", Home: "mbp"}) {
				t.Errorf("%s: %s", tc.name, data)
			}
		}
	}
}

func TestTakeInTheBodyDoesNotHelp(t *testing.T) {
	srv, b := serveAs(t, &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp"}, ok: true, self: "mbp"}, appMini, true)
	code, data := call(t, srv, "POST", automations, req("app-mini", true))
	var e refused
	if code != 403 || json.Unmarshal(data, &e) != nil || e.Home != "mbp" || b.Held() != 0 {
		t.Fatalf("take from another machine: %d %s, book %v", code, data, b.Held())
	}
}

func TestHomeAppReplacesAnOldHolder(t *testing.T) {
	srv, b := serveAs(t, &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp"}, ok: true, self: "mbp"}, loopback, true)
	old, err := b.Acquire("automations", req("app-mini", false))
	if err != nil {
		t.Fatal(err)
	}
	code, data := call(t, srv, "POST", automations, req("app-mbp", false))
	var l fleet.Lease
	if code != 200 || json.Unmarshal(data, &l) != nil || l.Holder != "app-mbp" || l.Epoch != old.Epoch+1 {
		t.Fatalf("replace an old holder: %d %s", code, data)
	}
}

func TestAnyMemberReadsTheHolder(t *testing.T) {
	srv, b := serveAs(t, &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp"}, ok: true, self: "mbp"}, appMini, true)
	if _, err := b.Acquire("automations", req("app-mbp", false)); err != nil {
		t.Fatal(err)
	}
	code, data := call(t, srv, "GET", automations, nil)
	var l fleet.Lease
	if code != 200 || json.Unmarshal(data, &l) != nil || l.Holder != "app-mbp" {
		t.Fatalf("read the holder from another machine: %d %s", code, data)
	}
}

// An old daemon refuses an unknown field, so the app sends reads in the query.
func TestAcquireOldBody(t *testing.T) {
	srv := serve(t, &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp"}, ok: true, self: "mbp"})
	body := map[string]any{"holder": "a", "holderName": "mbp", "ttlSeconds": 90}
	for query, want := range map[string]string{"?reads=daemon": fleet.ReadsDaemon, "?reads=app": "", "": ""} {
		code, data := call(t, srv, http.MethodPost, automations+query, body)
		var l fleet.Lease
		if err := json.Unmarshal(data, &l); code != 200 || err != nil || l.Reads != want {
			t.Fatalf("%q: %d %s", query, code, data)
		}
	}
	body["reads"] = fleet.ReadsDaemon
	if code, data := call(t, srv, http.MethodPost, automations, body); code != 400 {
		t.Fatalf("%d %s", code, data)
	}
}
