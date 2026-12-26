package server

import (
	"context"
	"net/http"

	"github.com/oversire/cli/internal/code/arbor"
)

// ArborKeeper keeps the Arbor hub of the daemon (arbor.Keeper).
type ArborKeeper interface {
	State() arbor.ArborState
	SetEnabled(ctx context.Context, v arbor.ArborSettings) (arbor.ArborState, error)
	Sync(ctx context.Context) (arbor.ArborState, error)
}

const maxArborSettingsBody = 4 << 10

// ArborRoutes gives the state of the Arbor hub to the group. The switch and the sync are loopback only.
func ArborRoutes(k ArborKeeper) []Route {
	h := arborRoutes{k}
	return []Route{
		{Pattern: "GET /v1/arbor", Access: Member, Handle: h.state},
		{Pattern: "PUT /v1/arbor/settings", Access: LoopbackOnly, Handle: h.setSettings},
		{Pattern: "POST /v1/arbor/sync", Access: LoopbackOnly, Handle: h.sync},
	}
}

type arborRoutes struct{ keeper ArborKeeper }

func (h arborRoutes) state(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, h.keeper.State())
}

func (h arborRoutes) setSettings(w http.ResponseWriter, r *http.Request) {
	var v arbor.ArborSettings
	if !Decode(w, r, maxArborSettingsBody, "", &v) {
		return
	}
	s, err := h.keeper.SetEnabled(r.Context(), v)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, s)
}

func (h arborRoutes) sync(w http.ResponseWriter, r *http.Request) {
	s, err := h.keeper.Sync(r.Context())
	if err != nil {
		WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, s)
}
