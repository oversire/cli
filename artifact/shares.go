package artifact

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Share is a share link in the book of the daemon. The token stays in the book; the URL is
// made at read time, from the scope of the share and the web base of the daemon.
type Share struct {
	wire.ArtifactShare
	Token string `json:"token"`
}

// shareFile is the JSON of the book: its version and its shares.
type shareFile struct {
	V      int     `json:"v"`
	Shares []Share `json:"shares"`
}

// ShareBook keeps the share links of the daemon in <root>/shares.json. A share has a random
// id and a random token of 128 bits. A revoke keeps the share and marks its end: the list
// shows it, and a second revoke writes no event.
type ShareBook struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	shares []Share
}

// NewShareBook opens the book at path. A missing file is an empty book. now is the clock of
// the book; nil is time.Now. A book with no path keeps its shares in memory.
func NewShareBook(path string, now func() time.Time) (*ShareBook, error) {
	if now == nil {
		now = time.Now
	}
	b := &ShareBook{path: path, now: now}
	if path == "" {
		return b, nil
	}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return b, nil
	case err != nil:
		return nil, err
	}
	var file shareFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("the share book %s is not valid: %w", path, err)
	}
	b.shares = file.Shares
	return b, nil
}

// Make makes a share of the artifact. An empty scope is tailnet. With reuse, an active share
// of the same artifact, scope and version comes back, and made is false. The id is s-<8> and
// the token has 128 bits of base32, with no padding.
func (b *ShareBook) Make(artifact string, in wire.ArtifactShareNew, by string) (share Share, made bool, err error) {
	scope := in.Scope
	if scope == "" {
		scope = wire.ArtifactShareScopeTailnet
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if in.Reuse {
		for _, s := range b.shares {
			if s.Artifact == artifact && s.Scope == scope && s.Version == in.Version && s.RevokedAt == nil {
				return s, false, nil
			}
		}
	}
	id, err := b.newID()
	if err != nil {
		return Share{}, false, err
	}
	token, err := shareToken()
	if err != nil {
		return Share{}, false, err
	}
	share = Share{ArtifactShare: wire.ArtifactShare{
		ID: id, Artifact: artifact, Scope: scope, Version: in.Version, Label: in.Label, By: by, CreatedAt: b.now().UTC(),
	}, Token: token}
	b.shares = append(b.shares, share)
	if err := b.save(); err != nil {
		return Share{}, false, err
	}
	return share, true, nil
}

// List gives the shares of the artifact, the revoked ones too, newest first.
func (b *ShareBook) List(artifact string) []Share {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Share
	for i := len(b.shares) - 1; i >= 0; i-- {
		if s := b.shares[i]; s.Artifact == artifact {
			out = append(out, s)
		}
	}
	return out
}

// ByToken gives the share of a token, active or revoked.
func (b *ShareBook) ByToken(token string) (Share, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.shares {
		if s.Token == token {
			return s, true
		}
	}
	return Share{}, false
}

// ByID gives the share of an id.
func (b *ShareBook) ByID(id string) (Share, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.shares {
		if s.ID == id {
			return s, true
		}
	}
	return Share{}, false
}

// Revoke ends a share of the artifact. A share that is already revoked comes back with
// revoked false, so the caller writes no second event. An unknown id gives os.ErrNotExist.
func (b *ShareBook) Revoke(artifact, id string) (share Share, revoked bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.shares {
		s := &b.shares[i]
		if s.Artifact != artifact || s.ID != id {
			continue
		}
		if s.RevokedAt != nil {
			return *s, false, nil
		}
		at := b.now().UTC()
		s.RevokedAt = &at
		if err := b.save(); err != nil {
			return Share{}, false, err
		}
		return *s, true, nil
	}
	return Share{}, false, os.ErrNotExist
}

// Active tells if the id names a share that is not revoked.
func (b *ShareBook) Active(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.shares {
		if s.ID == id {
			return s.RevokedAt == nil
		}
	}
	return false
}

// Drop forgets each share of the artifact, when an artifact goes away. The daemon has no
// delete of an artifact today, so no caller yet.
func (b *ShareBook) Drop(artifact string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.shares[:0]
	for _, s := range b.shares {
		if s.Artifact != artifact {
			kept = append(kept, s)
		}
	}
	b.shares = kept
	return b.save()
}

// newID gives an id of the book that no share has: s-<8> of base32.
func (b *ShareBook) newID() (string, error) {
	for try := 0; try < 8; try++ {
		raw := make([]byte, 5)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		id := "s-" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
		taken := false
		for _, s := range b.shares {
			if s.ID == id {
				taken = true
			}
		}
		if !taken {
			return id, nil
		}
	}
	return "", errors.New("the share book could not make a new id")
}

// shareToken gives the secret of a share link: 128 bits of base32, with no padding.
func shareToken() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)), nil
}

