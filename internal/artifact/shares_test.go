package artifact_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// tailnetBase is a web base on the tailnet, so the tailnet scope is on.
const tailnetBase = "http://mbp.tail8ed2.ts.net:7690"

// tailnetEnv gives a service whose web base is a tailnet name.
func tailnetEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, 0)
	e.svc.SetWeb(func() string { return tailnetBase })
	return e
}

// shareCfg is the config of a host page as the share tests read it.
type shareCfg struct {
	Cap   string `json:"cap"`
	N     int    `json:"n"`
	Share *struct {
		URL     string `json:"url"`
		Version int    `json:"version"`
		Scopes  []struct {
			Scope     string `json:"scope"`
			Available bool   `json:"available"`
			Reason    string `json:"reason"`
		} `json:"scopes"`
	} `json:"share"`
	Export *struct {
		URL string `json:"url"`
	} `json:"export"`
	Session *struct {
		URL string `json:"url"`
	} `json:"session"`
}

// configOf reads the config of the host page in body.
func configOf(t *testing.T, body string) shareCfg {
	t.Helper()
	_, raw, ok := strings.Cut(body, `id="trebi-host">`)
	if !ok {
		t.Fatalf("no host config: %s", body)
	}
	raw, _, ok = strings.Cut(raw, `</script>`)
	if !ok {
		t.Fatalf("no end of the host config: %s", raw)
	}
	var cfg shareCfg
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return cfg
}

// get serves a GET of the web handler of the service and gives the answer.
func get(t *testing.T, e *env, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// post serves a POST of the web handler of the service and gives the answer.
func post(t *testing.T, e *env, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, req)
	return w
}

// bridge posts a call to the bridge of the host with the cap of a page.
func bridge(t *testing.T, e *env, cap string, call map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	call["cap"] = cap
	body, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/bridge", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, req)
	return w
}

// tokenOfShare gives the token of the share link of a URL.
func tokenOfShare(t *testing.T, u string) string {
	t.Helper()
	_, token, ok := strings.Cut(u, "/share/")
	if !ok || token == "" {
		t.Fatalf("no share token in %q", u)
	}
	return token
}

