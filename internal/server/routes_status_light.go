package server

import (
	"net/http"

	"github.com/oversire/cli/internal/notify/light"
)

// StatusLightRoutes gives GET /v1/status-light. wrap sends the call of a member to the home.
func StatusLightRoutes(l *light.Light, wrap func(http.HandlerFunc) http.HandlerFunc) []Route {
	return []Route{{Pattern: "GET /v1/status-light", Access: Member, Handle: wrap(func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, l.Current(r.Context()))
	})}}
}
