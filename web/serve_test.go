package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// origin knows the Host of httptest.NewRequest only.
func origin(r *http.Request) string {
	if r.Host != "example.com" {
		return ""
	}
	return "http://example.com"
}

func TestWebHandler(t *testing.T) {
	built := fstest.MapFS{
		"index.html":         {Data: []byte("<!doctype html>app")},
		"assets/app-1a2b.js": {Data: []byte("js")},
		"assets/a.css":       {Data: []byte("css")},
		"assets/f.woff2":     {Data: []byte("font")},
		"licenses/OFL.txt":   {Data: []byte("license")},
		"icon.svg":           {Data: []byte("<svg/>")},
	}
	const forever = "public, max-age=31536000, immutable"
	for _, c := range []struct {
		name, method, path string
		files              fs.FS
		code               int
		body, kind, cache  string
		location           string
	}{
		{name: "root redirects", path: "/", code: 302, location: "/ui/"},
		{name: "start", path: "/ui/", code: 200, body: "app", kind: "text/html", cache: "no-store"},
		{name: "deep path", path: "/ui/item/OVERSIRE-1/plan", code: 200, body: "app", kind: "text/html", cache: "no-store"},
		{name: "index by name", path: "/ui/index.html", code: 200, body: "app", kind: "text/html", cache: "no-store"},
		{name: "script", path: "/ui/assets/app-1a2b.js", code: 200, body: "js", kind: "text/javascript", cache: forever},
		{name: "style", path: "/ui/assets/a.css", code: 200, body: "css", kind: "text/css", cache: forever},
		{name: "font", path: "/ui/assets/f.woff2", code: 200, body: "font", kind: "font/woff2", cache: forever},
		{name: "license", path: "/ui/licenses/OFL.txt", code: 200, body: "license", kind: "text/plain"},
		{name: "icon", path: "/ui/icon.svg", code: 200, body: "<svg/>", kind: "image/svg+xml"},
		{name: "head", method: "HEAD", path: "/ui/", code: 200, kind: "text/html", cache: "no-store"},
		{name: "missing asset", path: "/ui/assets/old.js", code: 404},
		{name: "write", method: "POST", path: "/ui/", code: 405},
		{name: "no build", path: "/ui/work", files: fstest.MapFS{".gitkeep": {}}, code: 503, body: "npm ci &amp;&amp; npm run build", kind: "text/html", cache: "no-store"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.files == nil {
				c.files = built
			}
			if c.method == "" {
				c.method = "GET"
			}
			w := httptest.NewRecorder()
			NewHandler(c.files, origin).ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
			h := w.Header()
			if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
				t.Errorf("%d %q", w.Code, w.Body)
			}
			if !strings.HasPrefix(h.Get("Content-Type"), c.kind) || h.Get("Cache-Control") != c.cache || h.Get("Location") != c.location {
				t.Errorf("type %q, cache %q, location %q", h.Get("Content-Type"), h.Get("Cache-Control"), h.Get("Location"))
			}
			if !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'self'") || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("headers %v", h)
			}
		})
	}
	get := func(host string) http.Header {
		r := httptest.NewRequest("GET", "/ui/", nil)
		r.Host = host
		w := httptest.NewRecorder()
		NewHandler(built, origin).ServeHTTP(w, r)
		return w.Header()
	}
	// No page of another origin frames the app or keeps a handle on its window.
	t.Run("headers", func(t *testing.T) {
		h := get("example.com")
		if !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") || h.Get("Cross-Origin-Opener-Policy") != "same-origin" {
			t.Errorf("headers %v", h)
		}
	})
	// The artifact pages of agents have the same origin, so 'self' would let the app run their scripts.
	t.Run("script-src", func(t *testing.T) {
		for host, want := range map[string]string{"example.com": "script-src http://example.com/ui/;", "evil.example": "script-src 'none';"} {
			if csp := get(host).Get("Content-Security-Policy"); !strings.Contains(csp, want) {
				t.Errorf("%s: %q", host, csp)
			}
		}
	})
}

// The release sets OVERSIRE_REQUIRE_UI, so a binary with no web app cannot ship.
func TestUIBuilt(t *testing.T) {
	if _, err := fs.Stat(Dist(), "index.html"); err != nil {
		if os.Getenv("OVERSIRE_REQUIRE_UI") == "1" {
			t.Fatal("web/dist has no build:", err)
		}
		t.Skip("no web build")
	}
	w := httptest.NewRecorder()
	NewHandler(Dist(), origin).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ui/", nil))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
}
