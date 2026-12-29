package server

import (
	"maps"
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
	webHostRoutes = []string{"POST /v1/vendor-data/refresh", "DELETE /v1/group/devices/{id}", "PUT /v1/web/devices/{id}", //nolint:gochecknoglobals // a constant table
		"POST /v1/mcp-keys", "DELETE /v1/mcp-keys/{name}"}
)

// The rights of an MCP access key (OVERSIRE-1500). The text of the key page and of cli/README.md tells them.
var (
	// The changes of an access key. No entry takes a path or a command of the home, starts an agent, gives a text to a
	// running agent or changes a setting.
	keyActions = []string{ //nolint:gochecknoglobals // a constant table
		"item.archive", "item.assign", "item.assignMe", "item.attach", "item.batch", "item.comment", "item.create",
		"item.delete", "item.deleteComment", "item.dropChange", "item.edit", "item.editComment", "item.favorite",
		"item.link", "item.relate", "item.removeAttachment", "item.removeLink", "item.reopen", "item.restore",
		"item.sendChanges", "item.setAreas", "item.setEpic", "item.setLabels", "item.setPriority", "item.setStatus",
		"item.start", "item.update",
		"epic.addItems", "epic.close", "epic.create", "epic.removeItems", "epic.update",
		"intake.accept", "intake.create", "intake.decline", "intake.edit", "intake.merge", "intake.snooze",
		"plan.accept", "plan.dismiss",
		"queue.add", "queue.move", "queue.pin", "queue.remove",
		"project.addLabel", "project.addStatus", "project.refresh", "project.removeMemory", "project.setMemory",
		"project.setNorthStar",
		"ci.approve", "ci.cancel", "ci.dispatch", "ci.rerun", "ci.rerunJob", "run.ignore",
		"pr.approve", "pr.close", "pr.comment", "pr.deleteBranch", "pr.merge", "pr.requestChanges",
		"status.hold", "status.markBlocked", "status.refresh", "status.snooze",
		"finding.rank",
	}
	// The reads that an access key cannot run: conduct.preview reads a folder of the home that the call names, and
	// account.check runs a program with the secrets of an account.
	keyNoReads = []string{"account.check", "conduct.preview"} //nolint:gochecknoglobals // a constant table
	// The args that a key cannot give: they name a folder or a file of the home, or a text that goes to an agent.
	keyRefusedArgs = map[string][]string{ //nolint:gochecknoglobals // a constant table
		"item.create":        {"worktree", "machine", "branch", "shareParentGroup"},
		"item.attach":        {"files", "project", "id", "url"},
		"status.hold":        {"result"},
		"status.markBlocked": {"result"},
		"status.snooze":      {"result"},
	}
)

// keyRefusal answers a call that an access key cannot make.
const keyRefusal = "A key cannot run this. Use the oversire command on a paired machine."

// WebRightsRoutes gives each entry of the rights lists, so that a test finds an entry that names nothing.
func WebRightsRoutes() []string {
	return slices.Concat(webNever, webAnswers, webFullReads, webHostRoutes, keyActions, keyNoReads,
		slices.Collect(maps.Keys(keyRefusedArgs)))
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
