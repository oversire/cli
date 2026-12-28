package server

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/vendors"
)

type pollRoutes struct {
	p *poll.Poller
	h *vendors.Handover
}

// PollRoutes gives the routes of /v1/vendor-data. A machine that is not home forwards the read. The refresh is for
// this machine only: a mark names the actor of a row.
func PollRoutes(p *poll.Poller, h *vendors.Handover, fwd *Forward) []Route {
	r := pollRoutes{p: p, h: h}
	return []Route{
		{Pattern: "GET /v1/vendor-data", Access: Member, Handle: fwd.Wrap(r.get)},
		{Pattern: "POST /v1/vendor-data/refresh", Access: HostOnly, Handle: r.refresh},
	}
}

func (r pollRoutes) get(w http.ResponseWriter, _ *http.Request) {
	d := r.h.State()
	WriteJSON(w, http.StatusOK, vendors.VendorDataState{Ready: d.Ready, Polling: d.Poll, Reader: d.Reader,
		Missing: d.Missing, Accounts: r.p.Accounts()})
}

func (r pollRoutes) refresh(w http.ResponseWriter, req *http.Request) {
	var in vendors.VendorRefresh
	if !Decode(w, req, 1<<20, "bad json: ", &in) {
		return
	}
	if !r.h.State().Poll {
		WriteError(w, http.StatusConflict, vendors.ErrNotRunning.Error())
		return
	}
	if err := r.p.Resolve(&in); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	answer, err := r.p.Refresh(req.Context(), in)
	switch {
	case errors.Is(err, vendors.ErrNotRunning):
		WriteError(w, http.StatusConflict, err.Error())
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		WriteJSON(w, http.StatusOK, answer)
	}
}
