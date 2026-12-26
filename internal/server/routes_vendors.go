package server

import (
	"net/http"

	"github.com/oversire/cli/internal/vendors"
)

// VendorAccountRoutes gives the saved vendor accounts, with no token, to a new home.
func VendorAccountRoutes(a *vendors.Accounts) []Route {
	return []Route{{Pattern: "GET /v1/vendor-accounts", Access: Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, a.Stored())
	}}}
}
