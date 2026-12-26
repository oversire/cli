package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/vendors"

	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/config"

	webserver "github.com/oversire/cli/internal/server"
)

// fakeTarget is a daemon of the group on the tailnet, as a paired CLI sees it.
type fakeTarget struct {
	srv      *httptest.Server
	store    *fleet.Roster
	joins    *fleet.Joins
	requests chan string
	mu       sync.Mutex
	features []string
	seen     []string // "METHOD path?query" of each call
	auth     []string // the Authorization header of each call
}

func newFakeTarget(t *testing.T, extra ...webserver.Route) *fakeTarget {
	t.Helper()
	ft := &fakeTarget{requests: make(chan string, 4), features: []string{fleet.FeatureCLIClients}}
	mux := http.NewServeMux()
	ft.srv = httptest.NewServer(mux)
	t.Cleanup(ft.srv.Close)
	port := ft.srv.Listener.Addr().(*net.TCPAddr).Port
	ft.store = fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), &memSecrets{m: map[string]string{}}, peer.New(http.DefaultClient), nil)
	if err := ft.store.EnsureCreated(fleet.GroupMember{Machine: "mbp", Host: "127.0.0.1", Port: port}); err != nil {
		t.Fatal(err)
	}
	ft.joins = fleet.NewJoins(ft.store, peer.New(http.DefaultClient), nil, func() {
		if p := ft.joins.Pending(); len(p) > 0 {
			ft.requests <- p[len(p)-1].Request
		}
	}, nil)
	routes := append(webserver.JoinRoutes(ft.joins, ft.store.Self),
		webserver.GroupRoutes(ft.store, fleet.NewSyncer(ft.store, peer.New(http.DefaultClient), nil, nil), nil)...)
	routes = append(routes,
		webserver.Route{Pattern: "GET /v1/whoami", Access: webserver.Public, Handle: func(w http.ResponseWriter, r *http.Request) {
			id, _ := ft.store.Info()
			c, _ := webserver.CallerFrom(r.Context())
			ft.mu.Lock()
			defer ft.mu.Unlock()
			webserver.WriteJSON(w, http.StatusOK, notify.DaemonInfo{Machine: "mbp", Version: "9.9.9", Group: id, Device: c.DeviceID, Features: ft.features})
		}},
		webserver.Route{Pattern: "GET /v1/health", Access: webserver.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			webserver.WriteJSON(w, http.StatusOK, webserver.Health{OK: true})
		}})
	for _, r := range append(routes, extra...) {
		mux.HandleFunc(r.Pattern, ft.gate(r))
	}
	return ft
}

// gate applies the access rules of the tailnet listener.
func (ft *fakeTarget) gate(r webserver.Route) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		ft.mu.Lock()
		ft.seen = append(ft.seen, req.Method+" "+req.URL.RequestURI())
		ft.auth = append(ft.auth, req.Header.Get("Authorization"))
		ft.mu.Unlock()
		var caller webserver.Caller
		has := false
		if tok, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer "); ok {
			if caller, has = (webserver.Devices{DeviceRoster: ft.store}).Verify(tok); !has && r.Access != webserver.Public {
				webserver.WriteError(w, http.StatusUnauthorized, "the credential is not valid")
				return
			}
		}
		switch r.Access {
		case webserver.HostOnly:
			http.NotFound(w, req)
			return
		case webserver.LoopbackOnly:
			if !caller.IsCLI() {
				http.NotFound(w, req)
				return
			}
		case webserver.Member:
			if !has {
				webserver.WriteError(w, http.StatusUnauthorized, "no credential")
				return
			}
		}
		ctx := req.Context()
		if has {
			ctx = webserver.WithCaller(ctx, caller)
		}
		r.Handle(w, req.WithContext(ctx))
	}
}

func (ft *fakeTarget) calls() []string {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	return slices.Clone(ft.seen)
}

func (ft *fakeTarget) reset() {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	ft.seen, ft.auth = nil, nil
}

// deadPort gives a loopback port where nothing listens.
func deadPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

// clientCLI is a CLI on a machine with no daemon.
func clientCLI(t *testing.T, stdin string) (*cli, *strings.Builder) {
	t.Helper()
	c, out, _ := testCLI(t, stdin)
	closedPort(t, c)
	sb := &strings.Builder{}
	c.out = sb
	_ = out
	return c, sb
}

