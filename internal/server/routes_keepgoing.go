package server

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/keepgoing"
)

const maxKeepGoingBody = 4 << 10

type keepGoingRoutes struct {
	driver  *keepgoing.Driver
	resumer *keepgoing.Resumer
}

// KeepGoingRoutes gives the hold, keep going and resume routes of the local API.
func KeepGoingRoutes(driver *keepgoing.Driver, resumer *keepgoing.Resumer) []Route {
	k := keepGoingRoutes{driver, resumer}
	return []Route{
		{Pattern: "POST /v1/questions/{id}/hold", Access: Member, Handle: k.hold},
		{Pattern: "PUT /v1/sessions/{id}/keep-going", Access: Member, Handle: k.keepGoing},
		{Pattern: "POST /v1/sessions/{id}/resume", Access: Member, Handle: k.resume},
	}
}

func (k keepGoingRoutes) hold(w http.ResponseWriter, r *http.Request) {
	p, err := k.driver.Hold(r.Context(), r.PathValue("id"))
	if errors.Is(err, keepgoing.ErrNoPlan) {
		WriteError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, p)
}

func (k keepGoingRoutes) keepGoing(w http.ResponseWriter, r *http.Request) {
	var sw session.KeepGoingSwitch
	if !Decode(w, r, maxKeepGoingBody, "", &sw) {
		return
	}
	auto, err := k.driver.SetSession(r.Context(), r.PathValue("id"), sw.On)
	if errors.Is(err, keepgoing.ErrNoSession) {
		WriteError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, auto)
}

func (k keepGoingRoutes) resume(w http.ResponseWriter, r *http.Request) {
	var body session.ResumeRequest
	if err := ReadJSON(r, maxKeepGoingBody, &body); err != nil && !errors.Is(err, io.EOF) {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The zero time is now.
	var at time.Time
	by := "now"
	if body.At != nil {
		at, by = *body.At, "at"
	}
	s, err := k.resumer.ResumeAt(r.Context(), r.PathValue("id"), at, by)
	switch {
	case errors.Is(err, keepgoing.ErrNoSession):
		WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, keepgoing.ErrNotLimited):
		WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, keepgoing.ErrBadTime):
		WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		Fail(w, err)
	default:
		WriteJSON(w, http.StatusOK, s)
	}
}
