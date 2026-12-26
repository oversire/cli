package artifact_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
)

// snapHTML is a copy of the DOM with an open menu.
const snapHTML = `<!doctype html><html><head><title>App</title><link rel="stylesheet" href="app.css"></head><body><menu open><li>One</li></menu></body></html>`

// fetchRenderer is a fake renderer that also loads the page of each shot from the web handler of the service, as the
// renderer does. It keeps each answer.
type fetchRenderer struct {
	fakeRenderer
	load func(r *http.Request) *httptest.ResponseRecorder
	ans  []*httptest.ResponseRecorder
}

func (f *fetchRenderer) PNG(ctx context.Context, u string, o artifacts.ShotOptions) ([]byte, error) {
	raw, err := f.fakeRenderer.PNG(ctx, u, o)
	if err == nil {
		f.ans = append(f.ans, f.load(httptest.NewRequest(http.MethodGet, u, nil)))
	}
	return raw, err
}

// loader loads a page from the web handler of e, from loopback.
func (e *env) loader() func(*http.Request) *httptest.ResponseRecorder {
	return func(r *http.Request) *httptest.ResponseRecorder {
		r.RemoteAddr = "127.0.0.1:5000"
		w := httptest.NewRecorder()
		webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, r)
		return w
	}
}

// TestCropSnapshotRendered: a comment with a copy of the DOM renders that copy, on the route of the snapshots. The
// route answers the copy with the base of its page and no script, one time. The copy is gone after the render, and
// the shot has the width of the viewport.
func TestCropSnapshotRendered(t *testing.T) {
	e := newEnv(t, 0)
	r := &fetchRenderer{load: e.loader()}
	e.svc.SetRenderer(r)
	putPage(t, e, "one")
	// The worker starts when the comment is saved and its copy is not on the disk yet.
	saved := e.onChange
	e.onChange = func(ch artifact.CommentChange) {
		if ch.Op == artifact.OpAdded {
			e.runCrops(t)
			time.Sleep(50 * time.Millisecond)
		}
		saved(ch)
	}
	com := addComment(t, e, "one", artifacts.CommentNewArgs{Version: 1, Text: "Here.", Anchor: elementOf(buttonBox),
		Snapshot: &artifacts.DOMSnapshot{HTML: snapHTML, Viewport: artifacts.Size{W: 900, H: 600}}})
	if got := crop(t, e, com.ID); got.State != artifacts.CropReady {
		t.Fatalf("crop %+v", got)
	}
	urls := r.loaded()
	if len(urls) != 1 || !strings.HasPrefix(urls[0], webBase+"/artifact-snapshots/") || len(r.ans) != 1 {
		t.Fatalf("urls %q, %d loads", urls, len(r.ans))
	}
	ans := r.ans[0]
	csp := ans.Header().Get("Content-Security-Policy")
	if ans.Code != http.StatusOK || !strings.HasPrefix(ans.Body.String(), `<!doctype html><html><head><base href="`+webBase+"/a/") ||
		!strings.Contains(ans.Body.String(), `<menu open>`) || !strings.Contains(csp, "script-src 'none'") ||
		!strings.Contains(csp, "style-src http://127.0.0.1:7690/a/") {
		t.Fatalf("%d %v %s\n%s", ans.Code, ans.Header(), csp, ans.Body)
	}
	if again := e.loader()(httptest.NewRequest(http.MethodGet, urls[0], nil)); again.Code != http.StatusNotFound {
		t.Fatalf("a key opened its copy twice: %d", again.Code)
	}
	awaitNoSnapshot(t, e, com)
	if shot := r.shot(0); shot.Width != 900 {
		t.Fatalf("the shot has the width %d, want the viewport", shot.Width)
	}
}

// TestSnapshotRoute: the route of the snapshots answers one copy one time, from loopback only, while its key is
// young. An unknown key, a used key and an old key give 404.
func TestSnapshotRoute(t *testing.T) {
	e := newEnv(t, 0)
	clock := e.clock(linkT0)
	path := filepath.Join(e.root, "copy.json")
	raw, err := json.Marshal(artifacts.DOMSnapshot{HTML: snapHTML})
	if err != nil || os.WriteFile(path, raw, 0o600) != nil {
		t.Fatal(err)
	}
	base := webBase + "/a/cap/"
	key := e.svc.MintSnapshot(path, base)
	get := func(key, addr string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/artifact-snapshots/"+key, nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		webserver.NewArtifactRoutes(e.svc).Web().ServeHTTP(w, r)
		return w
	}
	for _, addr := range []string{"100.64.0.2:5000", "[fd7a::1]:5000", ""} {
		if w := get(key, addr); w.Code != http.StatusNotFound {
			t.Errorf("a request from %q: %d %s", addr, w.Code, w.Body)
		}
	}
	if w := get("nope", "127.0.0.1:5000"); w.Code != http.StatusNotFound {
		t.Errorf("an unknown key: %d", w.Code)
	}
	w := get(key, "127.0.0.1:5000")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), `<!doctype html><html><head><base href="`+base+`"><title>App</title>`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox;") || strings.Contains(csp, "allow-same-origin") {
		t.Errorf("the copy is not sandboxed: %q", csp)
	}
	if w := get(key, "127.0.0.1:5000"); w.Code != http.StatusNotFound {
		t.Errorf("a used key: %d", w.Code)
	}
	late := e.svc.MintSnapshot(path, base)
	clock.advance(3 * time.Minute)
	if w := get(late, "127.0.0.1:5000"); w.Code != http.StatusNotFound {
		t.Errorf("an old key: %d", w.Code)
	}
}
