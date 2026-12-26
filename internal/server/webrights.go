package server

import (
	"net/http"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/fleet"
)

// The rights of a browser. An entry is a route pattern, or the id of an action for /v1/actions/{id}.
var (
	// No browser calls these: they are protocols of the apps, the daemons and the hub, or they give a secret.
	webNever = []string{ //nolint:gochecknoglobals // a constant table
		"POST /v1/agent-secrets/resolve",
		"POST /v1/group/renew", "POST /v1/group/leave", "POST /v1/group/rekey", "POST /v1/group/poke", "POST /v1/group/take-home",
		"POST /v1/leases/{name}", "DELETE /v1/leases/{name}",
		"POST /v1/state-owner", "POST /v1/store/ops",
		"POST /v1/hooks/{harness}",
	}
	// The writes of a browser that can only read and answer.
	webAnswers = []string{ //nolint:gochecknoglobals // a constant table
		"POST /v1/questions/{id}/answer", "POST /v1/questions/{id}/hold",
		"POST /v1/runner-sessions/{id}/answer", "POST /v1/runner-sessions/{id}/permission",
		"question.answer",
		// press checks that the button answers a question.
		"POST /v1/notices/{id}/press",
		// A page tells of its own failure.
		"POST /v1/web-reports",
	}
	// The reads that need full access: they start an AI job, run a program with the secrets of an account,
	// read the vendors again, or give the clipboard or the screenshots of the user.
	webFullReads = []string{"ci.explain", "account.check", "ci.refresh", "GET /v1/handoff/{id}", //nolint:gochecknoglobals // a constant table
		"GET /v1/snaps", "GET /v1/snaps/{id}", "GET /v1/snaps/{id}/shots/{shot}/image"}
	// The host-only routes that a paired browser with full access calls. A browser on loopback calls them all.
	webHostRoutes = []string{"POST /v1/vendor-data/refresh", "DELETE /v1/group/devices/{id}", "PUT /v1/web/devices/{id}"} //nolint:gochecknoglobals // a constant table
)

// WebRightsRoutes gives each entry of the rights lists, so that a test finds an entry that names nothing.
func WebRightsRoutes() []string {
	return slices.Concat(webNever, webAnswers, webFullReads, webHostRoutes)
}

// webCheck gives the status that refuses the call of a browser, or 0 when it can call the route.
// action is the {id} of an action route.
func webCheck(c Caller, route Route, action string) int {
	name := route.Pattern
	if strings.HasSuffix(name, " /v1/actions/{id}") {
		name = action
	}
	switch {
	case slices.Contains(webNever, route.Pattern):
		return http.StatusNotFound
	case c.Loopback:
		return 0
	case route.Access == HostOnly:
		if c.Access == fleet.WebFull && slices.Contains(webHostRoutes, name) {
			return 0
		}
		return http.StatusNotFound
	case c.Access == fleet.WebFull:
		return 0
	case slices.Contains(webFullReads, name):
		return http.StatusForbidden
	case route.Access == Public:
		return 0
	case route.Access == Member && (strings.HasPrefix(route.Pattern, "GET ") || slices.Contains(webAnswers, name)):
		return 0
	}
	return http.StatusForbidden
}

// webAllows applies the rights table to a browser, before the handler. It writes the refusal.
func webAllows(w http.ResponseWriter, r *http.Request, c Caller, route Route) bool {
	switch webCheck(c, route, r.PathValue("id")) {
	case http.StatusForbidden:
		WriteError(w, http.StatusForbidden, "This browser can only read and answer.")
		return false
	case http.StatusNotFound:
		http.NotFound(w, r)
		return false
	}
	return true
}
