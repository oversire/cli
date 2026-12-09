package verify

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fakeGroup is the group of one machine: HomeFinder and Members.
type fakeGroup struct {
	mu        sync.Mutex
	self      string
	home      string
	homeBase  string
	homeToken string
	members   []wire.GroupMember
	version   string // the version of every member that addMember adds; empty gives defaultVersion
	eps       map[string][2]string
}

func (g *fakeGroup) MirrorHome() (string, string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.homeBase, g.homeToken, g.home == g.self
}
func (g *fakeGroup) Info() (string, string) { g.mu.Lock(); defer g.mu.Unlock(); return "g1", g.home }
func (g *fakeGroup) Self() wire.GroupMember {
	return wire.GroupMember{Machine: g.self, Version: g.ver()}
}

const defaultVersion = "0.3.53"

func (g *fakeGroup) ver() string {
	if g.version == "" {
		return defaultVersion
	}
	return g.version
}

// setVersion sets the version of a member.
func (g *fakeGroup) setVersion(machine, v string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := range g.members {
		if g.members[i].Machine == machine {
			g.members[i].Version = v
		}
	}
}
func (g *fakeGroup) Members() []wire.GroupMember {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]wire.GroupMember(nil), g.members...)
}
func (g *fakeGroup) MemberEndpoint(m string) (string, string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	e, ok := g.eps[m]
	return e[0], e[1], ok
}

// addMember adds a member that was seen at t0, with a server at base.
func (g *fakeGroup) addMember(name, base string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	seen := t0
	g.members = append(g.members, wire.GroupMember{Machine: name, LastSeen: &seen, Version: g.ver()})
	if g.eps == nil {
		g.eps = map[string][2]string{}
	}
	g.eps[name] = [2]string{base, "tok-" + g.self}
}

// lateServer is a test daemon. It gets its routes after it has an address.
type lateServer struct {
	*httptest.Server
	mux atomic.Pointer[http.ServeMux]
}

// newLateServer runs a fake auth: "Bearer tok-<machine>" is a daemon, "Bearer app" is an app, no header is loopback.
func newLateServer(t *testing.T) *lateServer {
	t.Helper()
	s := &lateServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := server.Caller{Loopback: true}
		a := r.Header.Get("Authorization")
		if a == "Bearer app" {
			c = server.Caller{Kind: string(wire.DeviceApp), DeviceID: "app1"}
		} else if len(a) > len("Bearer tok-") {
			c = server.Caller{Kind: string(wire.DeviceDaemon), Machine: a[len("Bearer tok-"):], DeviceID: "d-" + a}
		}
		s.mux.Load().ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), c)))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *lateServer) Mount(routes ...[]server.Route) {
	mux := http.NewServeMux()
	for _, rs := range routes {
		for _, r := range rs {
			mux.HandleFunc(r.Pattern, r.Handle)
		}
	}
	s.mux.Store(mux)
}

func serve(t *testing.T, routes []server.Route) *httptest.Server {
	t.Helper()
	s := newLateServer(t)
	s.Mount(routes)
	return s.Server
}

// fixedClock gives a time that the test moves.
func fixedClock(t time.Time) (func() time.Time, func(time.Duration)) {
	var mu sync.Mutex
	return func() time.Time { mu.Lock(); defer mu.Unlock(); return t },
		func(d time.Duration) { mu.Lock(); t = t.Add(d); mu.Unlock() }
}
