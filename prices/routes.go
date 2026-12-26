package prices

import (
	"errors"
	"net/http"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxBody = 1 << 20

// Wrapper runs a handler on home (server.Forward).
type Wrapper interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
}

// Routes gives the /v1/prices routes and the price routes of the accounts. They run on home; a member forwards them.
// fwd nil: each daemon answers. Only a person removes a card. self gives the machine of this daemon.
func (b *Book) Routes(fwd Wrapper, self func() string) []server.Route {
	home := func(h http.HandlerFunc) http.HandlerFunc {
		if fwd == nil {
			return h
		}
		return fwd.Wrap(h)
	}
	const noDaemon = "only an app or the CLI changes the prices"
	return []server.Route{
		{Pattern: "GET /v1/prices", Access: server.Member, Handle: home(b.page)},
		{Pattern: "GET /v1/prices/cards/{card}", Access: server.Member, Handle: home(b.getCard)},
		{Pattern: "PUT /v1/prices/cards/{card}", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(b.putCard(self)))},
		{Pattern: "DELETE /v1/prices/cards/{card}", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded(noDaemon, server.HumanOnly("only a person removes a card", home(b.deleteCard(self))))},
		{Pattern: "GET /v1/agent-accounts/{id}/price", Access: server.Member, Handle: home(b.getPricing)},
		{Pattern: "PUT /v1/agent-accounts/{id}/price", Access: server.Member,
			Handle: server.RefuseDaemonUnlessForwarded(noDaemon, home(b.putPricing(self)))},
	}
}

func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalid):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNotFound):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrInUse), errors.Is(err, ErrStale):
		server.WriteError(w, http.StatusConflict, err.Error())
	default:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	}
}

func cardPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("card")
	if !wire.ValidCardID(id) {
		server.WriteError(w, http.StatusBadRequest, "The card id has 1 to 48 characters: a-z, 0-9 and -.")
		return "", false
	}
	return id, true
}

func accountPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !wire.ValidAccountID(id) {
		server.WriteError(w, http.StatusBadRequest, "The account id is <harness>:<name>, for example claude:btd.")
		return "", false
	}
	return id, true
}

func (b *Book) page(w http.ResponseWriter, r *http.Request) {
	page, err := b.Page(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

func (b *Book) getCard(w http.ResponseWriter, r *http.Request) {
	id, ok := cardPath(w, r)
	if !ok {
		return
	}
	var at *time.Time
	if s := r.URL.Query().Get("at"); s != "" {
		d, err := time.ParseInLocation(time.DateOnly, s, b.zone())
		if err != nil {
			server.WriteError(w, http.StatusBadRequest, "at is a day, YYYY-MM-DD.")
			return
		}
		at = &d
	}
	v, err := b.Card(r.Context(), id, at)
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, v)
}

func (b *Book) putCard(self func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := cardPath(w, r)
		if !ok {
			return
		}
		via := r.URL.Query().Get("via")
		if via != "" && via != "import" {
			server.WriteError(w, http.StatusBadRequest, "via is import or empty.")
			return
		}
		var c wire.RateCard
		if !server.Decode(w, r, maxBody, "bad json: ", &c) {
			return
		}
		if c.ID == "" {
			c.ID = id
		}
		if c.ID != id {
			server.WriteError(w, http.StatusBadRequest, "The id in the body must be the id in the path.")
			return
		}
		v, err := b.PutCard(r.Context(), c, via, server.WhoCalls(r, self()))
		if err != nil {
			fail(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, v)
	}
}

func (b *Book) deleteCard(self func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := cardPath(w, r)
		if !ok {
			return
		}
		if err := b.RemoveCard(r.Context(), id, server.WhoCalls(r, self())); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (b *Book) getPricing(w http.ResponseWriter, r *http.Request) {
	id, ok := accountPath(w, r)
	if !ok {
		return
	}
	v, err := b.Pricing(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, v)
}

func (b *Book) putPricing(self func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := accountPath(w, r)
		if !ok {
			return
		}
		var p wire.AccountPricing
		if !server.Decode(w, r, maxBody, "bad json: ", &p) {
			return
		}
		if p.Account == "" {
			p.Account = id
		}
		if p.Account != id {
			server.WriteError(w, http.StatusBadRequest, "The account in the body must be the account in the path.")
			return
		}
		v, err := b.PutPricing(r.Context(), p, server.WhoCalls(r, self()))
		if err != nil {
			fail(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, v)
	}
}
