package server

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/snap"
)

const maxSnapBody = 1 << 20 // the notes and the marks of an edit

// snapRoutes serves the screenshot baskets of the home.
type snapRoutes struct {
	book    *snap.Book
	machine string // this machine, the home
}

// SnapRoutes gives the routes of the baskets. home sends a request of a member to the home, which keeps them.
func SnapRoutes(b *snap.Book, machine string, home func(http.HandlerFunc) http.HandlerFunc) []Route {
	rt := snapRoutes{book: b, machine: machine}
	return []Route{
		{Pattern: "POST /v1/snaps/shots", Access: Member, Handle: home(rt.add), Images: true},
		{Pattern: "GET /v1/snaps", Access: Member, Handle: home(rt.list)},
		{Pattern: "GET /v1/snaps/{id}", Access: Member, Handle: home(rt.one)},
		{Pattern: "GET /v1/snaps/{id}/shots/{shot}/image", Access: Member, Handle: home(rt.image)},
		{Pattern: "PUT /v1/snaps/{id}", Access: Member, Handle: home(rt.set)},
		{Pattern: "DELETE /v1/snaps/{id}", Access: Member, Handle: home(rt.remove)},
		{Pattern: "POST /v1/snaps/{id}/send", Access: Member, Handle: home(rt.send)},
	}
}

// failSnap writes err: a refusal of the baskets, of the board or of an action, else the failure of a vendor or the disk.
func failSnap(w http.ResponseWriter, err error) {
	var r snap.Refusal
	var s *app.Refusal
	switch {
	case errors.As(err, &r):
		WriteError(w, r.Status, r.Text)
	case errors.As(err, &s):
		Fail(w, err)
	case app.Refused(err):
		WriteError(w, http.StatusConflict, err.Error())
	default:
		WriteError(w, http.StatusBadGateway, err.Error())
	}
}

func answerSnap(w http.ResponseWriter, code int, v any, err error) {
	if err != nil {
		failSnap(w, err)
		return
	}
	WriteJSON(w, code, v)
}

func (rt snapRoutes) add(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, snap.MaxImage+1))
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	q := r.URL.Query()
	added, err := rt.book.Add(r.Context(), WhoCalls(r, rt.machine), snap.Upload{Basket: q.Get("basket"), Project: q.Get("project"),
		App: q.Get("app"), Title: q.Get("title"), Kind: snap.SnapKind(q.Get("kind")), Image: raw})
	answerSnap(w, http.StatusCreated, added, err)
}

func (rt snapRoutes) list(w http.ResponseWriter, _ *http.Request) {
	out, err := rt.book.List()
	answerSnap(w, http.StatusOK, out, err)
}

func (rt snapRoutes) one(w http.ResponseWriter, r *http.Request) {
	out, err := rt.book.One(r.PathValue("id"))
	answerSnap(w, http.StatusOK, out, err)
}

func (rt snapRoutes) image(w http.ResponseWriter, r *http.Request) {
	data, err := rt.book.Image(r.PathValue("id"), r.PathValue("shot"), r.URL.Query().Get("rendered") == "1")
	if err != nil {
		failSnap(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (rt snapRoutes) set(w http.ResponseWriter, r *http.Request) {
	var in snap.SnapSet
	if !Decode(w, r, maxSnapBody, "", &in) {
		return
	}
	out, err := rt.book.Set(r.PathValue("id"), in)
	answerSnap(w, http.StatusOK, out, err)
}

func (rt snapRoutes) remove(w http.ResponseWriter, r *http.Request) {
	answerSnap(w, http.StatusOK, map[string]bool{"ok": true}, rt.book.Remove(r.PathValue("id")))
}

func (rt snapRoutes) send(w http.ResponseWriter, r *http.Request) {
	var in snap.SnapSend
	if !Decode(w, r, maxSnapBody, "", &in) {
		return
	}
	// A page that goes away does not stop the uploads.
	out, err := rt.book.Send(context.WithoutCancel(r.Context()), WhoCalls(r, rt.machine), r.PathValue("id"), in)
	answerSnap(w, http.StatusOK, out, err)
}
