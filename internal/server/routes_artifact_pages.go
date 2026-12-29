package server

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
)

// servePage serves the host page in place: the address bar keeps its link, and each load makes a new page.
func (h *ArtifactRoutes) servePage(w http.ResponseWriter, r *http.Request, rec artifact.Record, v artifact.PageView, viewer string) error {
	cap, opts, err := h.s.HostPage(r.Context(), rec, v, viewer)
	if err != nil {
		return err
	}
	// A reload makes a new cap, so no cache may keep the page of an old cap.
	w.Header().Set("Cache-Control", "no-store")
	if viewer == "owner" {
		w = ownFrame{w}
	}
	return h.s.Host().ServeHost(w, r, cap, opts)
}

// ownFrame lets the UI, which has the same origin, show an owner page in a frame.
type ownFrame struct{ http.ResponseWriter }

// WriteHeader replaces the frame headers here: the library sets DENY just before it writes.
func (w ownFrame) WriteHeader(code int) {
	frameSelf(w.Header())
	w.ResponseWriter.WriteHeader(code)
}

func frameSelf(h http.Header) {
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Security-Policy", h.Get("Content-Security-Policy")+"; frame-ancestors 'self'")
}

// stableRoute serves the newest state in place, so the address bar keeps the stable link. A
// valid draft gives the follow page. A draft that waits for its first edit gives the waiting
// page. A draft that is not a bundle gives the waiting page before the first version, then the
// fixed view of the newest version. A record with no draft folder follows its newest version,
// with no stream.
func (h *ArtifactRoutes) stableRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	newest := rec.LatestVersion()
	if !h.s.HasDraft(rec.ID) {
		if err := h.servePage(w, r, rec, artifact.PageView{N: newest, Follow: true}, "owner"); err != nil {
			http.NotFound(w, r)
		}
		return
	}
	if h.s.Waiting(rec) {
		h.waitingPage(w, r, rec, token)
		return
	}
	err := h.servePage(w, r, rec, artifact.PageView{N: 1, Draft: true, Follow: true}, "owner")
	if err == nil {
		return
	}
	var invalid *artifacts.InvalidError
	if !errors.As(err, &invalid) {
		http.Error(w, "the draft could not be read", http.StatusNotFound)
		return
	}
	if newest == 0 {
		h.waitingPage(w, r, rec, token)
		return
	}
	if err := h.servePage(w, r, rec, artifact.PageView{N: newest}, "owner"); err != nil {
		http.NotFound(w, r)
	}
}

// versionRoute serves the host page of version n of an artifact in place: a fixed view.
func (h *ArtifactRoutes) versionRoute(w http.ResponseWriter, r *http.Request) {
	token, raw := r.PathValue("token"), r.PathValue("n")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || !rec.HasVersion(n) {
		http.NotFound(w, r)
		return
	}
	if err := h.servePage(w, r, rec, artifact.PageView{N: n}, "owner"); err != nil {
		http.NotFound(w, r)
	}
}

// liveRoute sends the old live link to the stable link, which shows the newest state. The
// query of the request stays. An unknown token is a 404.
func (h *ArtifactRoutes) liveRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if _, ok := h.s.ByToken(token); !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, (&url.URL{Path: "/artifacts/" + token, RawQuery: r.URL.RawQuery}).String(), http.StatusSeeOther)
}

// stateRoute answers whether a draft still waits: its entry file is the starter, or the draft is
// not valid. The waiting page reads it on each files event and loads again when the wait ends.
func (h *ArtifactRoutes) stateRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	dir := h.s.DraftDir(rec.ID)
	if _, err := os.Stat(dir); err != nil {
		http.NotFound(w, r)
		return
	}
	waiting := h.s.Waiting(rec)
	if !waiting {
		_, err := artifacts.Check(r.Context(), os.DirFS(dir), artifacts.CheckOptions{})
		var invalid *artifacts.InvalidError
		waiting = errors.As(err, &invalid)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = fmt.Fprintf(w, "{\"waiting\":%t}", waiting)
	}
}

