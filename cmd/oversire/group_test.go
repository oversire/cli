package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/notify"

	webserver "github.com/oversire/cli/internal/server"
)

type memSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSecrets) Set(_ context.Context, a, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[a] = v
	return nil
}

func (s *memSecrets) Get(_ context.Context, a string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.m[a]; ok {
		return v, nil
	}
	return "", errors.New("none")
}

func (s *memSecrets) Delete(_ context.Context, a string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, a)
}

// groupDaemon serves the group routes and the lease routes as the loopback listener of a daemon, and points the
// config of c at it. The daemon is mbp, the home of a group of one.
func groupDaemon(t *testing.T, c *cli, extra ...webserver.Route) (*fleet.Roster, *fleet.Joins, *fleet.LeaseBook) {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
	store := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), &memSecrets{m: map[string]string{}}, peer.New(http.DefaultClient), nil)
	if err := store.EnsureCreated(fleet.GroupMember{Machine: "mbp", Host: "mbp", Port: 7690}); err != nil {
		t.Fatal(err)
	}
	joins := fleet.NewJoins(store, peer.New(http.DefaultClient), nil, nil, nil)
	db := fleettest.DB(t, t.TempDir())
	leases := fleet.NewLeaseBook(db, time.Now)
	routes := append(webserver.JoinRoutes(joins, store.Self),
		webserver.GroupRoutes(store, fleet.NewSyncer(store, peer.New(http.DefaultClient), nil, nil), nil)...)
	// An app ran here before and quit, so the daemon does not have its state.
	if _, err := leases.Acquire("automations", fleet.LeaseRequest{Holder: "app-old", HolderName: "mbp", TTLSeconds: 90}); err != nil {
		t.Fatal(err)
	}
	if err := leases.Release("automations", "app-old"); err != nil {
		t.Fatal(err)
	}
	keeper := fleet.NewKeeper(fleet.KeeperOptions{Book: leases, IsHome: func() bool { return true }, Home: func() string { return "mbp" },
		Self: "mbp", DB: db})
	routes = append(append(routes, webserver.StateOwnerRoutes(keeper, "mbp", store)...), extra...)
	for _, r := range append(routes, webserver.LeaseRoutes(leases, store)...) {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet && req.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "content type", http.StatusForbidden)
				return
			}
			r.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), webserver.Caller{Loopback: true})))
		})
	}
	mux.HandleFunc("POST /v1/actions/vendorAccount.list", func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, app.AppCallResult{Status: app.AppCallOK, Data: json.RawMessage(`[
			{"id":"plane:acme","provider":"plane","values":{"workspace":"acme"},"secret":"missing"},
			{"id":"github:flarco","provider":"github","secret":"gh"}]`)})
	})
	return store, joins, leases
}

