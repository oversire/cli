package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// maxExportBody is the most bytes of the body of POST /v1/artifacts/{id}/export.
const maxExportBody = 4 << 10

// exportRoute answers POST /v1/artifacts/{id}/export with the file, as an attachment. The
// actor is an agent when the request has the agent header, else a person.
func (h *ArtifactRoutes) exportRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactExport
	if !Decode(w, r, maxExportBody, "artifact export: ", &in) {
		return
	}
	file, err := h.s.Export(r.Context(), r.PathValue("id"), in, exportActor(r, h.s.Machine()))
	if err != nil {
		Fail(w, err)
		return
	}
	writeExport(w, file)
}

// exportActor gives who exports through the API: an agent when the request has the agent
// header, else a person; through the CLI or the app, as the server saw the call.
func exportActor(r *http.Request, machine string) event.Actor {
	who := WhoCalls(r, machine)
	if who.Type != event.ActorAgent || who.Name == "" {
		return event.Actor{Type: event.ActorHuman, Name: "you", Via: who.Via}
	}
	return event.Actor{Type: event.ActorAgent, Name: who.Name, Via: who.Via}
}

// webExportRoute answers GET /artifacts/{token}/export?format=F[&v=N|&draft=1][&board=P][&paper=X]:
// the file of an export from the stable link of an artifact. A person who has the link can
// export, as the person can see the page. An error is JSON {error, message} with the status
// of the export.
func (h *ArtifactRoutes) webExportRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	in, err := exportVersion(r.URL.Query())
	if err != nil {
		writeWebExportError(w, app.Refuse(app.Invalid, "%s", err))
		return
	}
	file, err := h.s.Export(r.Context(), rec.ID, in, event.Actor{Type: event.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebExportError(w, err)
		return
	}
	writeExport(w, file)
}

// exportVersion reads the query of the web export. format is required; v names a version;
// draft is 1 to take the draft folder; board and paper go to the export. Errors: a missing or
// unknown format, draft with v, or a v that is not a number from 1.
func exportVersion(q url.Values) (artifact.ArtifactExport, error) {
	in := artifact.ArtifactExport{Format: artifact.ArtifactExportFormat(q.Get("format")), Board: strings.TrimSpace(q.Get("board")), Paper: q.Get("paper")}
	switch {
	case in.Format == "":
		return in, errors.New("Give format: pdf, png, html, md or docx.") //nolint:staticcheck // a person reads the text
	case !slices.Contains(artifact.ExportFormats(), in.Format):
		return in, fmt.Errorf("The format %q is not one of pdf, png, html, md or docx.", in.Format) //nolint:staticcheck // a person reads the text
	}
	if draft := q.Get("draft"); draft != "" {
		if draft != "1" && draft != "true" {
			return in, fmt.Errorf("draft is 1, not %q.", draft) //nolint:staticcheck // a person reads the text
		}
		in.Draft = true
	}
	if raw := q.Get("v"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return in, fmt.Errorf("v %q is not a number from 1.", raw) //nolint:staticcheck // a person reads the text
		}
		in.Version = n
	}
	if in.Version != 0 && in.Draft {
		return in, errors.New("Give v or draft, not both.") //nolint:staticcheck // a person reads the text
	}
	return in, nil
}

// writeExport answers the file of an export as an attachment that no cache keeps.
func writeExport(w http.ResponseWriter, file artifacts.ExportFile) {
	hdr := w.Header()
	hdr.Set("Content-Type", file.MIME)
	hdr.Set("Content-Disposition", `attachment; filename="`+headerName(file.Name)+`"`)
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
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
		kind, status = refusal.Kind.String(), Status(refusal.Kind)
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, status, map[string]string{"error": kind, "message": err.Error()})
}
