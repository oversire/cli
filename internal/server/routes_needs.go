package server

import (
	"net/http"
	"time"

	"github.com/oversire/cli/internal/notify/needs"
	"github.com/oversire/cli/internal/tracker/work"
)

const maxSnoozeBody = 4 << 10

type needsRoutes struct{ book *needs.Book }

// NeedsRoutes gives the list and the snooze. wrap sends the call of a member to the home, which has the sources.
func NeedsRoutes(book *needs.Book, wrap func(http.HandlerFunc) http.HandlerFunc) []Route {
	n := needsRoutes{book}
	return []Route{
		{Pattern: "GET /v1/needs", Access: Member, Handle: wrap(n.list)},
		{Pattern: "POST /v1/needs/snooze", Access: Member, Handle: wrap(n.snooze)},
	}
}

func (n needsRoutes) list(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, n.book.List(r.Context()))
}

func (n needsRoutes) snooze(w http.ResponseWriter, r *http.Request) {
	var req work.NeedsSnooze
	if !Decode(w, r, maxSnoozeBody, "The body is not valid JSON: ", &req) {
		return
	}
	if req.Hours < 0 || req.Hours > 24*365 {
		WriteError(w, http.StatusBadRequest, "Give the hours as a number from 1 to 8760.")
		return
	}
	if err := n.book.Snooze(req.ID, time.Duration(req.Hours)*time.Hour); err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, req)
}
