package server

import (
	"context"
	"maps"
	"mime"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/wire"
)

// CSRFHeader is on each /v1 request of the web app. A page of another origin cannot set it, because the
// daemon answers no preflight.
const CSRFHeader = "X-OverSire-CSRF"

// HTTPSPort is the port of `tailscale serve` for the web app.
const HTTPSPort = 7443

// httpsKey marks a request of the Proxied handler.
type httpsKey struct{}

func viaHTTPS(r *http.Request) bool { return r.Context().Value(httpsKey{}) != nil }

// Browsers checks the session token of a paired browser.
type Browsers interface {
	Verify(token string) (Caller, bool)
}

func isAPI(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/v1/") }

// fromBrowser tells if a /v1 request comes from a web page. cookie tells that it has the session cookie.
func fromBrowser(r *http.Request, cookie bool) bool {
	return r.Header.Get("Origin") != "" || browserFetch(r.Header.Get("Sec-Fetch-Site")) || cookie
}

// browserFetch tells if a header of Sec-Fetch-Site names a fetch from a browser page.
func browserFetch(site string) bool {
	return site == "same-origin" || site == "same-site" || site == "cross-site"
}

// browserRefusal gives why a browser request on /v1 breaks the rules, or "". hosts is the Host list of
// the listener. A page of another origin, and a name that points at this machine (DNS rebinding), fail here.
func browserRefusal(r *http.Request, scheme string, hosts []string, route Route) string {
	origin, site := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
	// A page cannot set the Upgrade header of a fetch, and new WebSocket sets no header. So the Origin
	// guards a WebSocket, and CSRFHeader guards each other request.
	upgrade := r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	switch {
	case !slices.Contains(hosts, strings.ToLower(r.Host)):
		return "host not allowed"
	case origin != "" && origin != scheme+"://"+r.Host, upgrade && origin == "":
		return "origin not allowed"
	case site != "" && site != "same-origin":
		return "browser fetch not allowed"
	case !upgrade && r.Header.Get(CSRFHeader) != "1":
		return "the request needs the header " + CSRFHeader
	case writes(r.Method) && !takesBody(r, route):
		return "content type must be application/json"
	}
	return ""
}

// takesBody tells if a write has a content type that the route takes.
func takesBody(r *http.Request, route Route) bool {
	t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && (t == "application/json" || route.Images && (t == "image/png" || t == "image/jpeg") ||
		route.Bytes && t == "application/octet-stream")
}

// proxied tells if a request has a header of a reverse proxy. The loopback listener refuses it: else a
// proxy gives the rights of loopback to a remote caller.
func proxied(h http.Header) bool {
	return slices.ContainsFunc([]string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded", "Tailscale-User-Login"},
		func(name string) bool { return h.Values(name) != nil })
}

// apiHeaders keeps a browser from running or embedding an answer of /v1: an answer can hold text of an agent.
func apiHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPI(r) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Content-Security-Policy", "sandbox")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
		}
		next.ServeHTTP(w, r)
	})
}

func loopbackHosts(port int) []string {
	p := strconv.Itoa(port)
	return []string{"127.0.0.1:" + p, "[::1]:" + p, "localhost:" + p}
}

// tailnetHosts is the Host list of the tailnet listeners: each address and each name of this machine, with the port.
func (s *Server) tailnetHosts() []string {
	var names []string
	if s.Names != nil {
		names = s.Names()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var hosts []string
	for a := range s.nets {
		hosts = append(hosts, netip.AddrPortFrom(a, uint16(s.port)).String())
	}
	for _, n := range names {
		hosts = append(hosts, strings.ToLower(n)+":"+strconv.Itoa(s.port))
	}
	return hosts
}

func (s *Server) listenPort() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.port
}

// HTTPSHost gives the Host of the web app behind `tailscale serve`, or "" with no MagicDNS name.
func (s *Server) HTTPSHost() string {
	if s.Names == nil {
		return ""
	}
	names := s.Names()
	if len(names) == 0 {
		return ""
	}
	return strings.ToLower(names[0]) + ":" + strconv.Itoa(HTTPSPort)
}

