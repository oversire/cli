package snap

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fail writes err: a refusal of this package, of the board or of an action, else the failure of a vendor or the disk.
func fail(w http.ResponseWriter, err error) {
	var r refusal
	var s *server.Refusal
	switch {
	case errors.As(err, &r):
		server.WriteError(w, r.status, r.text)
	case errors.As(err, &s):
		server.Fail(w, err)
	case action.Refused(err):
		server.WriteError(w, http.StatusConflict, err.Error())
	default:
		server.WriteError(w, http.StatusBadGateway, err.Error())
	}
}

func answer(w http.ResponseWriter, code int, v any, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, code, v)
}

// Routes gives the routes of the baskets. home sends a request of a member to the home, which keeps them.
func (b *Book) Routes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	add := func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxImage+1))
		if err != nil {
			server.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		q := r.URL.Query()
		added, err := b.Add(r.Context(), server.WhoCalls(r, b.o.Machine), Upload{Basket: q.Get("basket"), Project: q.Get("project"),
			App: q.Get("app"), Title: q.Get("title"), Kind: wire.SnapKind(q.Get("kind")), Image: raw})
		answer(w, http.StatusCreated, added, err)
	}
	list := func(w http.ResponseWriter, _ *http.Request) {
		out, err := b.List()
		answer(w, http.StatusOK, out, err)
	}
	one := func(w http.ResponseWriter, r *http.Request) {
		out, err := b.One(r.PathValue("id"))
		answer(w, http.StatusOK, out, err)
	}
	image := func(w http.ResponseWriter, r *http.Request) {
		data, err := b.Image(r.PathValue("id"), r.PathValue("shot"), r.URL.Query().Get("rendered") == "1")
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	}
	set := func(w http.ResponseWriter, r *http.Request) {
		var in wire.SnapSet
		if !server.Decode(w, r, maxBody, "", &in) {
			return
		}
		out, err := b.Set(r.PathValue("id"), in)
		answer(w, http.StatusOK, out, err)
	}
	remove := func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, map[string]bool{"ok": true}, b.Remove(r.PathValue("id")))
	}
	send := func(w http.ResponseWriter, r *http.Request) {
		var in wire.SnapSend
		if !server.Decode(w, r, maxBody, "", &in) {
			return
		}
		// A page that goes away does not stop the uploads.
		out, err := b.Send(context.WithoutCancel(r.Context()), server.WhoCalls(r, b.o.Machine), r.PathValue("id"), in)
		answer(w, http.StatusOK, out, err)
	}
	return []server.Route{
		{Pattern: "POST /v1/snaps/shots", Access: server.Member, Handle: home(add), Images: true},
		{Pattern: "GET /v1/snaps", Access: server.Member, Handle: home(list)},
		{Pattern: "GET /v1/snaps/{id}", Access: server.Member, Handle: home(one)},
		{Pattern: "GET /v1/snaps/{id}/shots/{shot}/image", Access: server.Member, Handle: home(image)},
		{Pattern: "PUT /v1/snaps/{id}", Access: server.Member, Handle: home(set)},
		{Pattern: "DELETE /v1/snaps/{id}", Access: server.Member, Handle: home(remove)},
		{Pattern: "POST /v1/snaps/{id}/send", Access: server.Member, Handle: home(send)},
	}
}
