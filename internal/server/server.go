// Package server is the edge of the daemon. It serves the local-hub API /v1 on loopback without a token and on the
// tailnet addresses with a group credential. It serves the web app and the live streams of the pages.
package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

const (
	rebindEvery  = 30 * time.Second
	socketIdle   = 90 * time.Second // the app pings each 30 s
	maxHookBody  = 2 << 20
	maxSmallBody = 64 << 10
	pageLimit    = 500
)

// HealthSources tells the state of each source of the daemon, for example "live", "off" or "failed: <reason>".
// Hooks is "broken" (a hook binary is missing), "stale" (no hook call while sessions run), "live" or "off".
type HealthSources struct {
	Hooks string `json:"hooks"`
	Orca  string `json:"orca"`
	Hub   string `json:"hub"`
}

// Health is the answer of GET /v1/health. Uptime is in seconds.
type Health struct {
	OK      bool          `json:"ok"`
	Uptime  int64         `json:"uptime"`
	Sources HealthSources `json:"sources"`
}

// Events is the event log (vendors.Hints).
type Events interface {
	Page(after, limit int) vendors.EventsPage
}

// Sessions is the session book (session.Book).
type Sessions interface {
	All() []session.DaemonSession
	Get(id string) (session.DaemonSession, bool)
}

// HookSink takes the payload of `oversire hook <harness>` (sessionhooks.Ingest) and gives the answer.
type HookSink interface {
	Ingest(ctx context.Context, harness string, call session.HookCall) (session.HookAnswer, error)
}

// Verifier checks group credentials (fleet.Roster).
type Verifier interface {
	Verify(token string) (Caller, bool) // HMAC and revoked check, constant-time compare
	Revoked() <-chan string             // device ids, to close their sockets
	DeviceSeen(deviceID string)         // a call with the credential of the device came in
}

// Keys checks the MCP access keys (MCPKeys).
type Keys interface {
	Verify(token string) (Caller, bool)
}

type addrSource interface {
	Addrs(ctx context.Context) ([]netip.Addr, error)
}

// Server serves the local-hub API on loopback (no credential) and on each tailnet address (group credential,
// or the session cookie of a paired browser).
type Server struct {
	Log      *slog.Logger
	Stream   *Stream              // nil: GET /v1/stream answers 503
	Health   func() HealthSources // nil: each source is "off"
	Web      func() string        // the base of the web links; nil gives none
	Browsers Browsers             // nil: no browser session is valid
	Names    func() []string      // the tailnet names of this machine, for the Host list; nil gives none
	Keys     Keys                 // nil: no MCP access key is valid

	cfg      config.ServeConfig
	info     func() notify.DaemonInfo
	verifier Verifier
	events   Events
	sessions Sessions
	hooks    HookSink
	tailnet  addrSource
	now      func() time.Time
	started  time.Time

	loopMux *http.ServeMux
	netMux  *http.ServeMux

	mu      sync.Mutex
	routes  []Route
	web     []string
	port    int
	nets    map[netip.Addr]*http.Server
	clients map[*client]struct{}

	lastClient uint64 // the id of the newest client
	onScreen   []func(Screen)

	held       map[*websocket.Conn]Caller // the sockets of Hold
	drops      uint64                     // Drop and DropBrowsers calls
	dropped    map[string]uint64          // device id: the drops value of its last Drop
	webDropped uint64                     // the drops value of the last DropBrowsers
}