// remote gives the scheme and the Host list of the listener of r, for a request that is not on loopback.
func (s *Server) remote(r *http.Request) (scheme string, hosts []string) {
	if !viaHTTPS(r) {
		return "http", s.tailnetHosts()
	}
	if host := s.HTTPSHost(); host != "" {
		return "https", []string{host}
	}
	return "https", nil
}

// Proxied gives the tailnet routes for `tailscale serve`, the TLS proxy of this machine. A request has the
// rules of the tailnet and never those of loopback. Its client address is the last value of X-Forwarded-For.
// That address must be in the tailnet, because Tailscale Funnel brings public addresses.
func (s *Server) Proxied() http.Handler {
	next := s.listener("https", s.netMux)
	refuse := s.listener("https", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		WriteError(w, http.StatusForbidden, "only a tailnet client can use this port")
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var client netip.Addr
		if v := r.Header.Values("X-Forwarded-For"); len(v) > 0 {
			last := v[len(v)-1]
			client, _ = netip.ParseAddr(strings.TrimSpace(last[strings.LastIndex(last, ",")+1:]))
			client = client.Unmap()
		}
		if !slices.Equal(r.Header.Values("X-Forwarded-Proto"), []string{"https"}) || !inTailnet(client) {
			refuse.ServeHTTP(w, r)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), httpsKey{}, true))
		r.RemoteAddr = netip.AddrPortFrom(client, 0).String()
		next.ServeHTTP(w, r)
	})
}

// PageOrigin gives the origin of a page request whose Host is in a list of its listener, else "".
func (s *Server) PageOrigin(r *http.Request) string {
	host := strings.ToLower(r.Host)
	scheme, hosts := s.remote(r)
	if !viaHTTPS(r) {
		hosts = append(hosts, loopbackHosts(s.listenPort())...)
	}
	if !slices.Contains(hosts, host) {
		return ""
	}
	return scheme + "://" + host
}

// SessionToken gives the token of the session cookie of a request with no Authorization header.
func (s *Server) SessionToken(r *http.Request) string {
	if r.Header.Get("Authorization") != "" {
		return ""
	}
	c, err := r.Cookie(s.cookie(r).Name)
	if err != nil {
		return ""
	}
	return c.Value
}

// cookie gives the session cookie of the listener of r, with no value. This is the only place with its name and flags.
func (s *Server) cookie(r *http.Request) *http.Cookie {
	c := &http.Cookie{Name: "oversire_" + strconv.Itoa(s.listenPort()), Path: "/v1", HttpOnly: true, SameSite: http.SameSiteStrictMode}
	if viaHTTPS(r) {
		c.Name, c.Secure = "__Secure-"+c.Name, true
	}
	return c
}

// sessionLife is the Max-Age of the session cookie. Each GET /v1/web/session sets it again.
const sessionLife = 90 * 24 * 60 * 60

// SetWebCookie gives the browser of r its session token.
func (s *Server) SetWebCookie(w http.ResponseWriter, r *http.Request, token string) {
	c := s.cookie(r)
	c.Value, c.MaxAge = token, sessionLife
	http.SetCookie(w, c)
}

// ClearWebCookie removes the session cookie from the browser of r.
func (s *Server) ClearWebCookie(w http.ResponseWriter, r *http.Request) {
	c := s.cookie(r)
	c.MaxAge = -1
	http.SetCookie(w, c)
}

// PageURL gives the address of the web app on the tailnet, or "" when the daemon has no tailnet listener.
func (s *Server) PageURL() string {
	var names []string
	if s.Names != nil {
		names = s.Names()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	addrs := slices.SortedFunc(maps.Keys(s.nets), netip.Addr.Compare) // IPv4 comes first
	if len(addrs) == 0 {
		return ""
	}
	if len(names) > 0 {
		return "http://" + strings.ToLower(names[0]) + ":" + strconv.Itoa(s.port) + "/ui/"
	}
	return "http://" + netip.AddrPortFrom(addrs[0], uint16(s.port)).String() + "/ui/"
}

// verifyBrowser gives the caller of a session token.
func (s *Server) verifyBrowser(token string) (Caller, bool) {
	if s.Browsers == nil {
		return Caller{}, false
	}
	c, ok := s.Browsers.Verify(token)
	c.Kind, c.Loopback = string(wire.DeviceWeb), false
	return c, ok
}