func TestGroupCommands(t *testing.T) {
	c, out, _ := testCLI(t, "")
	store, joins, _ := groupDaemon(t, c)
	ctx := context.Background()
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.group(ctx, args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}

	if s := run("show"); !strings.Contains(s, "My machines") || !strings.Contains(s, "mbp  http://mbp:7690  home") {
		t.Fatal(s)
	}
	if s := run("show", "--json"); !strings.Contains(s, `"home": "mbp"`) || strings.Contains(s, "secret") {
		t.Fatal(s)
	}
	if s := run("invite"); !strings.Contains(s, "oversire join mbp ") {
		t.Fatal(s)
	}

	// mba is a fake member of the group. It answers whoami and the order to copy the stores.
	id, _ := store.Info()
	mbaWindows := true
	member := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		caller, ok := webserver.Devices{DeviceRoster: store}.Verify(token)
		switch {
		case r.URL.Path == "/v1/whoami":
			webserver.WriteJSON(w, http.StatusOK, notify.DaemonInfo{Machine: "mba", Group: id, Features: []string{fleet.FeatureActions}})
		case r.URL.Path != "/v1/group/take-home" || !ok || !caller.IsDaemon():
			http.NotFound(w, r)
		case mbaWindows:
			webserver.WriteError(w, http.StatusConflict, fleet.NoWindowsHome)
		default:
			webserver.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "records": 3, "offline": true})
		}
	}))
	t.Cleanup(member.Close)
	p, err := joins.Request(fleet.JoinRequest{Machine: "mba", Host: "127.0.0.1", Port: member.Listener.Addr().(*net.TCPAddr).Port,
		Kind: fleet.DeviceDaemon, Nonce: "0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	if s := run("requests"); !strings.Contains(s, p.Request) || !strings.Contains(s, p.Confirm) {
		t.Fatal(s)
	}
	run("approve", p.Request)
	if g, _ := store.Snapshot(); len(g.Members) != 2 {
		t.Fatalf("%+v", g)
	}
	if s := run("requests"); !strings.Contains(s, "No open") {
		t.Fatal(s)
	}
	// A Windows member refuses. The command gives its text, and the home does not change.
	out.Reset()
	err = c.group(ctx, []string{"home", "mba"})
	if _, home := store.Info(); err == nil || err.Error() != fleet.NoWindowsHome || out.Len() != 0 || home != "mbp" {
		t.Fatalf("%v, output %q, home %s", err, out, home)
	}
	mbaWindows = false
	// The home asks mba to copy the stores, then it moves. The answer names the count of the copy.
	if s := run("home", "mba"); !strings.Contains(s, "Home is now mba. 3 records moved.\nThe old home was offline.") ||
		!strings.HasSuffix(s, "mba has no token for plane:acme. Run there: oversire vendor account add plane --workspace acme --replace\n") {
		t.Fatal(s)
	}
	if _, home := store.Info(); home != "mba" {
		t.Fatal(home)
	}
	run("remove", "mba")
	if g, _ := store.Snapshot(); len(g.Members) != 1 || g.Home != "mbp" {
		t.Fatalf("%+v", g)
	}
	run("rotate")
	if s := run("request-code"); !strings.Contains(s, "oversire group admit mbp ") {
		t.Fatal(s)
	}

	out.Reset()
	if err := c.group(ctx, []string{"remove", "nothing"}); err == nil || !strings.Contains(err.Error(), "no such") {
		t.Fatal(err)
	}
	var e *exitError
	if err := c.group(ctx, []string{"approve"}); !errors.As(err, &e) || e.code != 2 {
		t.Fatal(err)
	}
	if err := c.group(ctx, []string{"nope"}); !errors.As(err, &e) || e.code != 2 {
		t.Fatal(err)
	}
}

func TestJoinCommand(t *testing.T) {
	c, _, _ := testCLI(t, "")
	groupDaemon(t, c)
	// The remote host does not answer: the daemon gives the error.
	err := c.join(context.Background(), []string{"127.0.0.1:1", "K7Q2-M9XD"})
	if err == nil || !strings.Contains(err.Error(), "join 127.0.0.1:1") {
		t.Fatal(err)
	}
	var e *exitError
	if err := c.join(context.Background(), []string{"mbp"}); !errors.As(err, &e) || e.code != 2 {
		t.Fatal(err)
	}
}