// eventsRoute serves the SSE stream of the draft of an artifact.
func (h *ArtifactRoutes) eventsRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	if _, err := os.Stat(h.s.DraftDir(rec.ID)); err != nil {
		http.NotFound(w, r)
		return
	}
	hub, release := h.s.DraftStream(rec)
	hub.ServeHTTP(w, r)
	release()
}

// waitingPage answers the page that a viewer sees while a draft still shows its starter, or
// before its first valid file lands. It listens to the change stream and loads again when the
// state route says that the wait ended.
func (h *ArtifactRoutes) waitingPage(w http.ResponseWriter, r *http.Request, rec artifact.Record, token string) {
	nonce := randomNonce()
	reload := "/artifacts/" + token + "/events"
	state := "/artifacts/" + token + "/state"
	body := waitingHTML(html.EscapeString(titleOf(rec)), html.EscapeString(rec.Name), reload, state, nonce)
	// A CSP source needs a host: the browser ignores a path alone.
	origin := "http://" + r.Host
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		origin = "https://" + r.Host
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("Content-Security-Policy", fmt.Sprintf(
		"default-src 'none'; script-src 'nonce-%s'; style-src 'unsafe-inline'; connect-src %s %s; img-src data:; base-uri 'none'; form-action 'none'", nonce, origin+reload, origin+state))
	frameSelf(hdr)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}

func titleOf(rec artifact.Record) string {
	if rec.Title != "" {
		return rec.Title
	}
	return rec.Name
}

func randomNonce() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "0000000000000000"
	}
	return hex.EncodeToString(b)
}

// stripImport removes each @import rule of a style sheet. The house style starts with a font
// import that the waiting page cannot load.
func stripImport(css []byte) []byte {
	out := make([]byte, 0, len(css))
	for len(css) > 0 {
		i := bytes.Index(css, []byte("@import"))
		if i < 0 {
			return append(out, css...)
		}
		out = append(out, css[:i]...)
		rest := css[i:]
		j := bytes.IndexByte(rest, ';')
		if j < 0 {
			return out
		}
		css = rest[j+1:]
	}
	return out
}