// NewServer makes the server with the built-in routes. v is nil before the machine has a group:
// then the Tailscale listener serves only the Public routes.
func NewServer(cfg config.ServeConfig, info func() notify.DaemonInfo, v Verifier, events Events, sessions Sessions, hooks HookSink) *Server {
	s := &Server{
		Log: slog.Default(), cfg: cfg, info: info, verifier: v, events: events, sessions: sessions, hooks: hooks,
		tailnet: NewTailnet(proc.Local{}), now: time.Now,
		loopMux: http.NewServeMux(), netMux: http.NewServeMux(),
		nets: map[netip.Addr]*http.Server{}, clients: map[*client]struct{}{},
		held: map[*websocket.Conn]Caller{}, dropped: map[string]uint64{},
	}
	s.started = s.now()
	s.Handle(
		Route{Pattern: "GET /v1/whoami", Access: Public, Handle: s.whoami},
		Route{Pattern: "GET /v1/health", Access: Member, Handle: s.health},
		Route{Pattern: "GET /v1/connect", Access: Member, Handle: s.connect},
		Route{Pattern: "GET /v1/stream", Access: Member, Handle: s.stream},
		Route{Pattern: "GET /v1/events", Access: Member, Handle: s.eventsPage},
		Route{Pattern: "POST /v1/ack", Access: Member, Handle: s.ack},
		Route{Pattern: "GET /v1/sessions", Access: Member, Handle: s.sessionList},
		Route{Pattern: "GET /v1/sessions/{id}", Access: Member, Handle: s.session},
		Route{Pattern: "POST /v1/hooks/{harness}", Access: HostOnly, Handle: s.hook},
	)
	return s
}

// Handle adds routes. A HostOnly route is not on the Tailscale listener, so it gets 404 there, unless a
// browser with full access can call it.
func (s *Server) Handle(routes ...Route) {
	s.mu.Lock()
	s.routes = append(s.routes, routes...)
	s.mu.Unlock()
	for _, r := range routes {
		s.loopMux.Handle(r.Pattern, s.onLoopback(r))
		if r.Access != HostOnly || slices.Contains(webHostRoutes, r.Pattern) {
			s.netMux.Handle(r.Pattern, s.onTailnet(r))
		}
	}
}

// HandleWeb mounts h on both listeners for each pattern in prefixes, with no credential check.
// The cap or the token of a request guards the page. The guard lets a browser request of the
// same origin through on these prefixes, with no CSRF header. A second call with the same pattern panics, as
// http.ServeMux does.
func (s *Server) HandleWeb(prefixes []string, h http.Handler) {
	s.mu.Lock()
	s.web = append(s.web, prefixes...)
	s.mu.Unlock()
	for _, pattern := range prefixes {
		s.loopMux.Handle(pattern, h)
		s.netMux.Handle(pattern, h)
	}
}

