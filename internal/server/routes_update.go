package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/fleet"
)

// updateTimeout is the time limit of a check that a client asks for.
const updateTimeout = 5 * time.Minute

type updateRoutes struct{ loop *fleet.Loop }

// UpdateRoutes: POST /v1/update checks now and answers the UpdateStatus. With ?hint=1 it asks for a check and answers 202 at once.
// With ?machine=NAME the home asks that member to check, and answers 202. home sends this form of a member to the home.
// After an install, the daemon restarts.
func UpdateRoutes(loop *fleet.Loop, home func(http.HandlerFunc) http.HandlerFunc) []Route {
	u := updateRoutes{loop}
	member := home(u.hintMember)
	return []Route{{Pattern: "POST /v1/update", Access: Member, Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("machine") {
			member(w, r)
			return
		}
		u.check(w, r)
	}}}
}

func (u updateRoutes) hintMember(w http.ResponseWriter, r *http.Request) {
	machine := r.URL.Query().Get("machine")
	switch known, sent := u.loop.HintMember(r.Context(), machine); {
	case !known:
		WriteError(w, http.StatusNotFound, "The group has no other machine "+machine+".")
	case !sent:
		WriteError(w, http.StatusBadGateway, machine+" does not answer. It updates when it sees the home again.")
	default:
		WriteJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
	}
}

func (u updateRoutes) check(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("hint") == "1" {
		u.loop.Hint()
		WriteJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), updateTimeout)
	defer cancel()
	s, _ := u.loop.Check(ctx)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s)
	if s.Installed != "" {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		u.loop.HandOver(r.Context())
	}
}
