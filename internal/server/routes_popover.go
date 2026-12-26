package server

import (
	"net/http"

	"github.com/oversire/cli/internal/notify/popover"
)

// PopoverRoutes gives GET /v1/popover. wrap sends the call of a member to the home.
func PopoverRoutes(b *popover.Builder, wrap func(http.HandlerFunc) http.HandlerFunc) []Route {
	return []Route{{Pattern: "GET /v1/popover", Access: Member, Handle: wrap(func(w http.ResponseWriter, r *http.Request) {
		by, _ := CallerFrom(r.Context())
		WriteJSON(w, http.StatusOK, b.Read(r.Context(), by.Viewer()))
	})}}
}