func TestGroupShowPrintsRolesAndAutomations(t *testing.T) {
	c, out, _ := testCLI(t, "")
	daemonOS := "windows"
	store, joins, book := groupDaemon(t, c, webserver.Route{Pattern: "GET /v1/whoami", Handle: func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, notify.DaemonInfo{Machine: "mbp", OS: daemonOS})
	}})
	ctx := context.Background()
	show := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.group(ctx, append([]string{"show"}, args...)); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	lineWith := func(s, part string) string {
		for _, line := range strings.Split(s, "\n") {
			if strings.Contains(line, part) {
				return line
			}
		}
		return ""
	}

	// A Windows machine that is alone.
	if s := show(); !strings.HasSuffix(s, "This machine is alone. The automations do not run on Windows. Join a macOS or a Linux home: oversire join <host> <code>.\n") {
		t.Fatal(s)
	}
	daemonOS = "linux"
	// Nobody holds the lease, and the daemon does not have the state of the app.
	if s := show(); !strings.HasSuffix(s, "automations: run oversire group take-state on mbp\n") {
		t.Fatal(s)
	}
	if _, err := book.Acquire("automations", fleet.LeaseRequest{Holder: "app-mbp", HolderName: "OverSire on mbp", TTLSeconds: 90}); err != nil {
		t.Fatal(err)
	}
	if s := show(); !strings.HasSuffix(s, "automations: OverSire on mbp\n") {
		t.Fatal(s)
	}

	// A Windows home with a member is not alone.
	daemonOS = "windows"
	// A worker is another member. A client is a machine with an app and no daemon.
	p, err := joins.Request(fleet.JoinRequest{Machine: "mini", Host: "mini", Kind: fleet.DeviceDaemon, Nonce: "0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	if err := joins.Decide(p.Request, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Issue(fleet.GroupDevice{Machine: "mba"}); err != nil {
		t.Fatal(err)
	}
	s := show()
	if strings.Contains(s, "This machine is alone") {
		t.Fatal(s)
	}
	for _, want := range []string{"mbp  http://mbp:7690  home", "mini  http://mini:7690  worker"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if dev := lineWith(s, "OverSire on mba"); !strings.HasSuffix(dev, " client") {
		t.Errorf("the app of a client machine has no role: %q", dev)
	}
	if dev := lineWith(s, "oversire on mini"); dev == "" || strings.Contains(dev, "client") {
		t.Errorf("the daemon of a member is not a client: %q", dev)
	}
	if j := show("--json"); strings.Contains(j, "automations") || !strings.Contains(j, `"home": "mbp"`) {
		t.Errorf("--json is not the raw roster: %s", j)
	}

	// This daemon is not the home: the automations run on the home.
	if err := store.SetHome("mini"); err != nil {
		t.Fatal(err)
	}
	s = show()
	if !strings.Contains(s, "mini  http://mini:7690  home") || !strings.Contains(s, "mbp  http://mbp:7690  worker") ||
		!strings.HasSuffix(s, "automations: run on mini, the home\n") {
		t.Fatal(s)
	}

	// Another answer does not stop the command. A plain 404 is a daemon without the route.
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusInternalServerError, `{"error":"boom"}`, "automations: the daemon answered 500: boom"},
		{http.StatusNotFound, "404 page not found", "automations: The daemon answered 404 Not Found: 404 page not found"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, tc.body, tc.status)
		}))
		got := c.automationsLine(ctx, daemonClient{base: srv.URL, http: srv.Client()}, "mbp")
		srv.Close()
		if got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestGroupNoDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_ = c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port}})
	if err := c.group(context.Background(), []string{"show"}); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatal(err)
	}
}