// save writes the book through a temp file and a rename. A book with no path keeps its shares
// in memory.
func (b *ShareBook) save() error {
	if b.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(shareFile{V: 1, Shares: b.shares}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(b.path), ".shares-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, b.path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// AllowCap checks a content link for the host: a share cap whose share is not active is
// revoked. An owner cap and an export cap pass.
func (s *Service) AllowCap(_ context.Context, c artifacts.Cap) error {
	if id, ok := c.Share(); ok && (s.shares == nil || !s.shares.Active(id)) {
		return artifacts.ErrCapRevoked
	}
	return nil
}

// MakeShareLink makes a share link of an artifact. An empty scope is tailnet; version 0
// follows the latest version. A scope that is off answers Unavailable with its reason, an
// artifact with no version answers Invalid, and an unknown scope or version answers Invalid
// or NotFound. A new share writes artifact.share_created; a reused one writes no event.
func (s *Service) MakeShareLink(ctx context.Context, ref string, in wire.ArtifactShareNew, actor Actor) (wire.ArtifactShare, bool, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactShare{}, false, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	if len(rec.Versions) == 0 {
		return wire.ArtifactShare{}, false, server.Refuse(server.Invalid, "Save a version first.")
	}
	scope := in.Scope
	if scope == "" {
		scope = wire.ArtifactShareScopeTailnet
	}
	var sc ShareScope
	for _, cand := range s.scopes() {
		if cand.Info().Scope == scope {
			sc = cand
		}
	}
	if sc == nil {
		return wire.ArtifactShare{}, false, server.Refuse(server.Invalid, "The scope %q is not one of tailnet or public.", scope)
	}
	if info := sc.Info(); !info.Available {
		return wire.ArtifactShare{}, false, server.Refuse(server.Unavailable, "%s", info.Reason)
	}
	if in.Version != 0 && !hasVersion(rec, in.Version) {
		return wire.ArtifactShare{}, false, server.Refuse(server.NotFound, "No version %d of %s.", in.Version, rec.Name)
	}
	share, made, err := s.shares.Make(rec.ID, in, actor.Name)
	if err != nil {
		return wire.ArtifactShare{}, false, err
	}
	out := share.ArtifactShare
	if out.URL, err = sc.URL(share.Token); err != nil {
		return wire.ArtifactShare{}, false, err
	}
	if made {
		s.event(ctx, rec, wire.ArtifactPut{}, wire.KindArtifactShareCreated, actor.Type, actor.Name, actor.Via,
			fmt.Sprintf("Shared %s of %s on %s.", rec.Name, eventItem(rec), scope),
			map[string]any{"id": rec.ID, "name": rec.Name, "share": share.ID, "scope": scope})
	}
	return out, made, nil
}

// ShareLinks gives the shares of an artifact with the info of each scope. A revoked share
// keeps its URL, so the list can show what it was.
func (s *Service) ShareLinks(ref string) (wire.ArtifactSharesPage, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactSharesPage{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	return s.sharePage(rec), nil
}

// RevokeShareLink ends a share: its link stops at the next load. A new revoke writes
// artifact.share_revoked; a second revoke gives the share with no event.
func (s *Service) RevokeShareLink(ctx context.Context, ref, id string, actor Actor) (wire.ArtifactShare, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactShare{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	share, revoked, err := s.shares.Revoke(rec.ID, id)
	if errors.Is(err, os.ErrNotExist) {
		return wire.ArtifactShare{}, server.Refuse(server.NotFound, "No share %s of %s.", id, rec.Name)
	}
	if err != nil {
		return wire.ArtifactShare{}, err
	}
	out := share.ArtifactShare
	out.URL = s.shareURL(share)
	if revoked {
		s.event(ctx, rec, wire.ArtifactPut{}, wire.KindArtifactShareRevoked, actor.Type, actor.Name, actor.Via,
			fmt.Sprintf("Revoked the share %s of %s of %s.", share.ID, rec.Name, eventItem(rec)),
			map[string]any{"id": rec.ID, "name": rec.Name, "share": share.ID, "scope": share.Scope, "version": share.Version})
	}
	return out, nil
}

// sharePage gives the shares of a record with the info of each scope.
func (s *Service) sharePage(rec Record) wire.ArtifactSharesPage {
	page := wire.ArtifactSharesPage{Shares: []wire.ArtifactShare{}, Scopes: s.scopeInfos()}
	for _, share := range s.shares.List(rec.ID) {
		out := share.ArtifactShare
		out.URL = s.shareURL(share)
		page.Shares = append(page.Shares, out)
	}
	return page
}

// shareURL gives the link of a share from its scope. A scope that is off gives no link.
func (s *Service) shareURL(share Share) string {
	for _, sc := range s.scopes() {
		if sc.Info().Scope == share.Scope {
			u, err := sc.URL(share.Token)
			if err != nil {
				return ""
			}
			return u
		}
	}
	return ""
}

// eventItem gives the ticket of an event, else the id of the artifact.
func eventItem(rec Record) string {
	if k := firstTicket(rec); k != "" {
		return k
	}
	return rec.ID
}

// writeWebShareError writes an error of a web route of an owner page (a share call, a snapshot)
// in the envelope of the host page, {error: {code, message}}, so the page shows the text of the
// server.
func writeWebShareError(w http.ResponseWriter, err error) {
	code, status := "internal", http.StatusInternalServerError
	var refusal *server.Refusal
	if errors.As(err, &refusal) {
		code, status = refusal.Kind.String(), server.Status(refusal.Kind)
	}
	w.Header().Set("Cache-Control", "no-store")
	server.WriteJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": err.Error()}})
}

// shareNewRoute answers POST /v1/artifacts/{id}/shares: a new share link, or the active one
// that reuse gives. 201 when the share is new, 200 when it is reused. The actor is an agent
// when the request has the agent header, else a person.
func (s *Service) shareNewRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactShareNew
	if !server.Decode(w, r, maxPutBody, "artifact share new: ", &in) {
		return
	}
	out, made, err := s.MakeShareLink(r.Context(), r.PathValue("id"), in, exportActor(r, s.machine))
	if err != nil {
		server.Fail(w, err)
		return
	}
	status := http.StatusOK
	if made {
		status = http.StatusCreated
	}
	server.WriteJSON(w, status, out)
}

// sharesRoute answers GET /v1/artifacts/{id}/shares: the shares of the artifact with the info
// of each scope.
func (s *Service) sharesRoute(w http.ResponseWriter, r *http.Request) {
	out, err := s.ShareLinks(r.PathValue("id"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, out)
}

// shareRevokeRoute answers POST /v1/artifacts/{id}/shares/{share}/revoke: the share ends, and
// its link stops at the next load.
func (s *Service) shareRevokeRoute(w http.ResponseWriter, r *http.Request) {
	out, err := s.RevokeShareLink(r.Context(), r.PathValue("id"), r.PathValue("share"), exportActor(r, s.machine))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, out)
}

// webSharesRoute answers GET /artifacts/{token}/shares: the shares of the artifact for the
// Share popover of its owner page. The link token is the right to manage the shares, as it is
// the right to see the page.
func (s *Service) webSharesRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	server.WriteJSON(w, http.StatusOK, s.sharePage(rec))
}

// webShareNewRoute answers POST /artifacts/{token}/shares from the Share popover of the owner
// page: a new share link, or the active one that reuse gives.
func (s *Service) webShareNewRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	var in wire.ArtifactShareNew
	if !server.Decode(w, r, maxPutBody, "artifact share new: ", &in) {
		return
	}
	out, made, err := s.MakeShareLink(r.Context(), rec.ID, in, Actor{Type: wire.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	status := http.StatusOK
	if made {
		status = http.StatusCreated
	}
	server.WriteJSON(w, status, out)
}

// webShareRevokeRoute answers POST /artifacts/{token}/shares/{share}/revoke from the Share
// popover of the owner page.
func (s *Service) webShareRevokeRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	out, err := s.RevokeShareLink(r.Context(), rec.ID, r.PathValue("share"), Actor{Type: wire.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, out)
}

// shareRoute serves the page of a share link: the host page of its version, or of the latest
// when the share follows it, for a share reader. The page has no Share control and no
// comments. A revoked share answers 410 and an unknown token 404, each with a small page.
func (s *Service) shareRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	share, ok := s.shares.ByToken(token)
	if !ok || token == "" {
		shareGone(w, http.StatusNotFound, "This link is not valid.", "No share has this link on this Mac.")
		return
	}
	if share.RevokedAt != nil {
		shareGone(w, http.StatusGone, "This share link was revoked.", "The owner ended the share. Ask for a new link.")
		return
	}
	rec, ok := s.book.Get(share.Artifact)
	if !ok {
		shareGone(w, http.StatusNotFound, "This link is not valid.", "The artifact of the share is gone.")
		return
	}
	n := share.Version
	if n == 0 {
		n = latestVersion(rec)
	}
	if n == 0 || !hasVersion(rec, n) {
		shareGone(w, http.StatusNotFound, "This link is not valid.", "The version of the share is gone.")
		return
	}
	if err := s.servePage(w, r, rec, pageView{N: n}, artifacts.ShareViewer(share.ID)); err != nil {
		shareGone(w, http.StatusNotFound, "This link is not valid.", "The page of the share could not be read.")
	}
}

// shareExportRoute answers GET /share/{token}/export?format=F[&v=N][&board=P][&paper=X]: the
// file of an export of the version of the share. A person who has the share link can export,
// as the person can see the page.
func (s *Service) shareExportRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	share, ok := s.shares.ByToken(token)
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
		writeWebExportError(w, server.Refuse(server.Invalid, "%s", err))
		return
	}
	file, err := s.Export(r.Context(), share.Artifact, in, Actor{Type: wire.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebExportError(w, err)
		return
	}
	writeExport(w, file)
}

// shareGone answers the small page of a share link that does not open: a revoked share (410)
// or an unknown token (404), in the house style.
func shareGone(w http.ResponseWriter, status int, title, line string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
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
<style>` + string(stripImport(houseCSS)) + `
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
