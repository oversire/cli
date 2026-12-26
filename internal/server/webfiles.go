package server

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// Scripts come only from /ui/: the artifact pages of agents have the same origin. Inline style is for bar widths
// and the terminal.
const webCSP = "default-src 'self'; script-src %s; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
	"font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// The MIME table of the OS is not used: Windows gives wrong types.
var webTypes = map[string]string{ //nolint:gochecknoglobals // a constant table
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".html":  "text/html; charset=utf-8",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
	".txt":   "text/plain; charset=utf-8",
}

const noBuild = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>OverSire: no web app</title>
<style>:root{color-scheme:light dark}body{font:15px/1.5 system-ui,sans-serif;margin:2rem;max-width:40rem}</style></head>
<body><h1>This daemon has no web app</h1>
<p>Build the web app, then build the daemon again. In the <code>cli</code> folder, run:</p>
<pre><code>cd web &amp;&amp; npm ci &amp;&amp; npm run build</code></pre>
</body></html>
`

// NewWebApp serves the web app of files under /ui/, and sends / to it. Each path that is not a
// file of the build gives index.html, so each page of the app has a URL. origin gives the origin of a request
// with a known Host, else "": then no script runs.
func NewWebApp(files fs.FS, origin func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		scripts := "'none'"
		if o := origin(r); o != "" {
			scripts = o + "/ui/"
		}
		h.Set("Content-Security-Policy", fmt.Sprintf(webCSP, scripts))
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/ui/", http.StatusFound)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/ui/")
		hashed := strings.HasPrefix(name, "assets/")
		b, err := fs.ReadFile(files, name)
		if err != nil {
			if hashed {
				http.NotFound(w, r)
				return
			}
			name = "index.html"
			if b, err = fs.ReadFile(files, name); err != nil {
				h.Set("Content-Type", webTypes[".html"])
				h.Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(noBuild))
				return
			}
		}
		if t := webTypes[path.Ext(name)]; t != "" {
			h.Set("Content-Type", t)
		} else {
			h.Set("Content-Type", "application/octet-stream")
		}
		switch {
		case hashed:
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		case name == "index.html":
			h.Set("Cache-Control", "no-store")
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	})
}
