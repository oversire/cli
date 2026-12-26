package work

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"

	"github.com/oversire/cli/internal/core/app"
	webserver "github.com/oversire/cli/internal/server"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// ImageRoutes serves the bytes of the pictures and the files of the items, so a page holds no address of the tracker.
// It also takes the bytes of a new file.
type ImageRoutes struct {
	b      *Board
	images *twork.Images
}

func NewImageRoutes(b *Board, files twork.SignedFiles) *ImageRoutes {
	return &ImageRoutes{b, twork.NewImages(b, files)}
}

// Routes gives the picture route and the file routes. home sends a call to the machine that reads the trackers.
func (m *ImageRoutes) Routes(home func(http.HandlerFunc) http.HandlerFunc) []webserver.Route {
	return []webserver.Route{
		{Pattern: "GET /v1/item-images/{id}", Access: webserver.Member, Handle: home(m.get)},
		{Pattern: "GET /v1/item-files/{id}", Access: webserver.Member, Handle: home(m.download)},
		{Pattern: "PUT /v1/item-files/{sha256}", Access: webserver.Member, Handle: home(m.put), Bytes: true},
	}
}

// put keeps the bytes of a file under their hash in the ticket store, for an item.attach that comes next.
func (m *ImageRoutes) put(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha256")
	if !twork.FileHash.MatchString(sha) {
		webserver.WriteError(w, http.StatusBadRequest, "Give the SHA-256 hash of the file: 64 characters, 0 to 9 and a to f.")
		return
	}
	keeper, err := m.b.Keeper(r.Context())
	if err != nil {
		webserver.Fail(w, err)
		return
	}
	has, err := keeper.HasBytes(r.Context(), sha)
	if err != nil {
		webserver.Fail(w, err)
		return
	}
	if has {
		_, _ = io.Copy(io.Discard, r.Body) // the caller sends the whole file before it reads the answer
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch err := keeper.PutBytes(r.Context(), sha, r.Body); {
	case errors.Is(err, vendors.ErrTooLarge):
		webserver.WriteError(w, http.StatusRequestEntityTooLarge, "The file is larger than 100 MB.")
	case errors.Is(err, vendors.ErrHash):
		webserver.WriteError(w, http.StatusUnprocessableEntity, "The bytes have a different hash.")
	case err != nil:
		webserver.Fail(w, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// download sends a file as an attachment, so a browser does not show it as a page.
func (m *ImageRoutes) download(w http.ResponseWriter, r *http.Request) {
	key, id := r.URL.Query().Get("key"), r.PathValue("id")
	if key == "" {
		webserver.WriteError(w, http.StatusBadRequest, "Give key.")
		return
	}
	body, name, err := m.images.Open(vendors.WithUser(r.Context()), key, id)
	switch {
	case errors.Is(err, vendors.ErrNotFound) || app.Refused(err):
		webserver.WriteError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		webserver.WriteError(w, http.StatusBadGateway, err.Error())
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
		webserver.WriteError(w, http.StatusBadRequest, "Give key, or project and intake.")
		return
	}
	if err != nil {
		webserver.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if data == nil {
		webserver.WriteError(w, http.StatusNotFound, "This item has no picture with that id.")
		return
	}
	// Only the content gives the type. SVG can hold script, so it is not a picture here.
	kind := http.DetectContentType(data)
	if !slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, kind) {
		webserver.WriteError(w, http.StatusUnsupportedMediaType, "The file is not a PNG, JPEG, GIF or WebP picture.")
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=600")
	_, _ = w.Write(data) // a caller that left needs no error
}
