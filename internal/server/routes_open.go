package server

import (
	"net/http"

	"github.com/oversire/cli/internal/code/openin"
)

const maxOpenBody = 16 << 10

// OpenRoutes is POST /v1/open-in.
type OpenRoutes struct{ folders openin.Folders }

// NewOpenRoutes makes the route.
func NewOpenRoutes(f openin.Folders) OpenRoutes { return OpenRoutes{f} }

// Routes gives POST /v1/open-in, for a caller on this machine only.
func (rt OpenRoutes) Routes() []Route {
	return []Route{{Pattern: "POST /v1/open-in", Access: LoopbackOnly, Handle: rt.open}}
}

func (rt OpenRoutes) open(w http.ResponseWriter, r *http.Request) {
	// LoopbackOnly also lets in a paired CLI and a browser with full access. They are on other machines.
	if c, _ := CallerFrom(r.Context()); !c.Loopback {
		WriteError(w, http.StatusForbidden, "Only a program on this machine opens a folder.")
		return
	}
	var q openin.OpenInRequest
	if !Decode(w, r, maxOpenBody, "", &q) {
		return
	}
	if err := rt.folders.Open(r.Context(), q); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
