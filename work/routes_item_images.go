package work

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
)

// ImageRoutes serves the bytes of the pictures and the files of the items, so a page holds no address of the tracker.
// It also takes the bytes of a new file.
type ImageRoutes struct {
	b      *Board
	images *Images
}

func NewImageRoutes(b *Board) *ImageRoutes { return &ImageRoutes{b, NewImages(b)} }

// Routes gives the picture route and the file routes. home sends a call to the machine that reads the trackers.
func (m *ImageRoutes) Routes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/item-images/{id}", Access: server.Member, Handle: home(m.get)},
		{Pattern: "GET /v1/item-files/{id}", Access: server.Member, Handle: home(m.download)},
		{Pattern: "PUT /v1/item-files/{sha256}", Access: server.Member, Handle: home(m.put), Bytes: true},
	}
}

// put keeps the bytes of a file under their hash in the ticket store, for an item.attach that comes next.
func (m *ImageRoutes) put(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha256")
	if !FileHash.MatchString(sha) {
		server.WriteError(w, http.StatusBadRequest, "Give the SHA-256 hash of the file: 64 characters, 0 to 9 and a to f.")
		return
	}
	keeper, err := m.b.Keeper(r.Context())
	if err != nil {
		server.Fail(w, err)
		return
	}
	has, err := keeper.HasBytes(r.Context(), sha)
	if err != nil {
		server.Fail(w, err)
		return
	}
	if has {
		_, _ = io.Copy(io.Discard, r.Body) // the caller sends the whole file before it reads the answer
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch err := keeper.PutBytes(r.Context(), sha, r.Body); {
	case errors.Is(err, provider.ErrTooLarge):
		server.WriteError(w, http.StatusRequestEntityTooLarge, "The file is larger than 100 MB.")
	case errors.Is(err, provider.ErrHash):
		server.WriteError(w, http.StatusUnprocessableEntity, "The bytes have a different hash.")
	case err != nil:
		server.Fail(w, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// download sends a file as an attachment, so a browser does not show it as a page.
func (m *ImageRoutes) download(w http.ResponseWriter, r *http.Request) {
	key, id := r.URL.Query().Get("key"), r.PathValue("id")
	if key == "" {
		server.WriteError(w, http.StatusBadRequest, "Give key.")
		return
	}
	body, name, err := m.images.Open(provider.WithUser(r.Context()), key, id)
	switch {
	case errors.Is(err, provider.ErrNotFound) || action.Refused(err):
		server.WriteError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, body) // a cut answer is an error at the caller
}

func (m *ImageRoutes) get(w http.ResponseWriter, r *http.Request) {
	q, id := r.URL.Query(), r.PathValue("id")
	var data []byte
	var err error
	switch {
	case q.Get("key") != "":
		data, err = m.images.OfItem(r.Context(), q.Get("key"), id)
	case q.Get("project") != "" && q.Get("intake") != "":
		data, err = m.images.OfIntake(r.Context(), q.Get("project"), q.Get("intake"), id)
	default:
		server.WriteError(w, http.StatusBadRequest, "Give key, or project and intake.")
		return
	}
	if err != nil {
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if data == nil {
		server.WriteError(w, http.StatusNotFound, "This item has no picture with that id.")
		return
	}
	// Only the content gives the type. SVG can hold script, so it is not a picture here.
	kind := http.DetectContentType(data)
	if !slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, kind) {
		server.WriteError(w, http.StatusUnsupportedMediaType, "The file is not a PNG, JPEG, GIF or WebP picture.")
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=600")
	w.Write(data)
}
