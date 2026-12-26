package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

// fakeGroup is the group of one machine: HomeFinder and Members.
type fakeGroup struct {
	mu        sync.Mutex
	self      string
	home      string
	homeBase  string
	homeToken string
	members   []fleet.GroupMember
	version   string // the version of every member that addMember adds; empty gives defaultVersion
	eps       map[string][2]string
}

func (g *fakeGroup) MirrorHome() (string, string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.homeBase, g.homeToken, g.home == g.self
}
func (g *fakeGroup) Info() (string, string) { g.mu.Lock(); defer g.mu.Unlock(); return "g1", g.home }
func (g *fakeGroup) Self() fleet.GroupMember {
	return fleet.GroupMember{Machine: g.self, Version: g.ver()}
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
func (g *fakeGroup) Members() []fleet.GroupMember {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]fleet.GroupMember(nil), g.members...)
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
	g.members = append(g.members, fleet.GroupMember{Machine: name, LastSeen: &seen, Version: g.ver()})
	if g.eps == nil {
		g.eps = map[string][2]string{}
	}
	g.eps[name] = [2]string{base, "tok-" + g.self}
}

// The tests of this package serve the routes of internal/server. A test here cannot import internal/server, which
// imports this package: main_test.go is an external test, and it sets the two functions.
var (
	// Mount adds the routes of the parts to mux. A part is a *Broker, a TestTarget, a TestLedger or a TestRepo.
	Mount func(mux *http.ServeMux, parts ...any)
	// AsCaller gives ctx the caller of a request.
	AsCaller func(ctx context.Context, c TestCaller) context.Context
)

// TestCaller is a server.Caller.
type TestCaller struct {
	Loopback                      bool
	Kind, Name, Machine, DeviceID string
}

// TestTarget is what the routes of a Target need.
type TestTarget struct {
	Target *Target
	Broker *Broker
}

// TestLedger is what the ledger routes need.
type TestLedger struct {
	Ledger *Ledger
	Group  HomeFinder
	Self   func() string
	Clock  func() time.Time
}

// TestRepo is what the CI attestation routes need.
type TestRepo struct {
	Ledger   *Ledger
	Settings fixedSettings
	Group    HomeFinder
	Self     func() string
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
		c := TestCaller{Loopback: true}
		a := r.Header.Get("Authorization")
		if a == "Bearer app" {
			c = TestCaller{Kind: string(fleet.DeviceApp), DeviceID: "app1"}
		} else if len(a) > len("Bearer tok-") {
			c = TestCaller{Kind: string(fleet.DeviceDaemon), Machine: a[len("Bearer tok-"):], DeviceID: "d-" + a}
		}
		s.mux.Load().ServeHTTP(w, r.WithContext(AsCaller(r.Context(), c)))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *lateServer) Mount(parts ...any) {
	mux := http.NewServeMux()
	Mount(mux, parts...)
	s.mux.Store(mux)
}

func serve(t *testing.T, parts ...any) *httptest.Server {
	t.Helper()
	s := newLateServer(t)
	s.Mount(parts...)
	return s.Server
}

// call sends one call, and reads a 2xx answer into out.
func call(t *testing.T, method, url, token string, body any, out any, header ...string) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s: %v", data, err)
		}
	}
	return resp.StatusCode
}

// fixedClock gives a time that the test moves.
func fixedClock(t time.Time) (func() time.Time, func(time.Duration)) {
	var mu sync.Mutex
	return func() time.Time { mu.Lock(); defer mu.Unlock(); return t },
		func(d time.Duration) { mu.Lock(); t = t.Add(d); mu.Unlock() }
}

// testPeer is internal/adapter/peer for these tests: the old tree cannot import an adapter. Verify gives Do only a
// *[]byte out.
type testPeer struct {
	client    *http.Client // nil is http.DefaultClient
	forwarded bool
}

// testHome is the home client of a test daemon.
func testHome(g HomeFinder, local string) *HomeClient {
	return NewHomeClient(g, local, testPeer{}, testPeer{forwarded: true})
}

func (p testPeer) send(ctx context.Context, method, url, token string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	if size > 0 {
		req.ContentLength = size
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if p.forwarded {
		req.Header.Set(app.ForwardedHeader, "1")
	}
	client := p.client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", app.ErrDown, err)
	}
	return resp, nil
}

// refused gives the error of an answer that is not 2xx.
func refused(resp *http.Response, data []byte) *app.RemoteError {
	var body struct{ Error string }
	_ = json.Unmarshal(data, &body)
	return &app.RemoteError{Code: resp.StatusCode, Status: resp.Status, Text: body.Error, Body: data}
}

func (p testPeer) Do(ctx context.Context, method, url, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	resp, err := p.send(ctx, method, url, token, body, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return refused(resp, data)
	}
	*out.(*[]byte) = data
	if err != nil {
		return fmt.Errorf("%w: %w", app.ErrBadAnswer, err)
	}
	return nil
}

func (p testPeer) Upload(ctx context.Context, url, token string, body io.Reader, size int64) error {
	resp, err := p.send(ctx, http.MethodPut, url, token, body, size)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(resp.Body)
		return refused(resp, data)
	}
	return nil
}
