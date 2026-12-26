package server

import (
	"errors"
	"net/http"
	"strconv"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// writeWebShareError writes an error of a web route of an owner page (a share call, a snapshot)
// in the envelope of the host page, {error: {code, message}}, so the page shows the text of the
// server.
func writeWebShareError(w http.ResponseWriter, err error) {
	code, status := "internal", http.StatusInternalServerError
	var refusal *app.Refusal
	if errors.As(err, &refusal) {
		code, status = refusal.Kind.String(), Status(refusal.Kind)
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": err.Error()}})
}

// shareNewRoute answers POST /v1/artifacts/{id}/shares: a new share link, or the active one
// that reuse gives. 201 when the share is new, 200 when it is reused. The actor is an agent
// when the request has the agent header, else a person.
func (h *ArtifactRoutes) shareNewRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactShareNew
	if !Decode(w, r, maxPutBody, "artifact share new: ", &in) {
		return
	}
	out, made, err := h.s.MakeShareLink(r.Context(), r.PathValue("id"), in, exportActor(r, h.s.Machine()))
	if err != nil {
		Fail(w, err)
		return
	}
	status := http.StatusOK
	if made {
		status = http.StatusCreated
	}
	WriteJSON(w, status, out)
}

// sharesRoute answers GET /v1/artifacts/{id}/shares: the shares of the artifact with the info
// of each scope.
func (h *ArtifactRoutes) sharesRoute(w http.ResponseWriter, r *http.Request) {
	out, err := h.s.ShareLinks(r.PathValue("id"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// shareRevokeRoute answers POST /v1/artifacts/{id}/shares/{share}/revoke: the share ends, and
// its link stops at the next load.
func (h *ArtifactRoutes) shareRevokeRoute(w http.ResponseWriter, r *http.Request) {
	out, err := h.s.RevokeShareLink(r.Context(), r.PathValue("id"), r.PathValue("share"), exportActor(r, h.s.Machine()))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// webSharesRoute answers GET /artifacts/{token}/shares: the shares of the artifact for the
// Share popover of its owner page. The link token is the right to manage the shares, as it is
// the right to see the page.
func (h *ArtifactRoutes) webSharesRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	WriteJSON(w, http.StatusOK, h.s.SharePage(rec))
}

// webShareNewRoute answers POST /artifacts/{token}/shares from the Share popover of the owner
// page: a new share link, or the active one that reuse gives.
func (h *ArtifactRoutes) webShareNewRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	var in artifact.ArtifactShareNew
	if !Decode(w, r, maxPutBody, "artifact share new: ", &in) {
		return
	}
	out, made, err := h.s.MakeShareLink(r.Context(), rec.ID, in, event.Actor{Type: event.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	status := http.StatusOK
	if made {
		status = http.StatusCreated
	}
	WriteJSON(w, status, out)
}

// webShareRevokeRoute answers POST /artifacts/{token}/shares/{share}/revoke from the Share
// popover of the owner page.
func (h *ArtifactRoutes) webShareRevokeRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	out, err := h.s.RevokeShareLink(r.Context(), rec.ID, r.PathValue("share"), event.Actor{Type: event.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// shareRoute serves the page of a share link: the host page of its version, or of the latest
// when the share follows it, for a share reader. The page has no Share control and no
// comments. A revoked share answers 410 and an unknown token 404, each with a small page.
func (h *ArtifactRoutes) shareRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	share, ok := h.s.ShareByToken(token)
	if !ok || token == "" {
		shareGone(w, http.StatusNotFound, "This link is not valid.", "No share has this link on this Mac.")
		return
	}
	if share.RevokedAt != nil {
		shareGone(w, http.StatusGone, "This share link was revoked.", "The owner ended the share. Ask for a new link.")
		return
	}
	rec, ok := h.s.ByID(share.Artifact)
	if !ok {
		shareGone(w, http.StatusNotFound, "This link is not valid.", "The artifact of the share is gone.")
		return
	}
	n := share.Version
	if n == 0 {
		n = rec.LatestVersion()
	}
	if n == 0 || !rec.HasVersion(n) {
		shareGone(w, http.StatusNotFound, "This link is not valid.", "The version of the share is gone.")
		return
	}
	if err := h.servePage(w, r, rec, artifact.PageView{N: n}, artifacts.ShareViewer(share.ID)); err != nil {
		shareGone(w, http.StatusNotFound, "This link is not valid.", "The page of the share could not be read.")
	}
}

// shareExportRoute answers GET /share/{token}/export?format=F[&v=N][&board=P][&paper=X]: the
// file of an export of the version of the share. A person who has the share link can export,
// as the person can see the page.
func (h *ArtifactRoutes) shareExportRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	share, ok := h.s.ShareByToken(token)
	if !ok || token == "" || share.RevokedAt != nil {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	if q.Get("v") == "" && share.Version != 0 {
		q.Set("v", strconv.Itoa(share.Version))
	}
	in, err := exportVersion(q)
	if err != nil {
		writeWebExportError(w, app.Refuse(app.Invalid, "%s", err))
		return
	}
	file, err := h.s.Export(r.Context(), share.Artifact, in, event.Actor{Type: event.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebExportError(w, err)
		return
	}
	writeExport(w, file)
}

// shareGone answers the small page of a share link that does not open: a revoked share (410)
// or an unknown token (404), in the house style.
func shareGone(w http.ResponseWriter, status int, title, line string) {
	hdr := w.Header()
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(shareGoneHTML(title, line)))
}

// shareGoneHTML gives the page of a share link that does not open: the bar of the host page
// with the mark of a saved page, and two lines of text. The caller escapes the text.
func shareGoneHTML(title, line string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="dark light">
<title>` + title + `</title>
<link rel="icon" type="image/svg+xml" href="` + artifacts.HostIcon(artifacts.HostSaved) + `">
<style>` + string(stripImport(artifact.HouseCSS())) + `
html, body { margin: 0; height: 100%; background: var(--t-background); color: var(--t-foreground); font: 13px/1.4 var(--t-font-sans, system-ui, sans-serif); }
.bar { display: flex; align-items: center; gap: 8px; padding: 6px 10px; border-bottom: 1px solid var(--t-border); font-size: 13px; }
.bar h1 { margin: 0; font: 600 13px/1.4 var(--os-font-body, var(--t-font-sans, system-ui, sans-serif)); color: var(--t-foreground); }
.gone { display: grid; place-items: center; height: calc(100% - 37px); text-align: center; }
.gone .in { display: grid; justify-items: center; gap: 8px; max-width: 420px; }
.gone h2 { margin: 0; font: 600 var(--os-step-2, 1.25rem)/1.3 var(--os-font-head, var(--t-font-sans, system-ui, sans-serif)); }
.gone p { margin: 0; color: var(--t-muted-foreground); font-size: 14px; }
</style></head><body>
<header class="bar"><h1>Share link</h1></header>
<main class="gone" role="status"><div class="in">
<h2>` + title + `</h2>
<p>` + line + `</p>
</div></main>
</body></html>`
}
