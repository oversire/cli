package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/chrome"

	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// maxExportBody is the most bytes of the body of POST /v1/artifacts/{id}/export.
const maxExportBody = 4 << 10

// defaultRenderWait is how long an export waits for the renderer that another export holds.
const defaultRenderWait = 60 * time.Second

// exportFormats are the formats of the contract, in the order of the menu.
var exportFormats = []wire.ArtifactExportFormat{
	wire.ArtifactExportPDF, wire.ArtifactExportPNG, wire.ArtifactExportHTML, wire.ArtifactExportMD, wire.ArtifactExportDOCX,
}

// Actor is who exports an artifact: the type, the name ("you" or "browser" for a person) and
// the path of the call (cli, app, web).
type Actor = event.Actor

// exportSource is the bundle of an export: its id in the store (<id> or <id>@draft), its
// number, the end of the file name and its files.
type exportSource struct {
	id     string
	n      int
	suffix string
	draft  bool
	fsys   fs.FS
}

// Export makes one file of an artifact: a saved version (in.Version, else the latest) or the
// draft (in.Draft). The daemon renders one file at a time: a PDF or a PNG takes the renderer
// and waits at most RenderWait for it. It writes artifact.exported. Errors: Refuse NotFound for
// an unknown artifact, version or draft; Invalid for version with draft, a format that the kind
// does not have, a bad board or paper, or a bundle that does not check; Unavailable (503) when
// the machine has no Chrome or Chromium, or when another export holds the renderer; the errors
// of the store.
func (s *Service) Export(ctx context.Context, ref string, in wire.ArtifactExport, actor Actor) (artifacts.ExportFile, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return artifacts.ExportFile{}, app.Refuse(app.NotFound, "No artifact %s.", ref)
	}
	if err := checkExport(in); err != nil {
		return artifacts.ExportFile{}, err
	}
	src, err := s.exportSource(rec, in)
	if err != nil {
		return artifacts.ExportFile{}, err
	}
	// The format is checked before the renderer is taken, so a bad format does not wait for
	// a render that runs.
	formats, err := s.formatsOf(ctx, src.fsys)
	if err != nil {
		return artifacts.ExportFile{}, exportErr(err, s.machine)
	}
	format := artifacts.ExportFormat(in.Format)
	if !slices.Contains(formats, format) {
		return artifacts.ExportFile{}, app.Refuse(app.Invalid, "%s has no format %s. Its formats are %s.", rec.Name, in.Format, joinFormats(formats))
	}
	paper := in.Paper
	if paper == "" {
		paper = "letter"
	}
	var renderer artifacts.Renderer
	if format == artifacts.ExportPDF || format == artifacts.ExportPNG {
		if renderer, err = s.holdRenderer(ctx); err != nil {
			return artifacts.ExportFile{}, err
		}
		defer s.Release()
	}
	pageURL, err := s.host.ExportURL(ctx, src.id, src.n, s.loopback)
	if err != nil {
		return artifacts.ExportFile{}, app.Refuse(app.NotFound, "No version %d of %s.", src.n, rec.Name)
	}
	file, err := artifacts.ExportBundle(ctx, src.fsys, artifacts.BundleExport{
		Format: format, Board: in.Board, Paper: paper, Name: rec.Name + src.suffix, Title: rec.Title,
		Elements: s.elements, Renderer: renderer, URL: pageURL,
	})
	if err != nil {
		return artifacts.ExportFile{}, exportErr(err, s.machine)
	}
	s.exported(ctx, rec, src, in.Format, actor)
	return file, nil
}

// checkExport checks the arguments of an export that do not need the artifact.
func checkExport(in wire.ArtifactExport) error {
	if in.Version != 0 && in.Draft {
		return app.Refuse(app.Invalid, "Give version or draft, not both.")
	}
	if !slices.Contains(exportFormats, in.Format) {
		return app.Refuse(app.Invalid, "The format %q is not one of pdf, png, html, md or docx.", in.Format)
	}
	if in.Paper != "" && in.Paper != "letter" && in.Paper != "a4" {
		return app.Refuse(app.Invalid, "The paper %q is not letter or a4.", in.Paper)
	}
	return nil
}

