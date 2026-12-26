package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
)

const (
	maxApprovalBody     = 64 << 10
	defaultActivityRows = 20
)

type approvalRoutes struct {
	desk  *approve.Desk
	self  func() string
	clock func() time.Time
}

// ApprovalRoutes gives the /v1/approvals routes. They run on home; a member forwards them. With no fwd, each daemon
// answers. self gives the machine of this daemon.
func ApprovalRoutes(desk *approve.Desk, fwd *Forward, self func() string, clock func() time.Time) []Route {
	a := approvalRoutes{desk, self, clock}
	home := func(h http.HandlerFunc) http.HandlerFunc {
		if fwd == nil {
			return h
		}
		return fwd.Wrap(h)
	}
	return []Route{
		{Pattern: "GET /v1/approvals/settings", Access: Member, Handle: home(a.get)},
		{Pattern: "PUT /v1/approvals/settings", Access: Member, Handle: home(a.put)},
		{Pattern: "GET /v1/approvals/activity", Access: Member, Handle: home(a.activity)},
	}
}

func (a approvalRoutes) get(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, a.desk.Get())
}

func (a approvalRoutes) put(w http.ResponseWriter, r *http.Request) {
	var next session.ApprovalSettings
	if !Decode(w, r, maxApprovalBody, "", &next) {
		return
	}
	by := "app"
	if r.URL.Query().Get("by") == "cli" {
		by = "cli"
	}
	out, err := a.desk.Change(r.Context(), next, by, WhoCalls(r, a.self()).Machine)
	var stale *approve.StaleError
	switch {
	case errors.As(err, &stale):
		WriteJSON(w, http.StatusConflict, map[string]any{"error": approve.ErrStale.Error(), "current": stale.Current})
	case errors.Is(err, approve.ErrInvalid):
		WriteError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), approve.ErrInvalid.Error()+": "))
	case err != nil:
		Fail(w, err)
	default:
		WriteJSON(w, http.StatusOK, out)
	}
}

func (a approvalRoutes) activity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since := a.clock().Add(-24 * time.Hour)
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "Give since as an RFC 3339 time.")
			return
		}
		since = t
	}
	limit := defaultActivityRows
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			WriteError(w, http.StatusBadRequest, "Give limit as a number of 1 or more.")
			return
		}
		limit = n
	}
	out, err := a.desk.Activity(r.Context(), since, limit)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}