// pairByCode pairs c with ft through an invite code.
func pairByCode(t *testing.T, c *cli, ft *fakeTarget) clientLink {
	t.Helper()
	inv, err := ft.joins.Invite()
	if err != nil {
		t.Fatal(err)
	}
	c.in = strings.NewReader(inv.Code + "\n")
	if err := c.client(context.Background(), []string{"pair", ft.srv.URL, "-", "--name", "mba"}); err != nil {
		t.Fatal(err)
	}
	l, ok, err := c.loadClientLink()
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	ft.reset()
	return l
}

func TestClientPairByRequest(t *testing.T) {
	defer func(e, m time.Duration) { clientPollEvery, clientPollMax = e, m }(clientPollEvery, clientPollMax)
	clientPollEvery = 10 * time.Millisecond
	ft := newFakeTarget(t)
	c, out := clientCLI(t, "")
	go func() {
		id := <-ft.requests
		_ = ft.joins.Decide(id, true)
	}()
	if err := c.client(context.Background(), []string{"pair", ft.srv.URL, "--name", "mba"}); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "Confirm code: ") || !strings.Contains(s, "Settings › Machines, or oversire group approve r-") || !strings.Contains(s, "Paired with mbp as oversire CLI on mba") {
		t.Fatal(s)
	}
	l, ok, err := c.loadClientLink()
	if !ok || err != nil || l.Target != "mbp" || l.Machine != "mba" || l.Device == "" || len(l.Bases) != 1 || l.Bases[0] != ft.srv.URL {
		t.Fatalf("%+v %v %v", l, ok, err)
	}
	d, found := ft.store.Device(l.Device)
	if !found || d.Kind != fleet.DeviceCLI || d.Name != "oversire CLI on mba" {
		t.Fatalf("%+v", d)
	}
	if goruntime.GOOS != "windows" {
		for _, f := range []string{c.clientFile(), filepath.Join(c.paths.Dir, "client.token")} {
			if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0o600 {
				t.Fatalf("%s: %v %v", f, st, err)
			}
		}
	}

	// A denied request.
	c2, _ := clientCLI(t, "")
	go func() { _ = ft.joins.Decide(<-ft.requests, false) }()
	if err := c2.client(context.Background(), []string{"pair", ft.srv.URL}); err == nil || err.Error() != "mbp denied the request." {
		t.Fatal(err)
	}
	// No decision in time.
	clientPollMax = 30 * time.Millisecond
	c3, _ := clientCLI(t, "")
	go func() { <-ft.requests }()
	if err := c3.client(context.Background(), []string{"pair", ft.srv.URL}); err == nil || err.Error() != "The request expired. Try again." {
		t.Fatal(err)
	}
}

func TestClientPairWithCodeFromStdin(t *testing.T) {
	ft := newFakeTarget(t)
	c, out := clientCLI(t, "")
	l := pairByCode(t, c, ft)
	if l.Target != "mbp" || l.Name != "oversire CLI on mba" || !strings.Contains(out.String(), "Paired with mbp") {
		t.Fatalf("%+v %s", l, out)
	}
	tok, err := c.clientSecrets().Get(context.Background(), l.Device)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ft.store.Verify(tok); !ok {
		t.Fatal("the stored token is not valid")
	}
	// A used code.
	c2, _ := clientCLI(t, "K7Q2-M9XD\n")
	if err := c2.client(context.Background(), []string{"pair", ft.srv.URL, "-"}); err == nil || !strings.Contains(err.Error(), "not valid or was used") {
		t.Fatal(err)
	}
	// The code never goes in argv.
	if err := c2.client(context.Background(), []string{"pair", ft.srv.URL, "K7Q2-M9XD"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestClientPairRefusesAnOldDaemon(t *testing.T) {
	ft := newFakeTarget(t)
	ft.features = nil
	c, _ := clientCLI(t, "")
	err := c.client(context.Background(), []string{"pair", ft.srv.URL})
	if err == nil || !strings.Contains(err.Error(), "oversire 9.9.9 on "+ft.srv.URL+" does not take CLI clients. Update it on "+ft.srv.URL+": oversire update") {
		t.Fatal(err)
	}
}

func TestClientPairRefusesWithALocalDaemon(t *testing.T) {
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, notify.DaemonInfo{Machine: "mba"})
	}))
	t.Cleanup(local.Close)
	port := local.Listener.Addr().(*net.TCPAddr).Port
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
	err := c.client(context.Background(), []string{"pair", "mbp"})
	if err == nil || err.Error() != "This machine runs a daemon. Add it to the group: oversire group ask mbp" {
		t.Fatal(err)
	}
	if len(ft.calls()) != 0 {
		t.Fatal(ft.calls())
	}
}

