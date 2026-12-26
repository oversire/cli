package server

import (
	"net/http"

	"github.com/oversire/cli/internal/notify/problems"
)

// ProblemRoutes gives the problem routes. Each daemon answers with its own problems.
func ProblemRoutes(set *problems.Set) []Route {
	p := problemRoutes{set}
	return []Route{
		{Pattern: "GET /v1/problems", Access: Member, Handle: p.list},
		{Pattern: "POST /v1/problems/{id}/dismiss", Access: Member, Handle: p.dismiss},
	}
}

type problemRoutes struct{ set *problems.Set }

func (p problemRoutes) list(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, problems.ProblemsPage{Problems: p.set.Open()})
}

func (p problemRoutes) dismiss(w http.ResponseWriter, r *http.Request) {
	if !p.set.Dismiss(r.PathValue("id")) {
		WriteError(w, http.StatusNotFound, "No problem has this id.")
		return
	}
	WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
