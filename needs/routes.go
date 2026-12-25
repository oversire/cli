package needs

import (
	"net/http"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxBody = 4 << 10

// Routes gives the list and the snooze. home passes a call of a member to the home, which has the sources.
func (b *Book) Routes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/needs", Access: server.Member, Handle: home(func(w http.ResponseWriter, r *http.Request) {
			server.WriteJSON(w, http.StatusOK, b.List(r.Context()))
		})},
		{Pattern: "POST /v1/needs/snooze", Access: server.Member, Handle: home(b.serveSnooze)},
	}
}

func (b *Book) serveSnooze(w http.ResponseWriter, r *http.Request) {
	var req wire.NeedsSnooze
	if !server.Decode(w, r, maxBody, "The body is not valid JSON: ", &req) {
		return
	}
	if req.Hours < 0 || req.Hours > 24*365 {
		server.WriteError(w, http.StatusBadRequest, "Give the hours as a number from 1 to 8760.")
		return
	}
	if err := b.Snooze(req.ID, time.Duration(req.Hours)*time.Hour); err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, req)
}
