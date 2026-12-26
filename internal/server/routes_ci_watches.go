package server

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
)

// CIWatches serves the watches of the home daemon.
type CIWatches struct {
	w    *ci.Watches
	self func() string
}

// NewCIWatches gives the routes of w. self names this machine for a request from loopback.
func NewCIWatches(w *ci.Watches, self func() string) *CIWatches { return &CIWatches{w: w, self: self} }

// Routes gives POST and GET /v1/ci/watches. A member daemon sends each request to home.
func (c *CIWatches) Routes(fwd *Forward) []Route {
	return []Route{
		{Pattern: "POST /v1/ci/watches", Access: Member, Handle: fwd.Wrap(c.post)},
		{Pattern: "GET /v1/ci/watches", Access: Member, Handle: fwd.Wrap(c.get)},
	}
}

func (c *CIWatches) post(w http.ResponseWriter, req *http.Request) {
	var body checks.CIWatchRequest
	if !Decode(w, req, ciWatchBody, "Give a JSON body: ", &body) {
		return
	}
	ans, err := c.w.Add(body, c.machineOf(req))
	if err != nil {
		ciWatchFail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ans)
}

func (c *CIWatches) get(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, c.w.List())
}

// machineOf names the machine of the caller. A caller on loopback is this machine.
func (c *CIWatches) machineOf(req *http.Request) string {
	if caller, ok := CallerFrom(req.Context()); ok {
		if caller.Machine != "" {
			return caller.Machine
		}
		if !caller.Loopback && caller.Name != "" {
			return caller.Name
		}
	}
	return c.self()
}

// ciWatchFail writes the reply for an error of a watch call.
func ciWatchFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ci.ErrUntracked):
		WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ci.ErrNoCIData):
		WriteError(w, http.StatusServiceUnavailable, err.Error())
	default:
		Fail(w, err)
	}
}

// CINotify serves the notify jobs of this daemon.
type CINotify struct{ n *ci.Notifier }

// NewCINotify gives the routes of n.
func NewCINotify(n *ci.Notifier) *CINotify { return &CINotify{n: n} }

// Routes gives POST and GET /v1/ci/notify. Only an agent on this machine can ask.
func (c *CINotify) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/ci/notify", Access: LoopbackOnly, Handle: c.post},
		{Pattern: "GET /v1/ci/notify", Access: LoopbackOnly, Handle: c.get},
	}
}

func (c *CINotify) post(w http.ResponseWriter, r *http.Request) {
	var req checks.CIWatchRequest
	if !Decode(w, r, ciWatchBody, "Give a JSON body: ", &req) {
		return
	}
	ans, err := c.n.Start(r.Context(), req)
	var he *checks.HomeError
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, ans)
	case errors.Is(err, ci.ErrNoSession), errors.Is(err, ci.ErrCannotSend):
		WriteError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, ci.ErrFull):
		WriteError(w, http.StatusTooManyRequests, err.Error())
	case errors.As(err, &he) && he.Status != 0:
		WriteError(w, he.Status, he.Text)
	case errors.As(err, &he):
		WriteError(w, http.StatusServiceUnavailable, he.Text)
	default:
		ciWatchFail(w, err)
	}
}

func (c *CINotify) get(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, c.n.List())
}