// TestShareBookMakeListRevoke: the book makes, lists and revokes a share, a second revoke
// writes nothing, and the book reloads from its file.
func TestShareBookMakeListRevoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shares.json")
	b, err := artifact.NewShareBook(path, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	s, made, err := b.Make("acme-142.ui-preview", artifact.ArtifactShareNew{Version: 2, Label: "review"}, "you")
	if err != nil || !made || !strings.HasPrefix(s.ID, "s-") || len(s.ID) != 10 || len(s.Token) != 26 ||
		s.Scope != artifact.ArtifactShareScopeTailnet || s.Version != 2 || s.Label != "review" || s.By != "you" || s.RevokedAt != nil {
		t.Fatalf("%+v made %v %v", s, made, err)
	}
	if !b.Active(s.ID) {
		t.Fatal("the share is not active")
	}
	if list := b.List("acme-142.ui-preview"); len(list) != 1 || list[0].Token != s.Token {
		t.Fatalf("list %+v", list)
	}
	if got, ok := b.ByToken(s.Token); !ok || got.ID != s.ID {
		t.Fatalf("by token %+v %v", got, ok)
	}
	if got, ok := b.ByID(s.ID); !ok || got.Token != s.Token {
		t.Fatalf("by id %+v %v", got, ok)
	}
	if _, revoked, err := b.Revoke("acme-142.ui-preview", s.ID); err != nil || !revoked {
		t.Fatalf("revoke %v %v", revoked, err)
	}
	if b.Active(s.ID) {
		t.Fatal("the share is active after the revoke")
	}
	if _, revoked, err := b.Revoke("acme-142.ui-preview", s.ID); err != nil || revoked {
		t.Fatalf("a second revoke %v %v", revoked, err)
	}
	if _, _, err := b.Revoke("acme-142.ui-preview", "s-nope"); err == nil {
		t.Fatal("an unknown id gave no error")
	}
	// The book reloads from its file, with the end of the share.
	again, err := artifact.NewShareBook(path, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	list := again.List("acme-142.ui-preview")
	if len(list) != 1 || list[0].RevokedAt == nil || list[0].Token != s.Token {
		t.Fatalf("reloaded %+v", list)
	}
	if err := again.Drop("acme-142.ui-preview"); err != nil || len(again.List("acme-142.ui-preview")) != 0 {
		t.Fatalf("drop %v", err)
	}
}

// TestShareReuse: reuse gives the active share of the same scope and version; after a revoke
// it makes a new one.
func TestShareReuse(t *testing.T) {
	e := tailnetEnv(t)
	putPage(t, e, "ui-preview")
	ctx := context.Background()
	first, made, err := e.svc.MakeShareLink(ctx, "ui-preview", artifact.ArtifactShareNew{Reuse: true}, human)
	if err != nil || !made || !strings.HasPrefix(first.URL, tailnetBase+"/share/") {
		t.Fatalf("%+v %v %v", first, made, err)
	}
	second, made, err := e.svc.MakeShareLink(ctx, "ui-preview", artifact.ArtifactShareNew{Reuse: true}, human)
	if err != nil || made || second.ID != first.ID || second.URL != first.URL {
		t.Fatalf("reuse %+v %v %v", second, made, err)
	}
	if _, err := e.svc.RevokeShareLink(ctx, "ui-preview", first.ID, human); err != nil {
		t.Fatal(err)
	}
	third, made, err := e.svc.MakeShareLink(ctx, "ui-preview", artifact.ArtifactShareNew{Reuse: true}, human)
	if err != nil || !made || third.ID == first.ID {
		t.Fatalf("after the revoke %+v %v %v", third, made, err)
	}
}

// TestTailnetScopeOff: a loopback web base makes the tailnet scope off with its reason, and a
// share answers Unavailable.
func TestTailnetScopeOff(t *testing.T) {
	e := newEnv(t, 0)
	putPage(t, e, "ui-preview")
	_, _, err := e.svc.MakeShareLink(context.Background(), "ui-preview", artifact.ArtifactShareNew{}, human)
	if !app.Unavailable.Of(err) || !strings.Contains(err.Error(), "Tailscale is off on this Mac") {
		t.Fatalf("%v", err)
	}
	info := e.svc.Scopes()[0].Info()
	if info.Scope != artifact.ArtifactShareScopeTailnet || info.Available || info.Reason != "Tailscale is off on this Mac" {
		t.Fatalf("info %+v", info)
	}
}

// TestPublicScopeRefused: the public scope is off until OverSire Cloud: 503 with its reason.
func TestPublicScopeRefused(t *testing.T) {
	e := tailnetEnv(t)
	putPage(t, e, "ui-preview")
	_, _, err := e.svc.MakeShareLink(context.Background(), "ui-preview", artifact.ArtifactShareNew{Scope: artifact.ArtifactShareScopePublic}, human)
	if !app.Unavailable.Of(err) || err.Error() != "Needs OverSire Cloud" {
		t.Fatalf("%v", err)
	}
}

// TestShareRoute: GET /share/<token> gives the host page with the share viewer in the cap, no
// Share control, no session chip, and the export route under /share/.
func TestShareRoute(t *testing.T) {
	e := tailnetEnv(t)
	putPage(t, e, "ui-preview")
	share, _, err := e.svc.MakeShareLink(context.Background(), "ui-preview", artifact.ArtifactShareNew{}, human)
	if err != nil {
		t.Fatal(err)
	}
	w := get(t, e, share.URL)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	cfg := configOf(t, w.Body.String())
	if cfg.Share != nil || cfg.Session != nil {
		t.Fatalf("a share page has the Share control or the session chip: %+v", cfg.Share)
	}
	if cfg.Export == nil || cfg.Export.URL != "/share/"+tokenOfShare(t, share.URL)+"/export?v=1" {
		t.Fatalf("export %+v", cfg.Export)
	}
	// The cap of the page has the share viewer: the bridge answers viewer share, and no comments.
	res := bridge(t, e, cfg.Cap, map[string]any{"hello": map[string]any{"v": "trebi-artifact/1", "type": "hello"}})
	if res.Code != http.StatusOK {
		t.Fatalf("hello %d %s", res.Code, res.Body.String())
	}
	var ready struct {
		Type         string   `json:"type"`
		Capabilities []string `json:"capabilities"`
		Viewer       struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"viewer"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &ready); err != nil {
		t.Fatal(err)
	}
	if ready.Type != "ready" || ready.Viewer.Kind != "share" || ready.Viewer.ID != share.ID {
		t.Fatalf("ready %+v", ready)
	}
	for _, c := range ready.Capabilities {
		if c == "comments" || c == "ask" {
			t.Fatalf("a share reader got %s: %v", c, ready.Capabilities)
		}
	}
}

// TestShareRevokedStops: after a revoke the share page answers 410, and a bridge call with the
// old cap answers 410 with the code revoked.
func TestShareRevokedStops(t *testing.T) {
	e := tailnetEnv(t)
	putPage(t, e, "ui-preview")
	ctx := context.Background()
	share, _, err := e.svc.MakeShareLink(ctx, "ui-preview", artifact.ArtifactShareNew{}, human)
	if err != nil {
		t.Fatal(err)
	}
	cfg := configOf(t, get(t, e, share.URL).Body.String())
	if _, err := e.svc.RevokeShareLink(ctx, "ui-preview", share.ID, human); err != nil {
		t.Fatal(err)
	}
	if w := get(t, e, share.URL); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "This share link was revoked.") {
		t.Fatalf("page %d %s", w.Code, w.Body.String())
	}
	res := bridge(t, e, cfg.Cap, map[string]any{"hello": map[string]any{"v": "trebi-artifact/1", "type": "hello"}})
	if res.Code != http.StatusGone || !strings.Contains(res.Body.String(), `"revoked"`) {
		t.Fatalf("bridge %d %s", res.Code, res.Body.String())
	}
	if w := get(t, e, tailnetBase+"/share/nope"); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "This link is not valid.") {
		t.Fatalf("unknown %d %s", w.Code, w.Body.String())
	}
}

