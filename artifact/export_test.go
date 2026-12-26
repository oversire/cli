package artifact

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fakeRenderer is the renderer of a render in a test. It keeps the URL of each page that it loaded and the options
// of each shot. A shot answers a real PNG of the size of its shot: the clip at the scale, else the width and the
// height (a full page is one line high). When block is not nil, each render tells started, then waits for block to close.
type fakeRenderer struct {
	mu      sync.Mutex
	urls    []string
	shots   []artifacts.ShotOptions
	started chan struct{}
	block   chan struct{}
}

func (f *fakeRenderer) PDF(_ context.Context, u string, _ artifacts.PrintOptions) ([]byte, error) {
	f.enter(u)
	return []byte("%PDF-1.4 fake of " + u), nil
}

func (f *fakeRenderer) PNG(_ context.Context, u string, o artifacts.ShotOptions) ([]byte, error) {
	w, h := o.Width, o.Height
	if o.Clip != nil {
		w, h = int(o.Clip.W), int(o.Clip.H)
	}
	img := image.NewNRGBA(image.Rect(0, 0, int(math.Round(float64(max(w, 1))*o.Scale)), int(math.Round(float64(max(h, 1))*o.Scale))))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.shots = append(f.shots, o)
	f.mu.Unlock()
	f.enter(u)
	return buf.Bytes(), nil
}

func (f *fakeRenderer) enter(u string) {
	f.mu.Lock()
	f.urls = append(f.urls, u)
	started, block := f.started, f.block
	f.started = nil
	f.mu.Unlock()
	if started != nil {
		close(started)
	}
	if block != nil {
		<-block
	}
}

// unblock lets the renders that wait go on.
func (f *fakeRenderer) unblock() {
	f.mu.Lock()
	f.block = nil
	f.mu.Unlock()
}

func (f *fakeRenderer) loaded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.urls...)
}

// shot gives the options of the n-th shot, from 0.
func (f *fakeRenderer) shot(n int) artifacts.ShotOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shots[n]
}

// renderer gives the service a fake renderer and gives it back.
func (e *env) renderer() *fakeRenderer {
	e.t.Helper()
	f := &fakeRenderer{}
	e.svc.renderer = f
	return f
}

// docFiles is a doc bundle, canvasFiles a canvas with one board, pageFiles a plain page.
// human is a person who exports from the CLI; nobody is an actor with no field, for the tests that read no row.
var human = Actor{Type: wire.ActorHuman, Name: "you", Via: "cli"}

var (
	docFiles    = map[string]string{"trebi.json": `{"type":"doc"}`, "doc.md": "# Notes\n\nHello *world*.\n"}
	canvasFiles = map[string]string{"trebi.json": `{"type":"canvas"}`, "canvas.json": `{"v":3,"title":"Flow","boards":{"b.html":{"x":0,"y":0,"w":400,"h":300}},"order":["b.html"],"notes":{}}`, "b.html": plainHTML}
	pageFiles   = map[string]string{"index.html": plainHTML}
)

// putPage stores a page version and gives its record.
func putPage(t *testing.T, e *env, name string) Record {
	t.Helper()
	e.put(wire.ArtifactPut{Dir: bundle(t, pageFiles), Name: name, Tickets: []string{"ACME-142"}})
	rec, _ := e.svc.book.ByName(name)
	return rec
}