func TestClientPairRefusesWhenPaired(t *testing.T) {
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	pairByCode(t, c, ft)
	err := c.client(context.Background(), []string{"pair", ft.srv.URL})
	if err == nil || err.Error() != "This CLI is paired with mbp. Unpair first: oversire client unpair" {
		t.Fatal(err)
	}
}

func TestClientModeSendsTheBearerToTheTarget(t *testing.T) {
	ft := newFakeTarget(t)
	c, out := clientCLI(t, "")
	l := pairByCode(t, c, ft)
	tok, _ := c.clientSecrets().Get(context.Background(), l.Device)
	if err := runArgs(c, "group", "show"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "My machines") {
		t.Fatal(out)
	}
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if len(ft.seen) != 1 || ft.seen[0] != "GET /v1/group?devices=all" || ft.auth[0] != "Bearer "+tok {
		t.Fatalf("%v %v", ft.seen, ft.auth)
	}
}

func TestClientModeTriesTheNextBase(t *testing.T) {
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	l := pairByCode(t, c, ft)
	dead := "http://127.0.0.1:" + strconv.Itoa(deadPort(t))
	l.Bases = []string{dead, ft.srv.URL}
	if err := c.saveClientLink(l); err != nil {
		t.Fatal(err)
	}
	if err := runArgs(c, "group", "show"); err != nil {
		t.Fatal(err)
	}
	got, _, _ := c.loadClientLink()
	if !slices.Equal(got.Bases, []string{ft.srv.URL, dead}) {
		t.Fatal(got.Bases)
	}
	// No base answers.
	l.Bases = []string{dead}
	_ = c.saveClientLink(l)
	err := runArgs(c, "group", "show")
	if err == nil || err.Error() != "mbp does not answer at "+strings.TrimPrefix(dead, "http://")+". Make sure that Tailscale is on and the daemon runs on mbp. Run: oversire client status" {
		t.Fatal(err)
	}
}

func TestClientMode401SaysPairAgain(t *testing.T) {
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	l := pairByCode(t, c, ft)
	if err := ft.store.Remove(l.Device); err != nil {
		t.Fatal(err)
	}
	err := runArgs(c, "group", "show")
	if err == nil || !strings.Contains(err.Error(), "mbp does not accept the credential of this CLI. Pair again:") ||
		!strings.Contains(err.Error(), "oversire client pair "+ft.srv.URL) {
		t.Fatal(err)
	}
}

func TestClientModeHostOnlyRouteSaysRunOnTarget(t *testing.T) {
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	pairByCode(t, c, ft)
	err := runArgs(c, "group", "invite")
	if err == nil || err.Error() != "mbp does not run this command for a CLI client. Run it on mbp." {
		t.Fatal(err)
	}
}