// A fake daemon for recover-home: mini is a WORKER, mbp is the lost home. A 409 from the route is an exit of 1.
func TestGroupUpdateCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var asked []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/group", func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, fleet.Group{Home: "mbp", Members: []fleet.GroupMember{{Machine: "mbp"}, {Machine: "mba"}, {Machine: "mini"}}})
	})
	mux.HandleFunc("POST /v1/update", func(w http.ResponseWriter, r *http.Request) {
		m := r.URL.Query().Get("machine")
		asked = append(asked, m)
		if m == "mini" {
			webserver.WriteError(w, http.StatusBadGateway, "mini does not answer.")
			return
		}
		webserver.WriteJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
	})
	fakeDaemon(t, c, mux)
	err := c.group(context.Background(), []string{"update", "--all"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "mini does not answer.") || out.String() != "mba checks for an update now.\n" {
		t.Fatal(err, out)
	}
	if err := c.group(context.Background(), []string{"update", "mba"}); err != nil || !slices.Equal(asked, []string{"mba", "mini", "mba"}) {
		t.Fatal(err, asked)
	}
	if err := c.group(context.Background(), []string{"update", "mba", "--all"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestGroupRecoverHomeCommand(t *testing.T) {
	seen := time.Now().Add(-3*time.Hour - 4*time.Minute)
	home, epoch, calls, refuse, daemonOS := "mbp", 1, 0, "", "linux"
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/group":
			webserver.WriteJSON(w, http.StatusOK, fleet.Group{ID: "g1", Name: "My machines", Home: home, Version: 3, HomeEpoch: epoch,
				Members: []fleet.GroupMember{
					{Machine: "mbp", Host: "mbp", Addrs: []string{"100.64.0.1"}, Port: 7690, Roles: []string{"serve"}, JoinedAt: seen, LastSeen: &seen},
					{Machine: "mini", Host: "mini", Addrs: []string{"100.64.0.2"}, Port: 7690, Roles: []string{"serve"}, JoinedAt: seen}},
				Devices: []fleet.GroupDevice{}})
		case "/v1/whoami":
			webserver.WriteJSON(w, http.StatusOK, notify.DaemonInfo{Machine: "mini", Group: "g1", Home: home, OS: daemonOS})
		case "/v1/group/recover-home":
			calls++
			_ = json.NewDecoder(r.Body).Decode(&sent)
			if refuse != "" {
				webserver.WriteJSON(w, http.StatusConflict, map[string]string{"error": refuse, "home": home})
				return
			}
			home, epoch = "mini", epoch+1
			webserver.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "records": 0, "silentSeconds": 11040})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c, out, _ := testCLI(t, "")
	if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: srv.Listener.Addr().(*net.TCPAddr).Port}}); err != nil {
		t.Fatal(err)
	}
	run := func(stdin string, args ...string) error {
		t.Helper()
		c.in = strings.NewReader(stdin)
		out.Reset()
		return c.group(context.Background(), args)
	}

	// A Windows machine stops at once: it asks for no name and calls no route.
	daemonOS = "windows"
	if err := run("mbp\n", "recover-home"); err == nil || err.Error() != fleet.NoWindowsHome || calls != 0 || out.Len() != 0 {
		t.Fatalf("%v, calls %d, output %q", err, calls, out)
	}
	daemonOS = "linux"

	// A wrong typed name stops the command. The route is not called.
	var e *exitError
	if err := run("mba\n", "recover-home"); !errors.As(err, &e) || e.code != 1 || calls != 0 {
		t.Fatalf("%v, calls %d", err, calls)
	}
	if s := out.String(); !strings.HasPrefix(s, "mbp is the home. It has not answered since ") || strings.Contains(s, "mini is the home") {
		t.Fatalf("output:\n%s", s)
	}
	// --yes needs --from. A --from that is not the home stops the command.
	if err := run("", "recover-home", "--yes"); !errors.As(err, &e) || e.code != 2 || calls != 0 {
		t.Fatalf("%v, calls %d", err, calls)
	}
	if err := run("", "recover-home", "--yes", "--from", "zz"); err == nil || err.Error() != "mbp is the home, not zz." || calls != 0 {
		t.Fatalf("%v, calls %d", err, calls)
	}
	// A 409 of the route gives the reason and exit 1.
	refuse = "mbp answers. Use Make home on mbp."
	if err := run("", "recover-home", "--yes", "--from", "mbp"); err == nil || err.Error() != refuse || calls != 1 {
		t.Fatalf("%v, calls %d", err, calls)
	}
	refuse = ""

	// --yes --from mbp calls the route one time and asks nothing.
	if err := run("", "recover-home", "--yes", "--from", "mbp"); err != nil || calls != 2 {
		t.Fatalf("%v, calls %d", err, calls)
	}
	if sent["from"] != "mbp" || sent["force"] != false {
		t.Fatalf("the body: %v", sent)
	}
	if s := out.String(); !strings.Contains(s, "This Mac (mini) becomes the home. The apps send their stores to mini.\n") ||
		!strings.Contains(s, "mbp becomes a WORKER when it comes back.\n") || strings.Contains(s, "Type the name") ||
		!strings.HasSuffix(s, "mini is the home (home epoch 2). mbp was offline for 3 h 4 min.\n") {
		t.Fatalf("output:\n%s", s)
	}

	// Without --yes, the typed name of the old home goes on. --force goes in the body.
	home, epoch = "mbp", 3
	if err := run("  mbp \n", "recover-home", "--force"); err != nil || calls != 3 {
		t.Fatalf("%v, calls %d", err, calls)
	}
	if sent["from"] != "mbp" || sent["force"] != true {
		t.Fatalf("the body: %v", sent)
	}
	if s := out.String(); !strings.Contains(s, "Type the name of the old home to continue: ") || !strings.HasSuffix(s, "mini is the home (home epoch 4). mbp was offline for 3 h 4 min.\n") {
		t.Fatalf("output:\n%s", s)
	}
}