// TestExportPagePDF (OVERSIRE-1000): the export of a stored page gives the bytes of the renderer under the name
// <name>-v<n>.pdf, loads the page from the loopback origin through a cap, and writes one artifact.exported row.
func TestExportPagePDF(t *testing.T) {
	e := newEnv(t, 0)
	r := e.renderer()
	putPage(t, e, "ui-preview")
	file, err := e.svc.Export(context.Background(), "ui-preview", wire.ArtifactExport{Format: wire.ArtifactExportPDF}, Actor{Type: wire.ActorHuman, Name: "you", Via: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	if file.Name != "ui-preview-v1.pdf" || file.MIME != "application/pdf" || !strings.HasPrefix(string(file.Body), "%PDF-1.4 fake of http://127.0.0.1:7690/a/") {
		t.Fatalf("file %+v %q", file, file.Body)
	}
	urls := r.loaded()
	if len(urls) != 1 || !strings.HasSuffix(urls[0], "/index.html?print=1&theme=light") || strings.Contains(urls[0], "/h/") {
		t.Fatalf("urls %q", urls)
	}
	rows := e.events.of("artifact.exported")
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	row := rows[0]
	if row.Item != "ACME-142" || row.ActorType != wire.ActorHuman || row.Actor != "you" || row.Via != "cli" || row.Summary != "Exported ui-preview v1 as pdf" {
		t.Fatalf("row %+v", row)
	}
	var payload map[string]any
	if err := json.Unmarshal(row.Payload, &payload); err != nil || payload["name"] != "ui-preview" || payload["version"] != float64(1) || payload["format"] != "pdf" || payload["id"] == "" {
		t.Fatalf("payload %s %v", row.Payload, err)
	}
	if _, has := payload["draft"]; has {
		t.Fatalf("a version export names a draft: %s", row.Payload)
	}
}

// TestExportVersionAndRef: --version picks one saved version, the name has its number, and an unknown version or
// artifact gives NotFound. The second put changes the page, so it makes v2.
func TestExportVersionAndRef(t *testing.T) {
	e := newEnv(t, 0)
	e.renderer()
	e.put(wire.ArtifactPut{Dir: bundle(t, pageFiles), Name: "two"})
	r, _ := e.svc.book.ByName("two")
	e.put(wire.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>two</p>"}), ID: r.ID})
	file, err := e.svc.Export(context.Background(), "two", wire.ArtifactExport{Format: wire.ArtifactExportPNG, Version: 1}, Actor{Type: wire.ActorHuman, Name: "you", Via: "cli"})
	if err != nil || file.Name != "two-v1.png" || file.MIME != "image/png" {
		t.Fatalf("%v %+v", err, file)
	}
	if file, err = e.svc.Export(context.Background(), "two", wire.ArtifactExport{Format: wire.ArtifactExportHTML}, human); err != nil || !strings.HasPrefix(file.Name, "two-v2.") {
		t.Fatalf("the latest: %v %+v", err, file)
	}
	for _, c := range []struct {
		ref string
		in  wire.ArtifactExport
	}{
		{"two", wire.ArtifactExport{Format: wire.ArtifactExportPDF, Version: 9}},
		{"nope", wire.ArtifactExport{Format: wire.ArtifactExportPDF}},
	} {
		if _, err := e.svc.Export(context.Background(), c.ref, c.in, human); !server.NotFound.Of(err) {
			t.Errorf("%s %+v: %v", c.ref, c.in, err)
		}
	}
}

// TestExportDraft: draft exports the draft folder under <name>-draft, with no renderer; version with draft is Invalid.
func TestExportDraft(t *testing.T) {
	e := newEnv(t, 0)
	r := e.renderer()
	out := newArtifact(t, e, "draft-notes")
	draftWrite(t, out.Draft, "trebi.json", docFiles["trebi.json"])
	draftWrite(t, out.Draft, "doc.md", docFiles["doc.md"])
	file, err := e.svc.Export(context.Background(), "draft-notes", wire.ArtifactExport{Format: wire.ArtifactExportMD, Draft: true}, Actor{Type: wire.ActorHuman, Name: "browser", Via: "web"})
	if err != nil || file.Name != "draft-notes-draft.md" || string(file.Body) != docFiles["doc.md"] {
		t.Fatalf("%v %+v %q", err, file, file.Body)
	}
	if len(r.loaded()) != 0 {
		t.Fatalf("a markdown export used the renderer: %q", r.loaded())
	}
	rows := e.events.of("artifact.exported")
	if len(rows) != 1 || rows[0].Summary != "Exported draft-notes draft as md" || rows[0].Actor != "browser" || rows[0].Via != "web" {
		t.Fatalf("rows %+v", rows)
	}
	if !strings.Contains(string(rows[0].Payload), `"draft":true`) || strings.Contains(string(rows[0].Payload), `"version"`) {
		t.Fatalf("payload %s", rows[0].Payload)
	}
	if _, err := e.svc.Export(context.Background(), "draft-notes", wire.ArtifactExport{Format: wire.ArtifactExportMD, Draft: true, Version: 1}, human); !server.Invalid.Of(err) {
		t.Fatalf("version with draft gave %v", err)
	}
	// The export of a draft loads the draft folder, so a file that lands shows in the next export.
	draftWrite(t, out.Draft, "doc.md", "# Next\n")
	if file, err = e.svc.Export(context.Background(), "draft-notes", wire.ArtifactExport{Format: wire.ArtifactExportMD, Draft: true}, human); err != nil || !strings.HasPrefix(string(file.Body), "# Next") {
		t.Fatalf("%v %q", err, file.Body)
	}
	if _, err := e.svc.Export(context.Background(), "no-draft", wire.ArtifactExport{Format: wire.ArtifactExportMD, Draft: true}, human); !server.NotFound.Of(err) {
		t.Fatalf("an unknown artifact gave %v", err)
	}
}

// TestExportRefusesFormat: a format that the kind does not have, a bad board, a bad paper and an unknown format are
// Invalid, before the renderer is taken.
func TestExportRefusesFormat(t *testing.T) {
	e := newEnv(t, 0)
	r := e.renderer()
	putPage(t, e, "page")
	e.put(wire.ArtifactPut{Dir: bundle(t, canvasFiles), Name: "flow"})
	for _, c := range []struct {
		ref string
		in  wire.ArtifactExport
	}{
		{"page", wire.ArtifactExport{Format: wire.ArtifactExportDOCX}},
		{"page", wire.ArtifactExport{Format: wire.ArtifactExportPDF, Paper: "a3"}},
		{"page", wire.ArtifactExport{Format: "zip"}},
		{"flow", wire.ArtifactExport{Format: wire.ArtifactExportPNG, Board: "nope.html"}},
	} {
		_, err := e.svc.Export(context.Background(), c.ref, c.in, human)
		if !server.Invalid.Of(err) {
			t.Errorf("%s %+v gave %v", c.ref, c.in, err)
		}
	}
	if n := len(r.loaded()); n != 0 {
		t.Fatalf("a refused export rendered %d page(s)", n)
	}
	// One board of the canvas goes out as one PNG.
	if file, err := e.svc.Export(context.Background(), "flow", wire.ArtifactExport{Format: wire.ArtifactExportPNG, Board: "b.html"}, human); err != nil || file.Name != "flow-v1.png" {
		t.Fatalf("%v %+v", err, file)
	}
}

// TestExportNoBrowser: with no Chrome or Chromium, a PDF gives Unavailable with the machine; a doc export still works.
func TestExportNoBrowser(t *testing.T) {
	e := newEnv(t, 0)
	putPage(t, e, "page")
	e.svc.findBrowser = func() (string, error) { return "", artifacts.ErrNoRenderer }
	_, err := e.svc.Export(context.Background(), "page", wire.ArtifactExport{Format: wire.ArtifactExportPDF}, human)
	if !server.Unavailable.Of(err) || !strings.Contains(err.Error(), "mbp") || !strings.Contains(err.Error(), "Chrome") {
		t.Fatalf("%v", err)
	}
	e.put(wire.ArtifactPut{Dir: bundle(t, docFiles), Name: "notes"})
	if _, err := e.svc.Export(context.Background(), "notes", wire.ArtifactExport{Format: wire.ArtifactExportDOCX}, human); err != nil {
		t.Fatalf("a docx export needs no browser: %v", err)
	}
}

// TestExportOneAtATime: the daemon renders one file at a time. A second export waits for the renderer at most
// RenderWait, then gets Unavailable; when the first export ends, the next one runs.
func TestExportOneAtATime(t *testing.T) {
	e := newEnv(t, 0)
	r := e.renderer()
	started, block := make(chan struct{}), make(chan struct{})
	r.started, r.block = started, block
	e.svc.renderWait = 20 * time.Millisecond
	putPage(t, e, "one")
	first := make(chan error, 1)
	go func() {
		_, err := e.svc.Export(context.Background(), "one", wire.ArtifactExport{Format: wire.ArtifactExportPDF}, human)
		first <- err
	}()
	<-started
	_, err := e.svc.Export(context.Background(), "one", wire.ArtifactExport{Format: wire.ArtifactExportPNG}, human)
	if !server.Unavailable.Of(err) || !strings.Contains(err.Error(), "export is running") {
		t.Fatalf("the second export gave %v", err)
	}
	close(block)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	r.unblock()
	if _, err := e.svc.Export(context.Background(), "one", wire.ArtifactExport{Format: wire.ArtifactExportPNG}, human); err != nil {
		t.Fatalf("the renderer stayed taken: %v", err)
	}
	if rows := e.events.of("artifact.exported"); len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
}

// TestExportRoute: POST /v1/artifacts/{id}/export answers the file as an attachment that no cache keeps; the actor
// is an agent when the request has the agent header.
func TestExportRoute(t *testing.T) {
	e := newEnv(t, 0)
	r := e.renderer()
	putPage(t, e, "ui-preview")
	post := func(body string, agent string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/artifacts/ui-preview/export", strings.NewReader(body))
		req.SetPathValue("id", "ui-preview")
		req.Header.Set("Content-Type", "application/json")
		if agent != "" {
			req.Header.Set(server.AgentHeader, agent)
		}
		NewRoutes(e.svc).exportRoute(w, req)
		return w
	}
	w := post(`{"format":"pdf"}`, "claude/s1")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/pdf" ||
		w.Header().Get("Content-Disposition") != `attachment; filename="ui-preview-v1.pdf"` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if !strings.HasPrefix(w.Body.String(), "%PDF-1.4 fake of") {
		t.Fatalf("body %q", w.Body.String())
	}
	rows := e.events.of("artifact.exported")
	if len(rows) != 1 || rows[0].ActorType != wire.ActorAgent || rows[0].Actor != "claude/s1" || rows[0].Via == "" {
		t.Fatalf("rows %+v", rows)
	}
	if w := post(`{"format":"docx"}`, ""); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "docx") {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if w := post(`{"format":"pdf","board":"x.png","paper":"a3"}`, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/artifacts/nope/export", strings.NewReader(`{"format":"pdf"}`))
	req.SetPathValue("id", "nope")
	w = httptest.NewRecorder()
	NewRoutes(e.svc).exportRoute(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if n := len(r.loaded()); n != 1 {
		t.Fatalf("the refused calls rendered %d page(s)", n)
	}
}

// TestWebExportRoute: GET /artifacts/<token>/export?format=md of a doc gives the Markdown; v names a version; an
// unknown token gives 404 and a bad query gives 400 as {error, message}.
func TestWebExportRoute(t *testing.T) {
	e := newEnv(t, 0)
	e.put(wire.ArtifactPut{Dir: bundle(t, docFiles), Name: "notes", Tickets: []string{"ACME-142"}})
	r, _ := e.svc.book.ByName("notes")
	e.put(wire.ArtifactPut{Dir: bundle(t, docFiles), ID: r.ID})
	token := r.LinkToken
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		NewRoutes(e.svc).Web().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	w := get("/artifacts/" + token + "/export?format=md&v=1")
	if w.Code != http.StatusOK || w.Header().Get("Content-Disposition") != `attachment; filename="notes-v1.md"` || w.Body.String() != docFiles["doc.md"] {
		t.Fatalf("%d %v %q", w.Code, w.Header(), w.Body.String())
	}
	rows := e.events.of("artifact.exported")
	if len(rows) != 1 || rows[0].Actor != "browser" || rows[0].Via != "web" || rows[0].ActorType != wire.ActorHuman || rows[0].Summary != "Exported notes v1 as md" {
		t.Fatalf("rows %+v", rows)
	}
	if w := get("/artifacts/nope/export?format=md"); w.Code != http.StatusNotFound {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	for q, want := range map[string]string{"format=zip": "zip", "": "Give format", "format=md&v=0": "v ", "format=md&v=1&draft=1": "both"} {
		w := get("/artifacts/" + token + "/export?" + q)
		var e struct{ Error, Message string }
		if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Error != "invalid" || !strings.Contains(e.Message, want) {
			t.Errorf("%s: %d %q", q, w.Code, w.Body.String())
		}
	}
}

// hostCfg is the config of the host page that the daemon serves, as the header reads it.
type hostCfg struct {
	State    string `json:"state"`
	N        int    `json:"n"`
	Of       int    `json:"of"`
	Reload   string `json:"reload"`
	Cap      string `json:"cap"`
	Follow   bool   `json:"follow"`
	Switch   string `json:"switch"`
	Timeline *struct {
		Changed  int `json:"changed"`
		Versions []struct {
			N     int    `json:"n"`
			By    string `json:"by"`
			Label string `json:"label"`
		} `json:"versions"`
	} `json:"timeline"`
	VersionURL string `json:"version_url"`
	LatestURL  string `json:"latest_url"`
	Snapshot   string `json:"snapshot"`
	Export     *struct {
		URL     string   `json:"url"`
		Formats []string `json:"formats"`
	} `json:"export"`
	Comments *struct {
		URL     string `json:"url"`
		Version int    `json:"version"`
		Crop    string `json:"crop"`
	} `json:"comments"`
}

// hostConfig reads the config of the host page in body.
func hostConfig(t *testing.T, body string) hostCfg {
	t.Helper()
	_, raw, ok := strings.Cut(body, `id="trebi-host">`)
	if !ok {
		t.Fatalf("no host config: %s", body)
	}
	raw, _, ok = strings.Cut(raw, `</script>`)
	if !ok {
		t.Fatalf("no end of the host config: %s", raw)
	}
	var cfg hostCfg
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return cfg
}

// pageConfig reads the config of the host page that the web handler of e serves at path.
func pageConfig(t *testing.T, e *env, path string) hostCfg {
	t.Helper()
	w := get(t, e, path)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	return hostConfig(t, w.Body.String())
}

// TestServePageHeaderConfig (OVERSIRE-1000): each link gives the header the state, the count of
// versions and the export route. The stable link follows the draft: it says live, exports the
// draft with ?draft=1 and takes the SSE route. A version link names its version with ?v=<n>. A
// record with no draft folder follows its newest version with ?v=<latest>, and has no stream.
func TestServePageHeaderConfig(t *testing.T) {
	e := newEnv(t, 0)
	putPage(t, e, "two")
	r, _ := e.svc.book.ByName("two")
	e.put(wire.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>two</p>"}), ID: r.ID})
	token := r.LinkToken
	// A put from a folder copies the new version into the draft, so the stable link follows it.
	cfg := pageConfig(t, e, "/artifacts/"+token)
	if cfg.State != "live" || cfg.Of != 2 || cfg.Reload != "/artifacts/"+token+"/events" || !cfg.Follow || cfg.Export == nil ||
		cfg.Export.URL != "/artifacts/"+token+"/export?draft=1" || strings.Join(cfg.Export.Formats, ",") != "pdf,png,html" {
		t.Fatalf("stable %+v", cfg)
	}
	if cfg = pageConfig(t, e, "/artifacts/"+token+"/v/1"); cfg.Export == nil || cfg.Export.URL != "/artifacts/"+token+"/export?v=1" || cfg.N != 1 || cfg.Follow {
		t.Fatalf("v1 %+v", cfg)
	}
	if err := os.RemoveAll(filepath.Join(e.root, "drafts", r.ID)); err != nil {
		t.Fatal(err)
	}
	if cfg = pageConfig(t, e, "/artifacts/"+token); cfg.State != "" || cfg.Reload != "" || !cfg.Follow || cfg.Export == nil || cfg.Export.URL != "/artifacts/"+token+"/export?v=2" {
		t.Fatalf("no draft %+v", cfg)
	}
}

// TestDetailExportFormats: the detail lists the formats of the latest version, else of the draft, else none.
func TestDetailExportFormats(t *testing.T) {
	e := newEnv(t, 0)
	e.put(wire.ArtifactPut{Dir: bundle(t, canvasFiles), Name: "flow"})
	e.put(wire.ArtifactPut{Dir: bundle(t, docFiles), Name: "notes"})
	d, err := e.svc.Detail("flow")
	if err != nil || strings.Join(formatsOf(d), ",") != "pdf,png,html" {
		t.Fatalf("%v %+v", err, d.ExportFormats)
	}
	if d, err = e.svc.Detail("notes"); err != nil || strings.Join(formatsOf(d), ",") != "pdf,docx,md,html" {
		t.Fatalf("%v %+v", err, d.ExportFormats)
	}
	// A new artifact with no version: the formats of its draft.
	out := newArtifact(t, e, "draft-only")
	if d, _ = e.svc.Detail("draft-only"); len(d.ExportFormats) != 0 {
		t.Fatalf("an empty draft has formats: %+v", d.ExportFormats)
	}
	draftWrite(t, out.Draft, "trebi.json", docFiles["trebi.json"])
	draftWrite(t, out.Draft, "doc.md", docFiles["doc.md"])
	if d, _ = e.svc.Detail("draft-only"); strings.Join(formatsOf(d), ",") != "pdf,docx,md,html" {
		t.Fatalf("the draft of a doc: %+v", d.ExportFormats)
	}
}

// TestExportVersionQuery: exportVersion reads each field of the query.
func TestExportVersionQuery(t *testing.T) {
	in, err := exportVersion(urlValues("format=png", "v=3", "board=a/b.html", "paper=a4"))
	if err != nil || in.Format != wire.ArtifactExportPNG || in.Version != 3 || in.Board != "a/b.html" || in.Paper != "a4" || in.Draft {
		t.Fatalf("%+v %v", in, err)
	}
	if in, err = exportVersion(urlValues("format=pdf", "draft=true")); err != nil || !in.Draft || in.Version != 0 {
		t.Fatalf("%+v %v", in, err)
	}
	if _, err = exportVersion(urlValues("format=pdf", "draft=maybe")); err == nil {
		t.Fatal("a bad draft value passed")
	}
}

// urlValues builds a query from its parts: urlValues("format=png", "v=3").
func urlValues(kv ...string) url.Values {
	q, err := url.ParseQuery(strings.Join(kv, "&"))
	if err != nil {
		panic(err)
	}
	return q
}

func formatsOf(d wire.ArtifactDetail) []string {
	out := make([]string, len(d.ExportFormats))
	for i, f := range d.ExportFormats {
		out[i] = string(f)
	}
	return out
}

// TestWaitingIconMatchesLibrary keeps the waiting mark of the preview (OVERSIRE-991) equal to the mark that
// the daemon puts on its waiting page: the icon of the library.
func TestWaitingIconMatchesLibrary(t *testing.T) {
	icon := artifacts.HostIcon(artifacts.HostWaiting)
	raw, err := os.ReadFile(filepath.Join("testdata", "waiting-mark.svg"))
	if err != nil {
		t.Fatal(err)
	}
	_, data, ok := strings.Cut(icon, "data:image/svg+xml,")
	if !ok {
		t.Fatalf("icon %q", icon)
	}
	svg, err := url.PathUnescape(data)
	if err != nil || strings.TrimSpace(svg) != strings.TrimSpace(string(raw)) {
		t.Fatalf("the icon differs from testdata/waiting-mark.svg:\n%s\n%s\n%v", svg, raw, err)
	}
}