func TestClientModeOffEnvUsesLoopback(t *testing.T) {
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	pairByCode(t, c, ft)
	d, err := c.daemonClient()
	if err != nil || d.target != "mbp" || d.token == "" {
		t.Fatalf("%+v %v", d, err)
	}
	c.getenv = func(k string) string {
		if k == "OVERSIRE_CLIENT" {
			return "off"
		}
		return ""
	}
	d, err = c.daemonClient()
	if err != nil || d.target != "" || d.token != "" || !strings.HasPrefix(d.base, "http://127.0.0.1:") {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestLocalFamiliesStayLocalInClientMode(t *testing.T) {
	for _, name := range []string{"daemon", "status", "hub", "hooks", "orca", "join", "update", "client"} {
		if f, _ := familyNamed(name); !f.local {
			t.Errorf("the family %s is not local", name)
		}
	}
	for _, name := range []string{"item", "group", "vendor", "epic", "ci"} {
		if f, _ := familyNamed(name); f.local {
			t.Errorf("the family %s is local", name)
		}
	}
	if !hookCLI().local || !ticketCLI().local || !digestCLI().local {
		t.Error("hook, ticket and digest must be local")
	}
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	pairByCode(t, c, ft)
	err := runArgs(c, "join", "mini", "K7Q2-M9XD")
	if err == nil || !strings.Contains(err.Error(), "The daemon does not answer on 127.0.0.1:") {
		t.Fatal(err)
	}
	if len(ft.calls()) != 0 {
		t.Fatal(ft.calls())
	}
}

func TestClientModeRefusesLocalFolderCommands(t *testing.T) {
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	pairByCode(t, c, ft)
	c.wd = t.TempDir()
	for _, args := range [][]string{
		{"testmap", "explain", "go", "test", "./..."},
		{"review", "ready", "--key", "ACME-1"},
		{"worker", "start", "ACME-1", "--harness", "codex", "--session", "s1"},
		{"item", "bind", "ACME-1", "--worktree", "here"},
		{"item", "bind", "ACME-1", "--worktree", "/work/acme-1"},
		{"project", "links", "acme", "--root", "/work"},
	} {
		err := runArgs(c, args...)
		if err == nil || err.Error() != "This command uses a folder of this machine. mbp cannot read it. Run it on mbp." {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(ft.calls()) != 0 {
		t.Fatal(ft.calls())
	}
}

// appCallTarget is a target that answers each action with the output of a vendor CLI.
func appCallTarget(t *testing.T, got *[]appCall) *fakeTarget {
	var mu sync.Mutex
	return newFakeTarget(t, webserver.Route{Pattern: "POST /v1/actions/{id}", Access: webserver.LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
		var in app.ActionRequest
		_ = json.NewDecoder(r.Body).Decode(&in)
		call := appCall{ID: "a-1", Action: r.PathValue("id"), Args: in.Args, Agent: in.Agent, Command: in.Command}
		mu.Lock()
		*got = append(*got, call)
		mu.Unlock()
		data, _ := json.Marshal(vendors.VendorRunOutput{Vendor: "plane", Stdout: "hi\n"})
		webserver.WriteJSON(w, http.StatusOK, app.AppCallResult{ID: call.ID, Status: app.AppCallOK, Summary: "ok.", Data: data})
	}})
}

func TestClientModeRunsVerifyDirectly(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("no true on Windows")
	}
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	pairByCode(t, c, ft)
	c.wd = t.TempDir()
	var errOut strings.Builder
	c.errOut = &errOut
	if err := runArgs(c, "verify", "--", "true"); err != nil {
		t.Fatal(err)
	}
	if err := runArgs(c, "verify", "--", "false"); exitCode(err) != 1 {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "this CLI is a client of mbp; the command runs directly on this machine") {
		t.Fatal(errOut.String())
	}
	if len(ft.calls()) != 0 {
		t.Fatal(ft.calls())
	}
}

func TestClientVendorRunSendsNoCwd(t *testing.T) {
	var got []appCall
	ft := appCallTarget(t, &got)
	c, out := clientCLI(t, "")
	pairByCode(t, c, ft)
	c.wd = t.TempDir()
	if err := runArgs(c, "vendor", "run", "--project", "acme", "--", "plane-cli", "me"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Action != "vendor.run" || !strings.Contains(out.String(), "hi") {
		t.Fatalf("%+v %s", got, out)
	}
	var args map[string]any
	_ = json.Unmarshal(got[0].Args, &args)
	if _, ok := args["cwd"]; ok || args["project"] != "ACME" {
		t.Fatal(args)
	}
}

func TestClientModeSkipsTheSpanReport(t *testing.T) {
	ft := newFakeTarget(t, webserver.Route{Pattern: "POST /v1/spans", Access: webserver.LoopbackOnly, Handle: func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, struct{}{})
	}})
	c, _ := clientCLI(t, "")
	pairByCode(t, c, ft)
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "s1"
		}
		return ""
	}
	now := time.Now()
	c.reportSpan(context.Background(), usage.SpanRemote, "review", "oversire review ready", "", now, now)
	if len(ft.calls()) != 0 {
		t.Fatal(ft.calls())
	}
}