// isWeb tells if a path is under a prefix of HandleWeb. A pattern that ends with {$} matches only its exact path.
func (s *Server) isWeb(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, prefix := range s.web {
		exact, ok := strings.CutSuffix(prefix, "{$}")
		if ok && path == exact || !ok && strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// NotifyShim sends msg as a JSON text frame to each client of /v1/connect. A client with a full buffer drops it.
func (s *Server) NotifyShim(msg any) {
	b, err := json.Marshal(msg)
	if err != nil {
		s.Log.Error("notify", "err", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		if c.stream == nil {
			c.send(b)
		}
	}
}

// HasCaller tells if a connected WebSocket client matches. A client of /v1/stream counts after it told what it
// can show: else "events tail" looks like an open page.
func (s *Server) HasCaller(match func(Caller) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		if (c.stream == nil || c.screen != nil) && match(c.caller) {
			return true
		}
	}
	return false
}

// Listen gives the bound addresses. Tailscale is the first IPv4 tailnet address, else the first IPv6 one.
func (s *Server) Listen() fleet.DaemonListen {
	s.mu.Lock()
	defer s.mu.Unlock()
	var l fleet.DaemonListen
	if s.port == 0 {
		return l
	}
	l.Loopback = net.JoinHostPort("127.0.0.1", strconv.Itoa(s.port))
	addrs := make([]netip.Addr, 0, len(s.nets))
	for a := range s.nets {
		addrs = append(addrs, a)
	}
	slices.SortFunc(addrs, func(a, b netip.Addr) int {
		if a.Is4() != b.Is4() {
			if a.Is4() {
				return -1
			}
			return 1
		}
		return a.Compare(b)
	})
	if len(addrs) > 0 {
		l.Tailscale = netip.AddrPortFrom(addrs[0], uint16(s.port)).String()
	}
	return l
}

// Run binds 127.0.0.1 and [::1], and the tailnet addresses when Tailscale is on. It blocks until ctx is done.
func (s *Server) Run(ctx context.Context) error {
	ln4, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.cfg.ListenPort())))
	if err != nil {
		return fmt.Errorf("listen on loopback: %w", err)
	}
	port := ln4.Addr().(*net.TCPAddr).Port
	s.mu.Lock()
	s.port = port
	s.mu.Unlock()
	lns := []net.Listener{ln4}
	if ln6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port))); err == nil {
		lns = append(lns, ln6)
	} else {
		s.Log.Warn("no IPv6 loopback listener", "err", err) //nolint:sloglint // the line stays as it was
	}
	s.Log.Info("server listen", "port", port, "tailscale", s.cfg.UseTailscale()) //nolint:sloglint // the line stays as it was

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	handler := s.listener("loopback", s.guard(port, s.loopMux))
	errc := make(chan error, len(lns))
	var servers []*http.Server
	var wg sync.WaitGroup
	for _, ln := range lns {
		srv := newHTTPServer(handler)
		servers = append(servers, srv)
		wg.Go(func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		})
	}
	if s.verifier != nil {
		wg.Go(func() { s.revokeLoop(ctx) })
	}
	if s.cfg.UseTailscale() {
		wg.Go(func() { s.tailnetLoop(ctx) })
	}

	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	cancel()
	s.closeClients(websocket.StatusGoingAway, "daemon stop")
	stop, done := context.WithTimeout(context.Background(), 2*time.Second)
	defer done()
	for _, srv := range servers {
		_ = srv.Shutdown(stop)
	}
	wg.Wait()
	s.rebind(nil)
	return err
}

// listener is the handler of a listener.
func (s *Server) listener(via string, next http.Handler) http.Handler {
	return s.accessLog(via, apiHeaders(next))
}

func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
}

func (s *Server) tailnetLoop(ctx context.Context) {
	t := time.NewTicker(rebindEvery)
	defer t.Stop()
	for {
		if addrs, err := s.tailnet.Addrs(ctx); err != nil {
			s.Log.Debug("tailnet addresses", "err", err) //nolint:sloglint // the line stays as it was
		} else {
			s.rebind(addrs)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// rebind opens a listener for each new address and closes the listeners of the addresses that went away.
func (s *Server) rebind(addrs []netip.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := map[netip.Addr]bool{}
	for _, a := range addrs {
		if !a.IsValid() || a.IsUnspecified() {
			continue
		}
		want[a] = true
		if s.nets[a] != nil {
			continue
		}
		ln, err := net.Listen("tcp", netip.AddrPortFrom(a, uint16(s.port)).String())
		if err != nil {
			s.Log.Warn("tailnet listen", "addr", a, "err", err)
			continue
		}
		srv := newHTTPServer(s.listener("tailnet", s.netMux))
		s.nets[a] = srv
		s.Log.Info("tailnet listen", "addr", ln.Addr().String())
		go srv.Serve(ln) //nolint:errcheck // Close ends it
	}
	for a, srv := range s.nets {
		if !want[a] {
			_ = srv.Close()
			delete(s.nets, a)
			s.Log.Info("tailnet close", "addr", a)
		}
	}
}

func (s *Server) revokeLoop(ctx context.Context) {
	revoked := s.verifier.Revoked()
	for {
		select {
		case <-ctx.Done():
			return
		case id, ok := <-revoked:
			if !ok {
				return
			}
			s.Drop(id)
		}
	}
}

// Drop closes the sockets of the device id with CloseRevoked.
func (s *Server) Drop(deviceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drops++
	s.dropped[deviceID] = s.drops
	s.closeLocked(func(c Caller) bool { return !c.Loopback && c.DeviceID == deviceID })
}

// DropBrowsers closes the sockets of each paired browser with CloseRevoked, for example when the home moves.
func (s *Server) DropBrowsers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drops++
	s.webDropped = s.drops
	s.closeLocked(func(c Caller) bool { return !c.Loopback && c.IsWeb() })
}

func (s *Server) closeLocked(match func(Caller) bool) {
	for c := range s.clients {
		if match(c.caller) {
			go c.conn.Close(app.CloseRevoked, "device revoked")
		}
	}
	for conn, c := range s.held {
		if match(c) {
			go conn.Close(app.CloseRevoked, "device revoked")
		}
	}
}

// Hold keeps the socket conn of the caller c, so that Drop closes it. Call release when the socket ends.
func (s *Server) Hold(c Caller, conn *websocket.Conn) (release func()) {
	s.mu.Lock()
	stale := s.staleLocked(c)
	if !stale {
		s.held[conn] = c
	}
	s.mu.Unlock()
	if stale {
		// Close before Hold returns, so that the handler reads no message of a revoked caller.
		_ = conn.Close(app.CloseRevoked, "device revoked")
	}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.held, conn)
	}
}

