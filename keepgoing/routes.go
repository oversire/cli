package keepgoing

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const maxBody = 4 << 10

// Routes gives the Keep going routes of the local API.
func (d *Driver) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/questions/{id}/hold", Access: server.Member, Handle: d.serveHold},
		{Pattern: "PUT /v1/sessions/{id}/keep-going", Access: server.Member, Handle: d.serveSwitch},
	}
}

func (d *Driver) serveHold(w http.ResponseWriter, r *http.Request) {
	p, err := d.Hold(r.Context(), r.PathValue("id"))
	if errors.Is(err, ErrNoPlan) {
		server.WriteError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, p)
}

func (d *Driver) serveSwitch(w http.ResponseWriter, r *http.Request) {
	var sw wire.KeepGoingSwitch
	if !server.Decode(w, r, maxBody, "", &sw) {
		return
	}
	auto, err := d.SetSession(r.Context(), r.PathValue("id"), sw.On)
	if errors.Is(err, ErrNoSession) {
		server.WriteError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, auto)
}
