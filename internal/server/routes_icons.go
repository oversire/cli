package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/oversire/cli/internal/tracker/icon"
)

const (
	iconTakeTimeout = 30 * time.Second
	maxTakenIcon    = 2 << 20 // the most that one read of the old home gives
)

// IconRoutes serves the looks of the projects and their images, and takes the pictures of the user from the old home.
type IconRoutes struct{ book *icon.Book }

// NewIconRoutes makes the routes.
func NewIconRoutes(book *icon.Book) *IconRoutes { return &IconRoutes{book: book} }

// Routes gives the routes. home sends a request of a member to the home, which keeps the images.
func (h *IconRoutes) Routes(home func(http.HandlerFunc) http.HandlerFunc) []Route {
	return []Route{
		{Pattern: "GET /v1/project-looks", Access: Member, Handle: home(h.looks)},
		{Pattern: "GET /v1/projects/{key}/icon", Access: Member, Handle: home(h.get)},
		{Pattern: "PUT /v1/projects/{key}/icon", Access: Member, Handle: home(h.put), Images: true},
		{Pattern: "DELETE /v1/projects/{key}/icon", Access: Member, Handle: home(h.remove)},
	}
}

func (h *IconRoutes) looks(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, h.book.Looks())
}

func (h *IconRoutes) get(w http.ResponseWriter, r *http.Request) {
	raw, ok := h.book.Image(r.PathValue("key"), r.URL.Query().Get("source") == "upload")
	if !ok {
		WriteError(w, http.StatusNotFound, "This project has no image.")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
}

func (h *IconRoutes) put(w http.ResponseWriter, r *http.Request) {
	key, ok := h.known(w, r)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, icon.MaxUpload+1))
	if err != nil {
		h.done(w, icon.ErrImage)
		return
	}
	h.done(w, h.book.Upload(key, raw))
}

func (h *IconRoutes) remove(w http.ResponseWriter, r *http.Request) {
	if key, ok := h.known(w, r); ok {
		h.done(w, h.book.Remove(key))
	}
}

// known writes the refusal of a key that no tracked project has.
func (h *IconRoutes) known(w http.ResponseWriter, r *http.Request) (string, bool) {
	p, ok := h.book.Project(r.PathValue("key"))
	if !ok {
		WriteError(w, http.StatusNotFound, "OverSire has no loaded project "+r.PathValue("key")+".")
	}
	return p.Identifier, ok
}

// done writes the reply of a write.
func (h *IconRoutes) done(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, icon.ErrImage):
		WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// TakeHome copies the pictures of the user from the old home at base (fleet.HomeTaker).
func (h *IconRoutes) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, iconTakeTimeout)
	defer cancel()
	get := func(path string) ([]byte, int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxTakenIcon))
		return raw, res.StatusCode, err
	}
	raw, status, err := get("/v1/project-looks")
	switch {
	case err != nil:
		return 0, true, nil
	case status == http.StatusNotFound:
		return 0, false, nil // an old home has no pictures
	case status != http.StatusOK:
		return 0, false, fmt.Errorf("The read of the project icons answered %d.", status) //nolint:staticcheck // a person reads the text
	}
	var looks map[string]icon.ProjectLook
	if err := json.Unmarshal(raw, &looks); err != nil {
		return 0, false, err
	}
	for key := range looks {
		if !icon.ValidKey(key) { // an upload can exist also when the project shows another mark
			continue
		}
		img, status, err := get("/v1/projects/" + url.PathEscape(key) + "/icon?source=upload")
		if err != nil {
			return records, true, nil
		}
		if status != http.StatusOK {
			continue
		}
		if err := h.book.Upload(key, img); err != nil {
			return records, false, err
		}
		records++
	}
	return records, false, nil
}
