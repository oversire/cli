package projecticon

import (
	"errors"
	"io"
	"net/http"

	"github.com/oversire/cli/server"
)

// Routes gives the routes of the looks. home sends a request of a member to the home, which keeps the images.
func (b *Book) Routes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	// known writes the refusal of a key that no tracked project has.
	known := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		p, ok := b.project(r.PathValue("key"))
		if !ok {
			server.WriteError(w, http.StatusNotFound, "OverSire has no loaded project "+r.PathValue("key")+".")
		}
		return p.Identifier, ok
	}
	done := func(w http.ResponseWriter, err error) {
		switch {
		case errors.Is(err, errImage):
			server.WriteError(w, http.StatusBadRequest, err.Error())
		case err != nil:
			server.WriteError(w, http.StatusInternalServerError, err.Error())
		default:
			server.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}
	looks := func(w http.ResponseWriter, _ *http.Request) { server.WriteJSON(w, http.StatusOK, b.Looks()) }
	get := func(w http.ResponseWriter, r *http.Request) {
		raw, ok := b.Image(r.PathValue("key"), r.URL.Query().Get("source") == "upload")
		if !ok {
			server.WriteError(w, http.StatusNotFound, "This project has no image.")
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(raw)
	}
	put := func(w http.ResponseWriter, r *http.Request) {
		key, ok := known(w, r)
		if !ok {
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxUpload+1))
		if err != nil {
			done(w, errImage)
			return
		}
		done(w, b.Upload(key, raw))
	}
	remove := func(w http.ResponseWriter, r *http.Request) {
		if key, ok := known(w, r); ok {
			done(w, b.Remove(key))
		}
	}
	return []server.Route{
		{Pattern: "GET /v1/project-looks", Access: server.Member, Handle: home(looks)},
		{Pattern: "GET /v1/projects/{key}/icon", Access: server.Member, Handle: home(get)},
		{Pattern: "PUT /v1/projects/{key}/icon", Access: server.Member, Handle: home(put), Images: true},
		{Pattern: "DELETE /v1/projects/{key}/icon", Access: server.Member, Handle: home(remove)},
	}
}