// staleLocked tells if Drop or DropBrowsers ran for c after the server checked its credential.
func (s *Server) staleLocked(c Caller) bool {
	return !c.Loopback && (c.DeviceID != "" && s.dropped[c.DeviceID] > c.Drops || c.IsWeb() && s.webDropped > c.Drops)
}

// dropCount gives the number of Drop and DropBrowsers calls until now. A request reads it before its credential check.
func (s *Server) dropCount() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.drops
}

func (s *Server) closeClients(code websocket.StatusCode, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		go c.conn.Close(code, reason)
	}
}

// guard stops calls from web pages on loopback: an Origin, a Host of another name (DNS rebinding), a write that
// is not JSON, or a proxy header. A browser on /v1 must pass browserRefusal.
// A page path (a prefix of HandleWeb) takes a same-origin request with an Origin and a write with no JSON content type: the host page
// posts a comment from the daemon origin. On each other path, a browser fetch (Sec-Fetch-Site same-origin, same-site or
// cross-site) gets 403. A DELETE on /v1/mcp has no body: an AI client ends its session with it and gets 405.
func (s *Server) guard(port int, next http.Handler) http.Handler {
	hosts := loopbackHosts(port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if proxied(r.Header) {
			WriteError(w, http.StatusForbidden, "proxy headers not allowed")
			return
		}
		origin := r.Header.Get("Origin")
		if s.isWeb(r.URL.Path) {
			guardPage(w, r, hosts, next)
			return
		}
		_, pattern := s.loopMux.Handler(r)
		route := s.route(pattern)
		if isAPI(r) && fromBrowser(r, false) {
			if why := browserRefusal(r, "http", hosts, route); why != "" {
				WriteError(w, http.StatusForbidden, why)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		switch {
		case origin != "":
			WriteError(w, http.StatusForbidden, "origin not allowed")
		case !slices.Contains(hosts, strings.ToLower(r.Host)):
			WriteError(w, http.StatusForbidden, "host not allowed")
		case writes(r.Method) && !takesBody(r, route) && !(r.Method == http.MethodDelete && r.URL.Path == "/v1/mcp"): //nolint:staticcheck // the rule stays as it was
			WriteError(w, http.StatusForbidden, "content type must be application/json")
		case browserFetch(r.Header.Get("Sec-Fetch-Site")) && !opensLink(r):
			WriteError(w, http.StatusForbidden, "browser fetch not allowed")
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// guardPage is the guard of a page path: a prefix of HandleWeb.
func guardPage(w http.ResponseWriter, r *http.Request, hosts []string, next http.Handler) {
	origin := r.Header.Get("Origin")
	switch {
	case origin == "null" && nullOriginRead(r):
		// A sandboxed page (a canvas viewer, a board, a plain page) sends Origin: null for its
		// module scripts and its fetches. These paths serve signed content and the public library,
		// with no writes, so a read passes.
		next.ServeHTTP(w, r)
	case origin != "" && origin != "http://"+r.Host:
		WriteError(w, http.StatusForbidden, "origin not allowed")
	case !slices.Contains(hosts, strings.ToLower(r.Host)):
		WriteError(w, http.StatusForbidden, "host not allowed")
	default:
		next.ServeHTTP(w, r)
	}
}

// opensLink tells that a person opens a /go/ link: the only page of another site that the daemon takes.
func opensLink(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/go/") && r.Header.Get("Sec-Fetch-Mode") == "navigate"
}

// route gives the route of a pattern. No route gives the zero Route.
func (s *Server) route(pattern string) Route {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := slices.IndexFunc(s.routes, func(r Route) bool { return r.Pattern == pattern }); n >= 0 {
		return s.routes[n]
	}
	return Route{}
}

// nullOriginRead tells if a request with Origin: null is a read of the content of a page or of
// the public library: GET or HEAD on /a/ or /_t/. Each other path and method stays refused.
func nullOriginRead(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return strings.HasPrefix(r.URL.Path, "/a/") || strings.HasPrefix(r.URL.Path, "/_t/")
}

func (s *Server) onLoopback(route Route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		obs.Current(req.Context()).Rename("request", route.Pattern)
		c := Caller{Loopback: true}
		if person, ok := req.Context().Value(personKey{}).(Caller); ok {
			c = person
		} else if isAPI(req) && fromBrowser(req, false) {
			c.Kind, c.Access = string(fleet.DeviceWeb), fleet.WebFull
			if !webAllows(w, req, c, route) {
				return
			}
			setCaller(req.Context(), "web")
		}
		route.Handle(w, req.WithContext(WithCaller(req.Context(), c)))
	})
}

func (s *Server) onTailnet(route Route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		obs.Current(req.Context()).Rename("request", route.Pattern)
		token := ""
		if isAPI(req) {
			token = s.SessionToken(req)
			if fromBrowser(req, token != "") {
				scheme, hosts := s.remote(req)
				if why := browserRefusal(req, scheme, hosts, route); why != "" {
					WriteError(w, http.StatusForbidden, why)
					return
				}
			}
		}
		drops := s.dropCount()
		c, ok := s.tailnetCaller(req, route, token)
		c.Drops = drops
		if ok && c.DeviceID != "" && s.verifier != nil {
			s.verifier.DeviceSeen(c.DeviceID)
		}
		web := ok && c.IsWeb()
		if !admits(w, req, c, route, ok, web, token) {
			return
		}
		if ok {
			if ap, err := netip.ParseAddrPort(req.RemoteAddr); err == nil {
				c.Addr = ap.Addr().Unmap()
			}
			setCaller(req.Context(), c.Name)
			req = req.WithContext(WithCaller(req.Context(), c))
		}
		route.Handle(w, req)
	})
}

// tailnetCaller checks the credential of a request on the tailnet. token is the session cookie of a browser.
func (s *Server) tailnetCaller(req *http.Request, route Route, token string) (Caller, bool) {
	if token != "" {
		return s.verifyBrowser(token)
	}
	c, ok := s.verify(req)
	// An access key counts only on a route that takes it.
	if !ok && route.Keys && s.Keys != nil {
		return s.Keys.Verify(bearer(req))
	}
	return c, ok
}

// admits applies the access level of the route and the rights of a browser to the caller c. ok tells that c has a
// valid credential, web that it is a browser, token is the session cookie. It writes the refusal.
func admits(w http.ResponseWriter, req *http.Request, c Caller, route Route, ok, web bool, token string) bool {
	switch {
	case route.Access == HostOnly && !web:
		http.NotFound(w, req)
		return false
	case route.Access == Member && !ok:
		WriteError(w, http.StatusUnauthorized, "unauthorized")
		return false
	case route.Access == LoopbackOnly && !ok && req.Header.Get("Authorization") == "" && token == "":
		http.NotFound(w, req)
		return false
	case route.Access == LoopbackOnly && !ok:
		WriteError(w, http.StatusUnauthorized, "unauthorized")
		return false
	case route.Access == LoopbackOnly && !c.IsCLI() && !web:
		http.NotFound(w, req)
		return false
	}
	return !web || webAllows(w, req, c, route)
}

func (s *Server) verify(r *http.Request) (Caller, bool) {
	token := bearer(r)
	if token == "" || s.verifier == nil {
		return Caller{}, false
	}
	c, ok := s.verifier.Verify(token)
	c.Loopback = false
	return c, ok
}

// bearer gives the token of the Authorization header, or "".
func bearer(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == r.Header.Get("Authorization") {
		return ""
	}
	return token
}

// IsOwnAddr is true for a loopback address and for a tailnet address of this machine.
func (s *Server) IsOwnAddr(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.nets[a]
	return ok
}

func (s *Server) whoami(w http.ResponseWriter, r *http.Request) {
	d := s.info()
	d.Listen = s.Listen()
	if s.Web != nil {
		d.Listen.Web = s.Web()
	}
	d.Device = ""
	if c, ok := CallerFrom(r.Context()); ok {
		d.Device = c.DeviceID
	}
	WriteJSON(w, http.StatusOK, d)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	src := HealthSources{Hooks: "off", Orca: "off", Hub: "off"}
	if s.Health != nil {
		src = s.Health()
	}
	WriteJSON(w, http.StatusOK, Health{OK: true, Uptime: int64(s.now().Sub(s.started).Seconds()), Sources: src})
}

func (s *Server) eventsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if sc := q.Get("schema"); sc != "" && sc != "1" {
		WriteError(w, http.StatusBadRequest, "unknown schema "+sc)
		return
	}
	after, _ := strconv.Atoi(q.Get("after"))
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil {
		limit = pageLimit
	}
	WriteJSON(w, http.StatusOK, s.events.Page(max(after, 0), min(max(limit, 1), pageLimit)))
}

