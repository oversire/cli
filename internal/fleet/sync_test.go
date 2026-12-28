package fleet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"

	webserver "github.com/oversire/cli/internal/server"
)

// daemonInfo is the part of the answer of GET /v1/whoami that fleet reads.
type daemonInfo struct {
	Machine  string   `json:"machine"`
	Group    string   `json:"group,omitempty"`
	Home     string   `json:"home,omitempty"`
	Features []string `json:"features,omitempty"`
}

// featureTickets is the text of fleet.FeatureTickets.
const featureTickets = "tickets"

var peerDo = fleet.PeerDo(peer.New(http.DefaultClient))

// node is one daemon in the test process. net acts as its Tailscale listener and applies the access mode of each
// route like server.Server does. loop acts as its loopback listener.
type node struct {
	name   string
	path   string // group.json
	store  *fleet.Roster
	joins  *fleet.Joins
	syncer *fleet.Syncer
	joined atomic.Int32 // the changes that joins told: a new request, or the end of an ask
	loop   *httptest.Server
	net    *httptest.Server
	netMux *http.ServeMux

	secrets *fakeSecrets
	down    atomic.Bool // no call over the network reaches it
}

// secret gives the current secret of n.
func (n *node) secret(t *testing.T) string {
	t.Helper()
	v, err := n.secrets.Get(t.Context(), fleet.SecretAccount)
	if err != nil {
		t.Fatal(err)
	}
	cur, _, _ := strings.Cut(v, ",")
	return cur
}

func newNode(t *testing.T, name string, clock *fakeClock) *node { return newNodeV(t, name, "", clock) }

// newNodeV makes a node that runs daemon version.
func newNodeV(t *testing.T, name, version string, clock *fakeClock) *node {
	t.Helper()
	n := &node{name: name, path: filepath.Join(t.TempDir(), "group.json"), secrets: newSecrets()}
	loopMux, netMux := http.NewServeMux(), http.NewServeMux()
	n.netMux = netMux
	n.loop = httptest.NewServer(loopMux)
	n.net = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.down.Load() {
			panic(http.ErrAbortHandler)
		}
		netMux.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { n.loop.Close(); n.net.Close() })
	port := n.net.Listener.Addr().(*net.TCPAddr).Port

	n.store = fleet.NewRoster(n.path, n.secrets, peer.New(http.DefaultClient), clock.Now)
	self := fleet.GroupMember{Machine: name, Host: "127.0.0.1", Addrs: []string{"127.0.0.1"}, Port: port, Roles: []string{"serve"}, Version: version}
	if err := n.store.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	n.joins = fleet.NewJoins(n.store, peer.New(http.DefaultClient), nil, func() { n.joined.Add(1) }, clock.Now)
	n.joins.SetPollEvery(10 * time.Millisecond)
	// Each OS of the CI runs the moves of the home.
	n.syncer = fleet.NewSyncer(n.store, peer.New(http.DefaultClient), nil, slog.New(slog.DiscardHandler)).WithOS("linux")

	routes := n.routes()
	routes = append(routes, webserver.Route{Pattern: "GET /v1/whoami", Access: webserver.Public, Handle: func(w http.ResponseWriter, r *http.Request) {
		id, home := n.store.Info()
		webserver.WriteJSON(w, http.StatusOK, daemonInfo{Machine: name, Group: id, Home: home, Features: []string{fleet.FeatureActions, featureTickets}})
	}})
	// The lease routes answer 409 on a daemon that is not the home.
	leases := fleet.NewLeaseBook(fleettest.DB(t, t.TempDir()), clock.Now)
	routes = append(routes, webserver.LeaseRoutes(leases, n.store)...)
	for _, r := range routes {
		loopMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), webserver.Caller{Loopback: true})))
		})
		if r.Access == webserver.HostOnly {
			continue
		}
		netMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
			c, ok := webserver.Devices{DeviceRoster: n.store}.Verify(token)
			if !ok && r.Access == webserver.Member {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Access == webserver.LoopbackOnly && (!ok || !c.IsCLI()) {
				http.NotFound(w, req)
				return
			}
			if ok {
				if ap, err := netip.ParseAddrPort(req.RemoteAddr); err == nil {
					c.Addr = ap.Addr().Unmap()
				}
				req = req.WithContext(webserver.WithCaller(req.Context(), c))
			}
			r.Handle(w, req)
		})
	}
	return n
}