// holdRenderer gives the renderer and takes it for one render. The caller calls Release.
func (s *Service) holdRenderer(ctx context.Context) (artifacts.Renderer, error) {
	renderer, err := s.Renderer()
	if err != nil {
		return nil, exportErr(err, s.machine)
	}
	return renderer, s.takeRenderer(ctx)
}

// exportSource picks the bundle of an export: the draft folder, or a saved version of the
// store. The draft is version 1 of the id <id>@draft, as the host serves it.
func (s *Service) exportSource(rec Record, in wire.ArtifactExport) (exportSource, error) {
	n := in.Version
	if n == 0 {
		n = rec.LatestVersion()
	}
	if !in.Draft && (n == 0 || !rec.HasVersion(n)) {
		return exportSource{}, app.Refuse(app.NotFound, "No version %d of %s.", n, rec.Name)
	}
	src := exportSource{n: n, draft: in.Draft}
	if in.Draft {
		src.id, src.n, src.suffix = rec.ID+art.DraftSuffix, 1, "-draft"
	} else {
		src.id, src.suffix = rec.ID, "-v"+strconv.Itoa(n)
	}
	if src.fsys = s.bundleFS(rec, n, in.Draft); src.fsys == nil {
		if in.Draft {
			return exportSource{}, app.Refuse(app.NotFound, "%s has no draft.", rec.Name)
		}
		return exportSource{}, app.Refuse(app.NotFound, "No version %d of %s.", n, rec.Name)
	}
	return src, nil
}

// bundleFS gives the files of version n of an artifact from the store, or of its draft folder.
// It gives nil when they are not on this machine.
func (s *Service) bundleFS(rec Record, n int, draft bool) fs.FS {
	if draft {
		if !s.HasDraft(rec.ID) {
			return nil
		}
		return os.DirFS(s.DraftDir(rec.ID))
	}
	fsys, err := s.store.FS(rec.ID, n)
	if err != nil {
		return nil
	}
	return fsys
}

// formatsOf gives the export formats of the bundle in fsys. Errors: the errors of Check.
func (s *Service) formatsOf(ctx context.Context, fsys fs.FS) ([]artifacts.ExportFormat, error) {
	rep, err := artifacts.Check(ctx, fsys, artifacts.CheckOptions{MaxBytes: s.max, Elements: s.elements})
	if err != nil {
		return nil, err
	}
	return artifacts.FormatsOf(rep), nil
}

// exportFormats gives the formats of the export of an artifact as the app sees them: the ones
// of its latest version, else of its draft. A bundle that does not check gives no format.
func (s *Service) exportFormats(rec Record) []wire.ArtifactExportFormat {
	n := rec.LatestVersion()
	fsys := s.bundleFS(rec, n, n == 0)
	if fsys == nil {
		return nil
	}
	formats, err := s.formatsOf(context.Background(), fsys)
	if err != nil {
		return nil
	}
	out := make([]wire.ArtifactExportFormat, 0, len(formats))
	for _, f := range formats {
		out = append(out, wire.ArtifactExportFormat(f))
	}
	return out
}

// LatestVersion gives the number of the newest saved version of a record, or 0.
func (rec Record) LatestVersion() int {
	n := 0
	for _, v := range rec.Versions {
		if v.N > n {
			n = v.N
		}
	}
	return n
}

// HasVersion tells if the record has the saved version n.
func (rec Record) HasVersion(n int) bool {
	return slices.ContainsFunc(rec.Versions, func(v wire.ArtifactVersion) bool { return v.N == n })
}