func (s *Server) ack(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Seq *int64 `json:"seq"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSmallBody)).Decode(&body); err != nil || body.Seq == nil || *body.Seq < 0 {
		WriteError(w, http.StatusBadRequest, "bad seq")
		return
	}
	WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// sessionSchema reads the schema of a session route. Empty is 2. Only the last two numbers, 2 and 3, are valid.
func sessionSchema(w http.ResponseWriter, r *http.Request) (int, bool) {
	switch q := r.URL.Query().Get("schema"); q {
	case "", "2":
		return 2, true
	case "3":
		return 3, true
	default:
		WriteError(w, http.StatusBadRequest, "unknown schema "+q)
		return 0, false
	}
}

func (s *Server) sessionList(w http.ResponseWriter, r *http.Request) {
	schema, ok := sessionSchema(w, r)
	if !ok {
		return
	}
	all := append([]session.DaemonSession(nil), s.sessions.All()...)
	if all == nil {
		all = []session.DaemonSession{}
	}
	for i := range all {
		all[i] = all[i].ForSchema(schema)
	}
	WriteJSON(w, http.StatusOK, session.DaemonSessionsPage{Sessions: all})
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	schema, ok := sessionSchema(w, r)
	if !ok {
		return
	}
	ses, ok := s.sessions.Get(r.PathValue("id"))
	if !ok {
		WriteError(w, http.StatusNotFound, "no session")
		return
	}
	WriteJSON(w, http.StatusOK, ses.ForSchema(schema))
}

func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	if s.hooks == nil {
		WriteError(w, http.StatusServiceUnavailable, "hooks are off")
		return
	}
	var call session.HookCall
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHookBody)).Decode(&call); err != nil {
		WriteError(w, http.StatusBadRequest, "bad hook call")
		return
	}
	answer, err := s.hooks.Ingest(r.Context(), r.PathValue("harness"), call)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// connect is the socket of the shim. It gets the frames statusLight, notice, noticeRemoved, openRoute and group,
// and it gets "pong" for "ping".
func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	caller, _ := CallerFrom(r.Context())
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &client{conn: conn, caller: caller, out: make(chan []byte, 16)}
	if !s.join(c) {
		return
	}
	defer s.leave(c)
	go c.writeLoop(ctx, cancel)
	for {
		rctx, done := context.WithTimeout(ctx, socketIdle)
		typ, data, err := conn.Read(rctx)
		done()
		if err != nil {
			return
		}
		switch {
		case typ != websocket.MessageText:
		case string(data) == "ping":
			c.send([]byte("pong"))
		default:
			s.clientState(c, data)
		}
	}
}

// stream is the socket of a page: the protocol of internal/server.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	if s.Stream == nil {
		WriteError(w, http.StatusServiceUnavailable, "The live stream is not available.")
		return
	}
	caller, _ := CallerFrom(r.Context())
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c := &client{conn: conn, caller: caller, stream: NewClient()}
	if !s.join(c) {
		return
	}
	defer s.leave(c)
	err = s.Stream.Serve(context.Background(), conn, c.stream, func(data []byte) { s.clientState(c, data) })
	s.Log.Debug("a stream ends", "err", err) //nolint:sloglint // the line stays as it was
}

// WebReportRoute takes the failures of the pages. Only a browser calls it.
func WebReportRoute(book *ReportBook) Route {
	return Route{Pattern: "POST /v1/web-reports", Access: Member, Handle: func(w http.ResponseWriter, r *http.Request) {
		c, _ := CallerFrom(r.Context())
		if !c.IsWeb() {
			http.NotFound(w, r)
			return
		}
		var in WebReports
		err := ReadJSON(r, MaxReportBody, &in)
		if err == nil {
			err = book.Add(r.Context(), cmp.Or(c.DeviceID, "loopback"), in)
		}
		switch {
		case errors.Is(err, ErrTooMany):
			WriteError(w, http.StatusTooManyRequests, err.Error())
		case errors.Is(err, ErrTooLarge):
			WriteError(w, http.StatusRequestEntityTooLarge, err.Error())
		case err != nil:
			WriteError(w, http.StatusBadRequest, err.Error())
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}}
}

// RoutePattern gives the pattern of the route of a call, or "" when no route matches.
func (s *Server) RoutePattern(method, path string) string {
	_, pattern := s.loopMux.Handler(&http.Request{Method: method, Host: "localhost", URL: &url.URL{Path: path}})
	return pattern
}

// join adds a socket. False: the access of its caller changed after the check, and the socket is closed.
func (s *Server) join(c *client) bool {
	s.mu.Lock()
	if s.staleLocked(c.caller) {
		s.mu.Unlock()
		_ = c.conn.Close(app.CloseRevoked, "device revoked")
		return false
	}
	defer s.mu.Unlock()
	s.lastClient++
	c.id = s.lastClient
	s.clients[c] = struct{}{}
	return true
}

func (s *Server) leave(c *client) {
	s.mu.Lock()
	delete(s.clients, c)
	s.mu.Unlock()
	_ = c.conn.CloseNow()
}

// client is one WebSocket connection, of /v1/connect or of /v1/stream.
type client struct {
	conn   *websocket.Conn
	caller Caller
	out    chan []byte // nil on /v1/stream
	stream *Client     // nil on /v1/connect
	id     uint64
	screen *Screen // nil until the client sends its state
}

// send gives the frame b to the client. False: the buffer is full. /v1/connect drops the frame then.
// /v1/stream closes the socket.
func (c *client) send(b []byte) bool {
	if c.stream != nil {
		return c.stream.Send(b)
	}
	select {
	case c.out <- b:
		return true
	default:
		return false
	}
}

func (c *client) writeLoop(ctx context.Context, cancel func()) {
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-c.out:
			wctx, done := context.WithTimeout(ctx, 5*time.Second)
			err := c.conn.Write(wctx, websocket.MessageText, b)
			done()
			if err != nil {
				cancel()
				return
			}
		}
	}
}
