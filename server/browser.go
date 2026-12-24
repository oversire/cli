package server

import (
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
func browserRefusal(r *http.Request, scheme string, hosts []string, images bool) string {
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
	case writes(r.Method) && !takesBody(r, images):
		return "content type must be application/json"
	}
	return ""
}

// takesBody tells if a write has a content type that the route takes. images is Route.Images.
func takesBody(r *http.Request, images bool) bool {
	t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && (t == "application/json" || images && (t == "image/png" || t == "image/jpeg"))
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

// PageOrigin gives the origin of a page request whose Host is in a list of the listeners, else "".
func (s *Server) PageOrigin(r *http.Request) string {
	host := strings.ToLower(r.Host)
	if !slices.Contains(loopbackHosts(s.listenPort()), host) && !slices.Contains(s.tailnetHosts(), host) {
		return ""
	}
	return "http://" + host
}

// sessionToken gives the token of the session cookie of a request with no Authorization header.
func (s *Server) sessionToken(r *http.Request) string {
	if r.Header.Get("Authorization") != "" {
		return ""
	}
	c, err := r.Cookie("oversire_" + strconv.Itoa(s.listenPort()))
	if err != nil {
		return ""
	}
	return c.Value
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