// joinFormats lists formats for a message: pdf, png and html.
func joinFormats(formats []artifacts.ExportFormat) string {
	if len(formats) == 0 {
		return "none"
	}
	names := make([]string, len(formats))
	for i, f := range formats {
		names[i] = string(f)
	}
	switch len(names) {
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// exportErr maps an error of the export: a bundle that does not check, a bad format or board
// is Invalid; a missing renderer is Unavailable with the machine. The other errors stay.
func exportErr(err error, machine string) error {
	var limit *artifacts.LimitError
	var invalid *artifacts.InvalidError
	switch {
	case errors.As(err, &limit):
		return app.Refuse(app.Invalid, "%s", err)
	case errors.As(err, &invalid):
		return app.Refuse(app.Invalid, "%s", strings.TrimPrefix(err.Error(), "invalid artifact: "))
	case errors.Is(err, artifacts.ErrNoRenderer):
		return app.Refuse(app.Unavailable, "No Chrome or Chromium on %s. Install one to export PDF and PNG.", machine)
	}
	return err
}

// Renderer gives the renderer of a render: the one of the daemon, else Chrome or Chromium of this
// machine, found at the first render and kept. rendererMu guards the field: an export and a crop can
// look for the browser at the same time. Errors: artifacts.ErrNoRenderer.
func (s *Service) Renderer() (artifacts.Renderer, error) {
	s.rendererMu.Lock()
	defer s.rendererMu.Unlock()
	if s.renderer != nil {
		return s.renderer, nil
	}
	path, err := s.findBrowser()
	if err != nil || path == "" {
		return nil, artifacts.ErrNoRenderer
	}
	s.renderer = chrome.New(path, chrome.Options{})
	return s.renderer, nil
}

// takeRenderer waits for the renderer that another export holds, at most RenderWait. Errors:
// Refuse Unavailable when the wait ends; the error of the context.
func (s *Service) takeRenderer(ctx context.Context) error {
	t := time.NewTimer(s.renderWait)
	defer t.Stop()
	select {
	case s.renderSlot <- struct{}{}:
		return nil
	case <-t.C:
		return app.Refuse(app.Unavailable, "An export is running. Try again in a minute.")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Take waits for the renderer with no time limit. A crop uses it: a comment never fails because
// an export holds the renderer. Errors: the error of the context.
func (s *Service) Take(ctx context.Context) error {
	select {
	case s.renderSlot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release gives the renderer to the next render.
func (s *Service) Release() { <-s.renderSlot }

// PageURL gives the URL maker of the files of version n of the artifact id, on the loopback
// origin. The link lasts five minutes. Errors: the errors of the store.
func (s *Service) PageURL(ctx context.Context, id string, n int) (func(string, url.Values) string, error) {
	return s.host.ExportURL(ctx, id, n, s.loopback)
}

// Bundle gives the files of version n of the artifact id. It gives nil when they are not on this
// machine.
func (s *Service) Bundle(id string, n int) fs.FS {
	rec, ok := s.book.Get(id)
	if !ok {
		return nil
	}
	return s.bundleFS(rec, n, false)
}

// Board gives one board of the canvas of version n of the artifact id. ok is false when the
// version is not on this machine or the canvas has no such board.
func (s *Service) Board(id string, n int, board string) (artifacts.Board, bool) {
	fsys := s.Bundle(id, n)
	if fsys == nil {
		return artifacts.Board{}, false
	}
	raw, err := fs.ReadFile(fsys, "canvas.json")
	var canvas struct {
		Boards map[string]artifacts.Board `json:"boards"`
	}
	if err != nil || json.Unmarshal(raw, &canvas) != nil {
		return artifacts.Board{}, false
	}
	b, ok := canvas.Boards[board]
	return b, ok
}

// exported writes artifact.exported: the artifact, its version or its draft, and the format.
func (s *Service) exported(ctx context.Context, rec Record, src exportSource, format wire.ArtifactExportFormat, actor Actor) {
	payload := map[string]any{"id": rec.ID, "name": rec.Name, "format": format, "version": src.n}
	what := fmt.Sprintf("%s v%d", rec.Name, src.n)
	if src.draft {
		delete(payload, "version")
		payload["draft"] = true
		what = rec.Name + " draft"
	}
	s.event(ctx, rec, wire.ArtifactPut{}, wire.KindArtifactExported, actor.Type, actor.Name, actor.Via, fmt.Sprintf("Exported %s as %s", what, format), payload)
}

// exportRoute answers POST /v1/artifacts/{id}/export with the file, as an attachment. The
// actor is an agent when the request has the agent header, else a person.
func (s *Service) exportRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactExport
	if !server.Decode(w, r, maxExportBody, "artifact export: ", &in) {
		return
	}
	file, err := s.Export(r.Context(), r.PathValue("id"), in, exportActor(r, s.machine))
	if err != nil {
		server.Fail(w, err)
		return
	}
	writeExport(w, file)
}

// exportActor gives who exports through the API: an agent when the request has the agent
// header, else a person; through the CLI or the app, as the server saw the call.
func exportActor(r *http.Request, machine string) Actor {
	who := server.WhoCalls(r, machine)
	if who.Type != wire.ActorAgent || who.Name == "" {
		return Actor{Type: wire.ActorHuman, Name: "you", Via: who.Via}
	}
	return Actor{Type: wire.ActorAgent, Name: who.Name, Via: who.Via}
}

// webExportRoute answers GET /artifacts/{token}/export?format=F[&v=N|&draft=1][&board=P][&paper=X]:
// the file of an export from the stable link of an artifact. A person who has the link can
// export, as the person can see the page. An error is JSON {error, message} with the status
// of the export.
func (s *Service) webExportRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	in, err := exportVersion(r.URL.Query())
	if err != nil {
		writeWebExportError(w, app.Refuse(app.Invalid, "%s", err))
		return
	}
	file, err := s.Export(r.Context(), rec.ID, in, Actor{Type: wire.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebExportError(w, err)
		return
	}
	writeExport(w, file)
}

// exportVersion reads the query of the web export. format is required; v names a version;
// draft is 1 to take the draft folder; board and paper go to the export. Errors: a missing or
// unknown format, draft with v, or a v that is not a number from 1.
func exportVersion(q url.Values) (wire.ArtifactExport, error) {
	in := wire.ArtifactExport{Format: wire.ArtifactExportFormat(q.Get("format")), Board: strings.TrimSpace(q.Get("board")), Paper: q.Get("paper")}
	switch {
	case in.Format == "":
		return in, errors.New("Give format: pdf, png, html, md or docx.")
	case !slices.Contains(exportFormats, in.Format):
		return in, fmt.Errorf("The format %q is not one of pdf, png, html, md or docx.", in.Format)
	}
	if draft := q.Get("draft"); draft != "" {
		if draft != "1" && draft != "true" {
			return in, fmt.Errorf("draft is 1, not %q.", draft)
		}
		in.Draft = true
	}
	if raw := q.Get("v"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return in, fmt.Errorf("v %q is not a number from 1.", raw)
		}
		in.Version = n
	}
	if in.Version != 0 && in.Draft {
		return in, errors.New("Give v or draft, not both.")
	}
	return in, nil
}

// writeExport answers the file of an export as an attachment that no cache keeps.
func writeExport(w http.ResponseWriter, file artifacts.ExportFile) {
	h := w.Header()
	h.Set("Content-Type", file.MIME)
	h.Set("Content-Disposition", `attachment; filename="`+headerName(file.Name)+`"`)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(file.Body)
}

// headerName keeps a file name safe inside the quotes of a header.
func headerName(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
}

// writeWebExportError writes an error of the web export as {error, message}: the kind of a
// refusal and its text, else internal and the text of the error.
func writeWebExportError(w http.ResponseWriter, err error) {
	kind, status := "internal", http.StatusInternalServerError
	var refusal *app.Refusal
	if errors.As(err, &refusal) {
		kind, status = refusal.Kind.String(), server.Status(refusal.Kind)
	}
	w.Header().Set("Cache-Control", "no-store")
	server.WriteJSON(w, status, map[string]string{"error": kind, "message": err.Error()})
}