func TestClientStatusJSON(t *testing.T) {
	ft := newFakeTarget(t)
	c, out := clientCLI(t, "")
	if err := c.client(context.Background(), []string{"status", "--json"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"paired": false`) {
		t.Fatal(out)
	}
	l := pairByCode(t, c, ft)
	out.Reset()
	if err := c.client(context.Background(), []string{"status", "--json"}); err != nil {
		t.Fatal(err)
	}
	var r clientStatusReport
	if err := json.Unmarshal([]byte(out.String()), &r); err != nil {
		t.Fatal(err)
	}
	if !r.Paired || r.Target != "mbp" || r.Device != l.Device || !r.Reachable || !r.Valid || r.Version != "9.9.9" || r.Error != "" {
		t.Fatalf("%+v", r)
	}
	out.Reset()
	if err := c.client(context.Background(), []string{"status"}); err != nil || !strings.Contains(out.String(), "credential:  valid") {
		t.Fatal(err, out)
	}
	// The status of the machine names the link.
	out.Reset()
	if err := runArgs(c, "status", "--json"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"target": "mbp"`) {
		t.Fatal(out)
	}
}

func TestClientUnpairLeavesAndForgets(t *testing.T) {
	ft := newFakeTarget(t)
	c, out := clientCLI(t, "")
	l := pairByCode(t, c, ft)
	if err := runArgs(c, "client", "unpair"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Unpaired from mbp. The device "+l.Device+" is revoked.") {
		t.Fatal(out)
	}
	if g, _ := ft.store.Snapshot(); !slices.Contains(g.Revoked, l.Device) {
		t.Fatalf("%+v", g)
	}
	if _, err := os.Stat(c.clientFile()); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := c.clientSecrets().Get(context.Background(), l.Device); err == nil {
		t.Fatal("the token is still there")
	}
	if d, _ := c.daemonClient(); d.target != "" {
		t.Fatal(d.target)
	}

	// The target does not answer: the link goes, and the text tells how to revoke it.
	l = pairByCode(t, c, ft)
	ft.srv.Close()
	out.Reset()
	if err := runArgs(c, "client", "unpair"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Revoke it on mbp: Settings › Machines, or oversire group remove "+l.Device) {
		t.Fatal(out)
	}
	if _, ok, _ := c.loadClientLink(); ok {
		t.Fatal("the link is still there")
	}
}

func TestClientRenewsTheCredential(t *testing.T) {
	ft := newFakeTarget(t)
	c, _ := clientCLI(t, "")
	l := pairByCode(t, c, ft)
	old, _ := c.clientSecrets().Get(context.Background(), l.Device)
	if err := ft.store.Rotate(); err != nil {
		t.Fatal(err)
	}
	l.RenewedAt = time.Now().Add(-time.Hour)
	l.Bases = []string{ft.srv.URL}
	if err := c.saveClientLink(l); err != nil {
		t.Fatal(err)
	}
	if err := runArgs(c, "group", "show"); err != nil {
		t.Fatal(err)
	}
	calls := ft.calls()
	if len(calls) != 3 || calls[0] != "POST /v1/group/renew" || calls[1] != "GET /v1/group?devices=all" {
		t.Fatal(calls)
	}
	tok, _ := c.clientSecrets().Get(context.Background(), l.Device)
	if tok == old {
		t.Fatal("the token did not change")
	}
	if _, ok := ft.store.Verify(tok); !ok {
		t.Fatal("the new token is not valid")
	}
	got, _, _ := c.loadClientLink()
	if time.Since(got.RenewedAt) > time.Minute {
		t.Fatal(got.RenewedAt)
	}
	// A fresh credential does not renew.
	ft.reset()
	if err := runArgs(c, "group", "show"); err != nil {
		t.Fatal(err)
	}
	if calls := ft.calls(); len(calls) != 1 {
		t.Fatal(calls)
	}
}

func TestGroupShowListsCLIDevices(t *testing.T) {
	ft := newFakeTarget(t)
	c, out := clientCLI(t, "")
	l := pairByCode(t, c, ft)
	ft.store.DeviceSeen(l.Device)
	out.Reset()
	if err := runArgs(c, "group", "show"); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "devices:") || !strings.Contains(s, l.Device) || !strings.Contains(s, "oversire CLI on mba") ||
		!strings.Contains(s, "  cli  ") || !strings.Contains(s, "seen ") {
		t.Fatal(s)
	}
}