// routes gives the join and roster routes, as the daemon wires them.
func (n *node) routes() []webserver.Route {
	discover := func(ctx context.Context, peers []webserver.Peer) any {
		return fleet.Discover(ctx, n.syncer, peers, func(i daemonInfo) string { return i.Machine })
	}
	return append(webserver.JoinRoutes(n.joins, n.store.Self), webserver.GroupRoutes(n.store, n.syncer, discover)...)
}

// addr is the host:port of the Tailscale listener.
func (n *node) addr() string { return strings.TrimPrefix(n.net.URL, "http://") }

// local calls a loopback route, like the CLI does.
func (n *node) local(t *testing.T, method, path string, body, out any) {
	t.Helper()
	if _, err := peerDo(t.Context(), method, n.loop.URL+path, "", body, out); err != nil {
		t.Fatalf("%s %s %s: %v", n.name, method, path, err)
	}
}

func (n *node) group(t *testing.T) fleet.Group {
	t.Helper()
	g, ok := n.store.Snapshot()
	if !ok {
		t.Fatal(n.name, "has no group")
	}
	return g
}

func rounds(ctx context.Context, k int, nodes ...*node) {
	for range k {
		for _, n := range nodes {
			n.syncer.Round(ctx)
		}
	}
}

func converged(t *testing.T, nodes ...*node) {
	t.Helper()
	first := nodes[0].group(t)
	for _, n := range nodes[1:] {
		g := n.group(t)
		if g.ID != first.ID || g.Version != first.Version || !fleet.SameContent(g, first) {
			t.Fatalf("%s v%d %s differs from %s v%d %s", n.name, g.Version, machines(g), nodes[0].name, first.Version, machines(first))
		}
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timeout:", what)
}

func TestThreeDaemons(t *testing.T) {
	clock := newClock()
	a, b, c := newNode(t, "a", clock), newNode(t, "b", clock), newNode(t, "c", clock)
	ctx := t.Context()
	groupID := a.group(t).ID

	// B joins by code.
	var inv fleet.GroupInvite
	a.local(t, http.MethodPost, "/v1/group/invites", map[string]any{}, &inv)
	if inv.Via != a.addr() {
		t.Fatal(inv.Via)
	}
	clock.Add(time.Second)
	var g fleet.Group
	b.local(t, http.MethodPost, "/v1/group/enter", map[string]string{"host": inv.Via, "code": inv.Code}, &g)
	if g.ID != groupID || len(g.Members) != 2 {
		t.Fatalf("%+v", g)
	}

	// C joins by request through B.
	clock.Add(time.Second)
	var p fleet.JoinPending
	c.local(t, http.MethodPost, "/v1/group/ask", map[string]string{"host": b.addr()}, &p)
	if b.joined.Load() == 0 {
		t.Fatal("b did not tell of the request")
	}
	var pending []fleet.Pending
	b.local(t, http.MethodGet, "/v1/group/requests", nil, &pending)
	if len(pending) != 1 || pending[0].Request != p.Request || pending[0].Confirm != p.Confirm || pending[0].Machine != "c" {
		t.Fatalf("%+v", pending)
	}
	b.local(t, http.MethodPost, "/v1/group/requests/"+p.Request+"/approve", map[string]any{}, nil)
	waitFor(t, "c adopts the group", func() bool { id, _ := c.store.Info(); return id == groupID })
	waitFor(t, "the end of the ask of c", func() bool { return c.joined.Load() > 0 })

	// All three converge within two sync rounds.
	rounds(ctx, 2, a, b, c)
	converged(t, a, b, c)
	if g := a.group(t); machines(g) != "[a b c]" || len(g.Devices) != 3 {
		t.Fatalf("%+v", g)
	}

	// An app on A gets a credential through loopback, and reads the roster on B with it.
	var cred fleet.DeviceCredential
	a.local(t, http.MethodPost, "/v1/group/devices", map[string]string{"name": "OverSire on a", "kind": "app"}, &cred)
	rounds(ctx, 1, b)
	if _, err := peerDo(ctx, http.MethodGet, b.net.URL+"/v1/group", cred.Token, nil, &g); err != nil {
		t.Fatal("app credential on b:", err)
	}
	// A loopback-only route is not on the Tailscale listener.
	if code, _ := peerDo(ctx, http.MethodPost, b.net.URL+"/v1/group/invites", cred.Token, map[string]any{}, nil); code != http.StatusNotFound {
		t.Fatal(code)
	}
	// An app cannot poke.
	if code, _ := peerDo(ctx, http.MethodPost, b.net.URL+"/v1/group/poke", cred.Token, map[string]any{}, nil); code != http.StatusForbidden {
		t.Fatal(code)
	}

	// Move home to B. Only the home sets the home.
	a.local(t, http.MethodPost, "/v1/group/home", map[string]string{"machine": "b"}, nil)
	rounds(ctx, 2, a, b, c)
	converged(t, a, b, c)
	if a.group(t).Home != "b" {
		t.Fatal(a.group(t).Home)
	}

	// Rotate on A. The members get the new secret, and the sync works after the grace time.
	a.local(t, http.MethodPost, "/v1/group/rotate", map[string]any{}, nil)
	rounds(ctx, 1, a, b, c)
	clock.Add(fleet.RotateGrace + time.Minute)
	rounds(ctx, 2, a, b, c)
	converged(t, a, b, c)
	if id, _ := c.store.Info(); id != groupID {
		t.Fatal("c reset after the rotate")
	}
	if _, ok := b.store.Verify(cred.Token); ok {
		t.Fatal("the old app credential is valid after the rotate")
	}

	// A removes C. C resets itself.
	clock.Add(time.Minute)
	cDevices := []string{}
	for _, d := range a.group(t).Devices {
		if d.Machine == "c" {
			cDevices = append(cDevices, d.DeviceID)
		}
	}
	a.local(t, http.MethodDelete, "/v1/group/members/c", nil, nil)
	select {
	case id := <-a.store.Revoked():
		if id != cDevices[0] {
			t.Fatal(id)
		}
	default:
		t.Fatal("no revoked id")
	}
	rounds(ctx, 2, a, b, c)
	converged(t, a, b)
	if g := a.group(t); machines(g) != "[a b]" || len(g.Removed) != 1 {
		t.Fatalf("%+v", g)
	}
	cg := c.group(t)
	if cg.ID == groupID || machines(cg) != "[c]" || cg.Home != "c" {
		t.Fatalf("c did not reset: %+v", cg)
	}
}

// Join the other way: the machine without a group shows a code, and a member admits it.
func TestRequestCodeAndAdmit(t *testing.T) {
	clock := newClock()
	m, n := newNode(t, "m", clock), newNode(t, "n", clock)
	var code fleet.GroupInvite
	n.local(t, http.MethodPost, "/v1/group/offers", map[string]any{}, &code)
	clock.Add(time.Second)
	m.local(t, http.MethodPost, "/v1/group/admit", map[string]string{"host": n.addr(), "code": code.Code}, nil)
	if n.group(t).ID != m.group(t).ID {
		t.Fatal("n did not join")
	}
	rounds(t.Context(), 1, m, n)
	converged(t, m, n)
	// The code is used.
	if _, err := peerDo(t.Context(), http.MethodPost, n.net.URL+"/v1/group/offer", "",
		fleet.GroupInvite{Code: code.Code, Via: m.addr()}, nil); err == nil {
		t.Fatal("code used twice")
	}
}

func TestDenyOverHTTP(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	var p fleet.JoinPending
	b.local(t, http.MethodPost, "/v1/group/ask", map[string]string{"host": a.addr()}, &p)
	a.local(t, http.MethodPost, "/v1/group/requests/"+p.Request+"/deny", map[string]any{}, nil)
	waitFor(t, "the end of the ask of b", func() bool { return b.joined.Load() > 0 })
	if b.group(t).ID == a.group(t).ID {
		t.Fatal("b joined")
	}
}

func TestDiscover(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	host, port, _ := net.SplitHostPort(b.addr())
	pn, _ := strconv.Atoi(port)
	// Discover uses the port of this machine, so give a the port of b.
	self := a.store.Self()
	self.Port = pn
	_ = a.store.EnsureCreated(self)
	peers := []webserver.Peer{
		{Name: "b", Addrs: []netip.Addr{netip.MustParseAddr(host)}, Online: true},
		{Name: "off", Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.99")}, Online: false},
	}
	got := fleet.Discover(t.Context(), a.syncer, peers, func(i daemonInfo) string { return i.Machine })
	if len(got) != 1 || got[0].Machine != "b" || got[0].Group == "" {
		t.Fatalf("%+v", got)
	}
}

func TestRouteTable(t *testing.T) {
	clock := newClock()
	n := newNode(t, "a", clock)
	want := map[string]webserver.Access{
		"GET /v1/group":                        webserver.Member,
		"POST /v1/group/poke":                  webserver.Member,
		"POST /v1/group/rekey":                 webserver.Member,
		"POST /v1/group/renew":                 webserver.Member,
		"POST /v1/group/leave":                 webserver.Member,
		"POST /v1/group/devices":               webserver.HostOnly,
		"POST /v1/group/invites":               webserver.HostOnly,
		"POST /v1/group/offers":                webserver.HostOnly,
		"POST /v1/group/requests":              webserver.Public,
		"GET /v1/group/requests/{id}":          webserver.Public,
		"GET /v1/group/requests":               webserver.HostOnly,
		"POST /v1/group/requests/{id}/approve": webserver.HostOnly,
		"POST /v1/group/requests/{id}/deny":    webserver.HostOnly,
		"POST /v1/group/join":                  webserver.Public,
		"POST /v1/group/offer":                 webserver.Public,
		"POST /v1/group/enter":                 webserver.HostOnly,
		"POST /v1/group/ask":                   webserver.HostOnly,
		"POST /v1/group/admit":                 webserver.HostOnly,
		"DELETE /v1/group/members/{machine}":   webserver.HostOnly,
		"DELETE /v1/group/devices/{id}":        webserver.HostOnly,
		"POST /v1/group/home":                  webserver.HostOnly,
		"POST /v1/group/take-home":             webserver.Member,
		"POST /v1/group/recover-home":          webserver.HostOnly,
		"POST /v1/group/rotate":                webserver.HostOnly,
		"GET /v1/group/peers":                  webserver.HostOnly,
	}
	routes := n.routes()
	if len(routes) != len(want) {
		t.Fatalf("%d routes, want %d", len(routes), len(want))
	}
	for _, r := range routes {
		a, ok := want[r.Pattern]
		if !ok || a != r.Access || r.Handle == nil {
			t.Fatalf("%s: access %d", r.Pattern, r.Access)
		}
	}
}

// Run pokes the members after a local change, and a poked member pulls at once.
func TestRunPokes(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	var inv fleet.GroupInvite
	a.local(t, http.MethodPost, "/v1/group/invites", map[string]any{}, &inv)
	b.local(t, http.MethodPost, "/v1/group/enter", map[string]string{"host": inv.Via, "code": inv.Code}, nil)
	a.syncer.SetEvery(time.Hour)
	b.syncer.SetEvery(time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = a.syncer.Run(ctx) }()
	go func() { _ = b.syncer.Run(ctx) }()
	waitFor(t, "first round", func() bool { return len(a.group(t).Members) == 2 })
	a.local(t, http.MethodPost, "/v1/group/home", map[string]string{"machine": "b"}, nil)
	waitFor(t, "b pulls after the poke", func() bool { return b.group(t).Home == "b" })
}

func TestPeersWhenTailscaleDoesNotAnswer(t *testing.T) {
	n := newNode(t, "a", newClock())
	n.syncer.SetTailnet(func(context.Context) ([]webserver.Peer, error) {
		return nil, fmt.Errorf("%w: The Tailscale GUI failed to start", fleet.ErrTailscaleDown)
	})
	res, err := http.Get(n.loop.URL + "/v1/group/peers")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body errorBody
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != http.StatusServiceUnavailable || body.Error != "Tailscale does not answer: The Tailscale GUI failed to start" {
		t.Fatal(res.StatusCode, body)
	}
}

const staleAddr = "127.0.0.1:1"

// join adds b to the group of a.
func join(t *testing.T, a, b *node) {
	t.Helper()
	var inv fleet.GroupInvite
	a.local(t, http.MethodPost, "/v1/group/invites", map[string]any{}, &inv)
	b.local(t, http.MethodPost, "/v1/group/enter", map[string]string{"host": inv.Via, "code": inv.Code}, nil)
	rounds(t.Context(), 2, a, b)
}

// stale gives the record of n in the roster of a, with an address that no daemon holds.
func stale(t *testing.T, a, n *node) fleet.GroupMember {
	t.Helper()
	for _, m := range a.group(t).Members {
		if m.Machine == n.name {
			m.Addrs = []string{staleAddr}
			return m
		}
	}
	t.Fatal("no member", n.name)
	return fleet.GroupMember{}
}

func TestRoundPullsAMemberAtItsHostWhenTheAddressIsStale(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	self := b.store.Self()
	self.Addrs = []string{staleAddr}
	if err := b.store.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	a.syncer.Round(t.Context())
	if m := a.group(t).Members[1]; m.Machine != "b" || m.Addrs[0] != staleAddr {
		t.Fatalf("a does not hold the stale record: %+v", m)
	}
	if err := b.store.SetHome("b"); err != nil {
		t.Fatal(err)
	}
	a.syncer.Round(t.Context())
	if a.group(t).Home != "b" {
		t.Fatal("a did not pull from b at its host")
	}
}

func TestPullOneUsesThePokeAddress(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	m := stale(t, a, b)
	m.Host = ""
	if err := b.store.SetHome("b"); err != nil {
		t.Fatal(err)
	}
	a.syncer.PullOne(t.Context(), m, netip.Addr{})
	if a.group(t).Home == "b" {
		t.Fatal("a pulled without an address")
	}
	a.syncer.PullOne(t.Context(), m, netip.MustParseAddr("127.0.0.1"))
	if a.group(t).Home != "b" {
		t.Fatal("a did not pull at the poke address")
	}
}

func TestPokeCarriesTheCallerAddress(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	a.syncer.PokeAll(t.Context())
	if machine, addr, ok := b.syncer.NextPoke(); !ok || machine != "a" || addr != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("poke: %q %s %t", machine, addr, ok)
	}
}

func TestAFallbackThatIsAnotherDaemonIsNotUsed(t *testing.T) {
	clock := newClock()
	a, b, c := newNode(t, "a", clock), newNode(t, "b", clock), newNode(t, "c", clock)
	join(t, a, b)
	join(t, a, c)
	m := stale(t, a, b)
	_, cPort, _ := net.SplitHostPort(c.addr())
	m.Port, _ = strconv.Atoi(cPort)
	if err := c.store.SetHome("c"); err != nil {
		t.Fatal(err)
	}
	if unauthorized, err := a.syncer.Pull(t.Context(), m); err == nil || unauthorized {
		t.Fatalf("unauthorized %v, err %v", unauthorized, err)
	}
	if a.group(t).Home == "c" {
		t.Fatal("a took the roster of another daemon")
	}
}

func TestSendTriesTheNextAddress(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	self := b.store.Self()
	self.Addrs = []string{staleAddr}
	if err := b.store.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	a.syncer.Round(t.Context())
	a.syncer.SendToOthers(t.Context(), http.MethodPost, "/v1/group/poke", map[string]string{})
	if machine, _, ok := b.syncer.NextPoke(); !ok || machine != "a" {
		t.Fatalf("b got no poke of a: %q %t", machine, ok)
	}
}

// withAddrs makes the syncer of n write the addresses at each round. The loopback address stays first for the dials of the test.
func withAddrs(n *node, addrs ...string) {
	n.syncer.WithSelfAddrs(func(context.Context) ([]netip.Addr, error) {
		out := []netip.Addr{}
		for _, a := range addrs {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	})
}

func TestRoundRefreshesTheSelfAddrs(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	converged(t, a, b)
	before := a.group(t).Version
	withAddrs(a, "fd7a:115c:a1e0::1", "127.0.0.1", "100.97.81.23")
	a.syncer.Round(t.Context())
	want := []string{"127.0.0.1", "100.97.81.23", "fd7a:115c:a1e0::1"}
	if g := a.group(t); g.Version != before+1 || !slices.Equal(g.Members[0].Addrs, want) || !slices.Equal(a.store.Self().Addrs, want) {
		t.Fatalf("v%d, before v%d: %+v", g.Version, before, g.Members[0])
	}
	a.syncer.Round(t.Context())
	if v := a.group(t).Version; v != before+1 {
		t.Fatalf("the same addresses raised the version to %d", v)
	}
	rounds(t.Context(), 1, b)
	converged(t, a, b)
}

// Both changes make the same version. The lower machine name wins the home, and each member keeps its own addresses.
func TestSelfAddrsAndAHomeChangeAtTheSameVersionConverge(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	converged(t, a, b)
	withAddrs(b, "127.0.0.1", "100.97.81.23")
	b.syncer.RefreshSelf(t.Context())
	if err := a.store.SetHome("b"); err != nil {
		t.Fatal(err)
	}
	if a.group(t).Version != b.group(t).Version {
		t.Fatal("the versions differ")
	}
	rounds(t.Context(), 3, a, b)
	converged(t, a, b)
	g := a.group(t)
	if g.Home != "b" || !slices.Equal(g.Members[1].Addrs, []string{"127.0.0.1", "100.97.81.23"}) {
		t.Fatalf("%+v", g)
	}
}

type fakeFollower struct {
	mu  sync.Mutex
	got []string
}

func (f *fakeFollower) Follow(v string) { f.mu.Lock(); f.got = append(f.got, v); f.mu.Unlock() }

func TestMemberFollowsTheHome(t *testing.T) {
	clock := newClock()
	a, b := newNodeV(t, "a", "0.3.53", clock), newNodeV(t, "b", "0.3.52", clock)
	join(t, a, b)
	fa, fb := &fakeFollower{}, &fakeFollower{}
	a.syncer.WithFollower(fa)
	b.syncer.WithFollower(fb)
	rounds(t.Context(), 2, a, b)
	if !slices.Equal(fb.got, []string{"0.3.53", "0.3.53"}) {
		t.Fatalf("member got %v", fb.got)
	}
	if len(fa.got) != 0 {
		t.Fatalf("the home got %v", fa.got)
	}
}

func TestHintUpdatesCallsEachMember(t *testing.T) {
	clock := newClock()
	a, b, c := newNodeV(t, "a", "0.3.53", clock), newNodeV(t, "b", "0.3.52", clock), newNodeV(t, "c", "0.3.52", clock)
	join(t, a, b)
	join(t, a, c)
	rounds(t.Context(), 2, a, b, c)
	var mu sync.Mutex
	hints := map[string]int{}
	for _, n := range []*node{a, b, c} {
		n.netMux.HandleFunc("POST /v1/update", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			if r.URL.Query().Get("hint") == "1" {
				hints[n.name]++
			}
			mu.Unlock()
			webserver.WriteJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
		})
	}
	a.syncer.HintUpdates(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if len(hints) != 2 || hints["b"] != 1 || hints["c"] != 1 {
		t.Fatalf("%v", hints)
	}
}

func TestSyncerHome(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	if !a.syncer.Home() {
		t.Fatal("a group of one")
	}
	join(t, a, b)
	if !a.syncer.Home() || b.syncer.Home() {
		t.Fatalf("home %v, member %v", a.syncer.Home(), b.syncer.Home())
	}
}

// The old home comes back after a recovery. Its pull merges a roster with a higher homeEpoch: it logs that it is a
// WORKER now, and its lease routes answer 409. Its own higher version does not bring its stale home back.
func TestOldHomeStepsDown(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	var logs bytes.Buffer
	a.syncer.SetLog(slog.New(slog.NewTextHandler(&logs, nil)))

	// a is cut off and lost. b recovers the home.
	a.net.Close()
	b.store.Seen("a")
	clock.Add(20 * time.Minute)
	if code, body := postRecover(t, b, "a", false); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	// While it is cut off, a raises its own version.
	before := a.group(t)
	if _, err := a.store.SetSelfAddrs([]string{"127.0.0.1", "100.64.0.9"}); err != nil {
		t.Fatal(err)
	}
	if g := a.group(t); g.Version <= before.Version || g.Home != "a" || g.HomeEpoch != 0 {
		t.Fatalf("a is still the home with its old epoch: %+v", g)
	}

	// a comes back and pulls the roster of b: it steps down.
	mb, ok := a.syncer.Member("b")
	if !ok {
		t.Fatal("a has no member b")
	}
	if unauthorized, err := a.syncer.Pull(t.Context(), mb); err != nil || unauthorized {
		t.Fatalf("pull: %v %v", err, unauthorized)
	}
	if g := a.group(t); g.Home != "b" || g.HomeEpoch != 1 || a.store.Self().Machine != "a" {
		t.Fatalf("a did not step down: %+v", g)
	}
	if s := logs.String(); !strings.Contains(s, "b is the home now (epoch 1). This machine is a WORKER.") {
		t.Fatalf("no step-down in the log: %s", s)
	}
	// A second pull changes nothing and logs nothing more.
	if unauthorized, err := a.syncer.Pull(t.Context(), mb); err != nil || unauthorized {
		t.Fatalf("pull: %v %v", err, unauthorized)
	}
	if s := logs.String(); strings.Count(s, "is the home now") != 1 {
		t.Fatalf("the step-down is logged %d times: %s", strings.Count(s, "is the home now"), s)
	}

	// The old home is a WORKER: the app on it does not get the automations lease.
	resp, err := http.Post(a.loop.URL+"/v1/leases/automations", "application/json",
		strings.NewReader(`{"holder":"app-a","holderName":"OverSire on a","ttlSeconds":90}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), `"home":"b"`) {
		t.Fatalf("a member that stepped down still serves the lease: %d %s", resp.StatusCode, body)
	}
	if b.group(t).Home != "b" {
		t.Fatal("the new home changed:", b.group(t).Home)
	}
}

// Only the home daemon orders a member to copy the stores (POST /v1/group/take-home). The order copies, and does not
// set the home: the home daemon sets it.
func TestTakeHomeOnlyForTheHomeDaemon(t *testing.T) {
	clock := newClock()
	a, b, c := newNode(t, "a", clock), newNode(t, "b", clock), newNode(t, "c", clock)
	join(t, a, b)
	join(t, a, c)
	app, err := a.store.Issue(fleet.GroupDevice{Machine: "x"})
	if err != nil {
		t.Fatal(err)
	}
	rounds(t.Context(), 2, a, b, c)
	taker := &fakeTaker{records: 3}
	b.syncer.WithHomeTaker(taker)
	order := func(token string) int {
		code, _ := peerDo(t.Context(), http.MethodPost, b.net.URL+"/v1/group/take-home", token, map[string]any{}, nil)
		return code
	}

	// A daemon that is not the home, an app, a loopback call, and a request with no caller.
	for name, code := range map[string]int{
		"daemon c":  order(c.store.Tokens()[0]),
		"app":       order(app.Token),
		"loopback":  loopOrder(t, b),
		"no caller": bareOrder(t, b),
	} {
		if code != http.StatusForbidden {
			t.Errorf("%s: %d", name, code)
		}
	}
	if taker.calls != 0 || b.group(t).Home != "a" {
		t.Fatalf("the taker ran (%+v) or the home moved (%s)", taker, b.group(t).Home)
	}

	// The home daemon orders the copy. b copies from a, and stays a member until the home sets it.
	var out homeMove
	code, err := peerDo(t.Context(), http.MethodPost, b.net.URL+"/v1/group/take-home", a.store.Tokens()[0], map[string]any{}, &out)
	if code != http.StatusOK || err != nil || out != (homeMove{OK: true, Records: 3}) {
		t.Fatalf("%d %v %+v", code, err, out)
	}
	if taker.calls != 1 || taker.base != "http://"+a.addr() || taker.token == "" || b.group(t).Home != "a" {
		t.Fatalf("taker %+v, home %s", taker, b.group(t).Home)
	}
}

// loopOrder calls POST /v1/group/take-home on n as the loopback listener does.
func loopOrder(t *testing.T, n *node) int {
	t.Helper()
	code, _ := peerDo(t.Context(), http.MethodPost, n.loop.URL+"/v1/group/take-home", "", map[string]any{}, nil)
	return code
}

// bareOrder calls the handler of POST /v1/group/take-home on n with no caller in the request.
func bareOrder(t *testing.T, n *node) int {
	t.Helper()
	for _, r := range n.routes() {
		if r.Pattern == "POST /v1/group/take-home" {
			rec := httptest.NewRecorder()
			r.Handle(rec, httptest.NewRequest(http.MethodPost, "/v1/group/take-home", nil))
			return rec.Code
		}
	}
	t.Fatal("no take-home route")
	return 0
}

// A read of a machine that is off goes out only after a sign of life. A write always goes out.
func TestCallOfAMachineThatIsOff(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	var calls atomic.Int32
	b.netMux.HandleFunc("/v1/x", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		webserver.WriteJSON(w, http.StatusOK, struct{}{})
	})
	goesOut := func(when, method string, want bool) {
		t.Helper()
		before := calls.Load()
		err := a.store.Call(t.Context(), "b", method, "/v1/x", nil, nil)
		if out := calls.Load() > before; out != want || errors.Is(err, fleet.ErrDown) == want {
			t.Errorf("%s, %s: goes out %v, %v", when, method, out, err)
		}
	}
	for _, back := range []struct {
		name string
		do   func()
	}{
		{"b answers a pull", func() { rounds(t.Context(), 1, a) }},
		{"b calls", func() { a.store.DeviceSeen(b.store.SelfDevice()) }},
	} {
		b.down.Store(true)
		rounds(t.Context(), 1, a)
		b.down.Store(false)
		goesOut("one failed pull", http.MethodGet, true)
		b.down.Store(true)
		rounds(t.Context(), 1, a)
		b.down.Store(false)
		goesOut("two failed pulls", http.MethodGet, false)
		goesOut("two failed pulls", http.MethodPost, true)
		back.do()
		goesOut(back.name, http.MethodGet, true)
	}
}

// After a restart, a read of a machine that was off before it does not go out. A machine that this one saw until its
// own stop counts as on, also after a long time.
func TestCallAfterARestart(t *testing.T) {
	for _, c := range []struct {
		name string
		off  bool // b is off for some time before the restart of a
	}{{"b was off", true}, {"both were on", false}} {
		t.Run(c.name, func(t *testing.T) {
			clock := newClock()
			a, b, other := newNode(t, "a", clock), newNode(t, "b", clock), newNode(t, "c", clock)
			join(t, a, b)
			join(t, a, other)
			b.netMux.HandleFunc("/v1/x", func(w http.ResponseWriter, _ *http.Request) {
				webserver.WriteJSON(w, http.StatusOK, struct{}{})
			})
			rounds(t.Context(), 1, a)
			b.down.Store(c.off)
			clock.Add(time.Hour)
			rounds(t.Context(), 1, a)
			a.store.DeviceSeen(other.store.SelfDevice()) // writes group.json
			b.down.Store(false)
			clock.Add(48 * time.Hour)

			again := fleet.NewRoster(a.path, a.secrets, peer.New(http.DefaultClient), clock.Now)
			if err := again.Load(); err != nil {
				t.Fatal(err)
			}
			read := func() error { return again.Call(t.Context(), "b", http.MethodGet, "/v1/x", nil, nil) }
			if err := read(); errors.Is(err, fleet.ErrDown) != c.off {
				t.Errorf("the first read: %v", err)
			}
			again.Seen("b")
			if err := read(); err != nil {
				t.Errorf("after a sign of life: %v", err)
			}
		})
	}
}

// Two machines rotate the secret within the grace time. Rivals, which did not take the secret of each other, end with
// that of the lower name. A rotate on top of a taken secret wins. The first token of each member, which some calls use
// alone, then works on each other member.
func TestRotateOnTwoMachines(t *testing.T) {
	type run struct {
		a, b, c *node
		round   func(nodes ...*node)
		rotate  func(n *node) (secret string)
	}
	// rivals rotates a and b at once, and runs the first round in order.
	rivals := func(order ...int) func(*testing.T, run) string {
		return func(_ *testing.T, r run) string {
			won := r.rotate(r.a)
			r.rotate(r.b)
			for _, i := range order {
				r.round([]*node{r.a, r.b, r.c}[i])
			}
			return won
		}
	}
	for name, row := range map[string]struct {
		run     func(*testing.T, run) (secret string) // gives the secret that each member must have at the end
		refused []string                              // "<from> <to>": to refuses the first token of from
	}{
		"rivals, and the winner pushes first": {run: rivals(0, 1, 2)},
		"rivals, and the loser pushes first":  {run: rivals(1, 0, 2)},
		"the higher name rotates after it took the secret": {run: func(_ *testing.T, r run) string {
			r.rotate(r.a)
			r.round(r.a)
			won := r.rotate(r.b)
			r.round(r.b)
			return won
		}},
		// a cannot know that c has its secret, so it refuses b. b took the secret of a back, and it does not keep the
		// one before its own rotate.
		"the same, with the third node offline until later": {refused: []string{"a b", "c b"}, run: func(_ *testing.T, r run) string {
			r.c.down.Store(true)
			won := r.rotate(r.a)
			r.round(r.a)
			r.rotate(r.b)
			r.round(r.b, r.a)
			r.c.down.Store(false)
			return won
		}},
		"a late push of a rival comes after the push of the winner": {run: func(t *testing.T, r run) string {
			won := r.rotate(r.a)
			r.rotate(r.b)
			late, _ := r.b.store.Rekey()
			token := r.b.store.Tokens()[0]
			r.round(r.a)
			if code, _ := peerDo(t.Context(), http.MethodPost, r.a.net.URL+"/v1/group/rekey", token, fleet.RekeyBody{Secret: late}, nil); code != http.StatusConflict {
				t.Error("a takes the late push:", code)
			}
			return won
		}},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newClock()
			r := run{a: newNode(t, "a", clock), b: newNode(t, "b", clock), c: newNode(t, "c", clock)}
			nodes := []*node{r.a, r.b, r.c}
			r.round = func(order ...*node) { rounds(t.Context(), 1, order...) }
			r.rotate = func(n *node) string {
				clock.Add(3 * time.Second)
				n.local(t, http.MethodPost, "/v1/group/rotate", map[string]any{}, nil)
				return n.secret(t)
			}
			join(t, r.a, r.b)
			join(t, r.a, r.c)
			rounds(t.Context(), 2, nodes...)

			won := row.run(t, r)
			rounds(t.Context(), 2, nodes...)

			var refused []string
			for _, from := range nodes {
				if from.secret(t) != won {
					t.Errorf("%s has another secret", from.name)
				}
				tokens := from.store.Tokens()
				for _, to := range nodes {
					if _, ok := to.store.Verify(tokens[len(tokens)-1]); !ok {
						t.Errorf("%s refuses the current token of %s", to.name, from.name)
					}
					if _, ok := to.store.Verify(tokens[0]); !ok {
						refused = append(refused, from.name+" "+to.name)
					}
				}
			}
			if !slices.Equal(refused, row.refused) {
				t.Errorf("refused first tokens %v, want %v", refused, row.refused)
			}
		})
	}
}