// TestShareLatestFollowsVersions: a latest share shows the new version after a put; a share of
// one version stays on it. Each put changes the page, so each one makes a version.
func TestShareLatestFollowsVersions(t *testing.T) {
	e := tailnetEnv(t)
	putPage(t, e, "ui-preview")
	rec, _ := e.svc.Book().ByName("ui-preview")
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>two</p>"}), ID: rec.ID})
	ctx := context.Background()
	latest, _, err := e.svc.MakeShareLink(ctx, "ui-preview", artifact.ArtifactShareNew{}, human)
	if err != nil {
		t.Fatal(err)
	}
	fixed, _, err := e.svc.MakeShareLink(ctx, "ui-preview", artifact.ArtifactShareNew{Version: 2}, human)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := configOf(t, get(t, e, latest.URL).Body.String()); cfg.N != 2 {
		t.Fatalf("latest shows v%d", cfg.N)
	}
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>two</p><p>three</p>"}), ID: rec.ID})
	if cfg := configOf(t, get(t, e, latest.URL).Body.String()); cfg.N != 3 {
		t.Fatalf("latest shows v%d after v3", cfg.N)
	}
	if cfg := configOf(t, get(t, e, fixed.URL).Body.String()); cfg.N != 2 {
		t.Fatalf("the v2 share shows v%d", cfg.N)
	}
}

// TestOwnerShareCalls: the three /artifacts/<token>/shares calls work for the owner page, and
// an unknown token answers 404.
func TestOwnerShareCalls(t *testing.T) {
	e := tailnetEnv(t)
	putPage(t, e, "ui-preview")
	rec, _ := e.svc.Book().ByName("ui-preview")
	base := "/artifacts/" + rec.LinkToken
	w := get(t, e, base+"/shares")
	var page artifact.ArtifactSharesPage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Shares) != 0 || len(page.Scopes) != 2 {
		t.Fatalf("list %d %s", w.Code, w.Body.String())
	}
	w = post(t, e, base+"/shares", `{"version":1,"label":"review"}`)
	var share artifact.ArtifactShare
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &share) != nil || share.Scope != artifact.ArtifactShareScopeTailnet ||
		!strings.HasPrefix(share.URL, tailnetBase+"/share/") || share.Version != 1 {
		t.Fatalf("new %d %s", w.Code, w.Body.String())
	}
	if w = post(t, e, base+"/shares", `{"version":1,"reuse":true}`); w.Code != http.StatusOK {
		t.Fatalf("reuse %d %s", w.Code, w.Body.String())
	}
	w = post(t, e, base+"/shares/"+share.ID+"/revoke", "")
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &share) != nil || share.RevokedAt == nil {
		t.Fatalf("revoke %d %s", w.Code, w.Body.String())
	}
	rows := e.events.of("artifact.share_created")
	if len(rows) != 1 || rows[0].Actor != "browser" || rows[0].Via != "web" || rows[0].ActorType != event.ActorHuman {
		t.Fatalf("created %+v", rows)
	}
	if rows = e.events.of("artifact.share_revoked"); len(rows) != 1 || rows[0].Actor != "browser" || rows[0].Summary != "Revoked the share "+share.ID+" of ui-preview of ACME-142." {
		t.Fatalf("revoked %+v", rows)
	}
	for _, path := range []string{"/artifacts/nope/shares"} {
		if w = get(t, e, path); w.Code != http.StatusNotFound {
			t.Fatalf("unknown list %d", w.Code)
		}
		if w = post(t, e, path, `{}`); w.Code != http.StatusNotFound {
			t.Fatalf("unknown new %d", w.Code)
		}
	}
	// A scope that is off answers the error envelope of the host page with its message.
	if w = post(t, e, base+"/shares", `{"scope":"public"}`); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "Needs OverSire Cloud") {
		t.Fatalf("public %d %s", w.Code, w.Body.String())
	}
}