// waitingHTML gives the waiting view of a draft: the header of the host page, the chip that
// says that the newest state is in progress, disabled Share and Export buttons, a spinner and
// two lines of text. A hidden page closes its stream, because a browser permits six connections
// to one host. The name and the title are HTML-escaped by the caller.
func waitingHTML(title, name, reload, state, nonce string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="dark light">
<title>Waiting · ` + title + `</title>
<link rel="icon" type="image/svg+xml" href="` + artifacts.HostIcon(artifacts.HostWaiting) + `">
<style>` + string(stripImport(artifact.HouseCSS())) + `
html, body { margin: 0; height: 100%; background: var(--t-background); color: var(--t-foreground); font: 13px/1.4 var(--t-font-sans, system-ui, sans-serif); }
.bar { position: relative; display: flex; align-items: center; gap: 8px; padding: 6px 10px; border-bottom: 1px solid var(--t-border); font-size: 13px; }
.bar h1 { margin: 0; font: 600 13px/1.4 var(--os-font-body, var(--t-font-sans, system-ui, sans-serif)); color: var(--t-foreground); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.chip { display: inline-flex; align-items: center; gap: 5px; padding: 1px 7px; border: 1px solid var(--t-border); border-radius: 999px; font-size: 12px; color: var(--t-muted-foreground); white-space: nowrap; }
.chip .live { width: 7px; height: 7px; border-radius: 50%; background: var(--t-ok); }
.spacer { flex: 1; }
.btn { display: inline-flex; align-items: center; gap: 6px; min-height: 28px; padding: 2px 10px; font: inherit; font-size: 13px; color: var(--t-foreground); background: none; border: 1px solid var(--t-border); border-radius: 6px; cursor: pointer; }
.btn:disabled { opacity: .5; cursor: default; }
.wait { position: absolute; inset: 0; display: grid; place-items: center; text-align: center; }
.wait .in { display: grid; justify-items: center; gap: 12px; max-width: 420px; }
.spin { width: 18px; height: 18px; box-sizing: border-box; border: 2px solid var(--t-border); border-top-color: var(--t-primary); border-radius: 50%; animation: spin .8s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
@media (prefers-reduced-motion: reduce) { .spin { animation-duration: 3s; } }
.wait h2 { margin: 0; font: 600 var(--os-step-2, 1.25rem)/1.3 var(--os-font-head, var(--t-font-sans, system-ui, sans-serif)); }
.wait p { margin: 0; color: var(--t-muted-foreground); font-size: 14px; }
</style></head><body>
<header class="bar">
<h1>` + title + `</h1>
<span class="chip"><span class="live" aria-hidden="true"></span>Latest · in progress</span>
<span class="spacer"></span>
<button class="btn" type="button" disabled title="Available after the first edit">Share</button>
<button class="btn" type="button" disabled title="Available after the first edit">Export</button>
</header>
<main class="wait" role="status" aria-busy="true"><div class="in">
<span class="spin" aria-hidden="true"></span>
<h2>Waiting for the first edit</h2>
<p>The agent is writing <b>` + name + `</b>. The page shows here as soon as it has content.</p>
</div></main>
<script nonce="` + nonce + `">let s=null;const check=async()=>{try{const r=await fetch("` + state + `",{cache:"no-store"});if((await r.json()).waiting===false)location.reload();}catch{}};
const follow=()=>{s?.close();s=null;if(document.hidden)return;s=new EventSource("` + reload + `");s.addEventListener("files",check);check();};
document.addEventListener("visibilitychange",follow);follow();</script>
</body></html>`
}

// domCopyRoute answers GET /artifact-snapshots/{key}: the copy of the DOM with no script, so the page
// shows the state of the screen and runs nothing. It answers 404 for a request that is not from
// loopback, an unknown key, a used key or an old key.
func (h *ArtifactRoutes) domCopyRoute(w http.ResponseWriter, r *http.Request) {
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err != nil || !ap.Addr().Unmap().IsLoopback() {
		http.NotFound(w, r)
		return
	}
	path, base, ok := h.s.TakeDOMCopy(r.PathValue("key"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var snap artifacts.DOMSnapshot
	if raw, err := os.ReadFile(path); err != nil || json.Unmarshal(raw, &snap) != nil {
		http.NotFound(w, r)
		return
	}
	u, _ := url.Parse(base)
	origin := u.Scheme + "://" + u.Host
	hdr := w.Header()
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Content-Security-Policy", fmt.Sprintf("sandbox; default-src 'none'; script-src 'none'; style-src %s %s/_t/ 'unsafe-inline'; img-src %s data:; font-src %s %s/_t/ data:",
		base, origin, base, base, origin))
	_, _ = w.Write(withBase([]byte(snap.HTML), []byte(base)))
}

// withBase puts <base href> first in the head of an HTML document.
func withBase(doc, base []byte) []byte {
	lower := bytes.ToLower(doc)
	for _, tag := range []string{"<head>", "<head ", "<html>", "<html "} {
		i := bytes.Index(lower, []byte(tag))
		if i < 0 {
			continue
		}
		j := bytes.IndexByte(lower[i:], '>')
		if j < 0 {
			continue
		}
		out := make([]byte, 0, len(doc)+len(base)+16)
		out = append(out, doc[:i+j+1]...)
		out = append(out, `<base href="`...)
		out = append(out, base...)
		out = append(out, `">`...)
		return append(out, doc[i+j+1:]...)
	}
	return doc
}