// TestShareEvents: one event for a new share and one for a revoke; none for a reused share or
// a second revoke.
func TestShareEvents(t *testing.T) {
	e := tailnetEnv(t)
	putPage(t, e, "ui-preview")
	ctx := context.Background()
	share, made, err := e.svc.MakeShareLink(ctx, "ui-preview", artifact.ArtifactShareNew{Label: "review"}, human)
	if err != nil || !made {
		t.Fatalf("%v %v", made, err)
	}
	if _, made, err = e.svc.MakeShareLink(ctx, "ui-preview", artifact.ArtifactShareNew{Reuse: true}, human); err != nil || made {
		t.Fatalf("reuse %v %v", made, err)
	}
	if rows := e.events.of("artifact.share_created"); len(rows) != 1 || rows[0].Summary != "Shared ui-preview of ACME-142 on tailnet." ||
		rows[0].Item != "ACME-142" || rows[0].Actor != "you" || rows[0].Via != "cli" || string(rows[0].Payload) != `{"id":"`+share.Artifact+`","name":"ui-preview","scope":"tailnet","share":"`+share.ID+`"}` {
		t.Fatalf("created %+v payload %s", rows, rows[0].Payload)
	}
	if _, err = e.svc.RevokeShareLink(ctx, "ui-preview", share.ID, human); err != nil {
		t.Fatal(err)
	}
	if _, err = e.svc.RevokeShareLink(ctx, "ui-preview", share.ID, human); err != nil {
		t.Fatal(err)
	}
	rows := e.events.of("artifact.share_revoked")
	if len(rows) != 1 || rows[0].Summary != "Revoked the share "+share.ID+" of ui-preview of ACME-142." ||
		string(rows[0].Payload) != `{"id":"`+share.Artifact+`","name":"ui-preview","scope":"tailnet","share":"`+share.ID+`","version":0}` {
		t.Fatalf("revoked %+v payload %s", rows, rows[0].Payload)
	}
}

// TestServePageShareConfig: the owner page has the scopes tailnet and public in its config, and
// the route of the session chip. The CSP lists each route and its folder, for the calls of the
// popovers.
func TestServePageShareConfig(t *testing.T) {
	e := tailnetEnv(t)
	putPage(t, e, "ui-preview")
	rec, _ := e.svc.Book().ByName("ui-preview")
	cfg := configOf(t, get(t, e, "/artifacts/"+rec.LinkToken).Body.String())
	if cfg.Share == nil || cfg.Share.URL != "/artifacts/"+rec.LinkToken+"/shares" || cfg.Share.Version != 1 || len(cfg.Share.Scopes) != 2 {
		t.Fatalf("share %+v", cfg.Share)
	}
	if cfg.Session == nil || cfg.Session.URL != "/artifacts/"+rec.LinkToken+"/session" {
		t.Fatalf("session %+v", cfg.Session)
	}
	if s := cfg.Share.Scopes[0]; s.Scope != "tailnet" || !s.Available || s.Reason != "" {
		t.Fatalf("tailnet %+v", s)
	}
	if s := cfg.Share.Scopes[1]; s.Scope != "public" || s.Available || s.Reason != "Needs OverSire Cloud" {
		t.Fatalf("public %+v", s)
	}
	// The CSP lists the share route and its folder, for the calls of the popover.
	csp := get(t, e, "/artifacts/"+rec.LinkToken).Header().Get("Content-Security-Policy")
	want := "http://example.com/artifacts/" + rec.LinkToken + "/shares"
	fields := strings.Fields(cspDirective(csp, "connect-src"))
	if !slices.Contains(fields, want) || !slices.Contains(fields, want+"/") {
		t.Fatalf("csp %q", csp)
	}
	want = "http://example.com/artifacts/" + rec.LinkToken + "/session"
	if !slices.Contains(fields, want) || !slices.Contains(fields, want+"/") {
		t.Fatalf("csp %q", csp)
	}
}

// cspDirective gives the value of a directive of a Content-Security-Policy.
func cspDirective(csp, name string) string {
	for _, part := range strings.Split(csp, ";") {
		if part = strings.TrimSpace(part); strings.HasPrefix(part, name+" ") {
			return strings.TrimPrefix(part, name+" ")
		}
	}
	return ""
}
