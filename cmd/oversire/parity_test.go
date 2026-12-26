package main

import (
	"bufio"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The CLI parity rule (OVERSIRE-652, "CLI parity" in the root AGENTS.md): each daemon route has an `oversire`
// command, or a reason. The tables below hold the decisions.
// A new route adds its row to one of these lists.

const (
	browserProtocol = "the protocol of the browser"
	groupProtocol   = "handshake and upkeep of the group members"
	mirrorProtocol  = "the mirror of a client app"
	testMapProtocol = "the results of a refresh and the move of a test map to a new home"
	conductProtocol = "the start of a worker of a run and the git copies between the daemons"
	verifyProtocol  = "the protocol of the Verify broker, the ledger and the remote runs"
)

// routeCovers gives the command of a route.
var routeCovers = map[string]string{
	"GET /v1/whoami":                               "daemon status",
	"GET /v1/ci/status":                            "ci status",
	"GET /v1/ci/wait":                              "ci wait",
	"POST /v1/ci/watches":                          "ci wait",
	"POST /v1/ci/notify":                           "ci wait",
	"GET /v1/ci/runs":                              "ci ls",
	"GET /v1/ci/runs/{id}":                         "ci show",
	"GET /v1/ci/runs/{id}/failures":                "ci why",
	"GET /v1/ci/jobs/{id}/log":                     "ci logs",
	"GET /v1/ci/workflows":                         "ci workflows",
	"GET /v1/ci/watches":                           "ci watches",
	"GET /v1/ci/notify":                            "ci watches",
	"POST /v1/ci/runs/{id}/explain":                "ci explain",
	"GET /v1/ci/runs/{id}/explain":                 "ci explain",
	"POST /v1/ci/runs/{id}/rerun":                  "ci rerun",
	"POST /v1/ci/jobs/{id}/rerun":                  "ci rerun",
	"POST /v1/ci/runs/{id}/cancel":                 "ci cancel",
	"POST /v1/ci/dispatch":                         "ci dispatch",
	"POST /v1/ci/runs/{id}/approve":                "ci approve",
	"POST /v1/events":                              "ticket applied",
	"POST /v1/sessions/claim":                      "ticket new",
	"GET /v1/group":                                "group show",
	"GET /v1/leases/{name}":                        "group show",
	"GET /v1/group/requests":                       "group requests",
	"POST /v1/group/requests/{id}/approve":         "group approve",
	"POST /v1/group/requests/{id}/deny":            "group deny",
	"POST /v1/group/invites":                       "group invite",
	"POST /v1/group/offers":                        "group request-code",
	"POST /v1/group/admit":                         "group admit",
	"POST /v1/group/home":                          "group home",
	"POST /v1/group/recover-home":                  "group recover-home",
	"POST /v1/group/rotate":                        "group rotate",
	"DELETE /v1/group/members/{machine}":           "group remove",
	"DELETE /v1/group/devices/{id}":                "group remove",
	"POST /v1/group/enter":                         "join",
	"GET /v1/hooks/install":                        "hooks status",
	"POST /v1/hooks/install":                       "hooks install",
	"DELETE /v1/hooks/install":                     "hooks remove",
	"GET /v1/hooks/settings":                       "hooks ci-redirect",
	"PUT /v1/hooks/settings":                       "hooks ci-redirect",
	"POST /v1/open":                                "open",
	"GET /v1/reviews":                              "review ls",
	"POST /v1/reviews/{key}/merge":                 "review merge",
	"PUT /v1/reviews/{key}/prs":                    "review ready",
	"POST /v1/reviews/{key}/ready":                 "review ready",
	"PUT /v1/reviews/{key}/plan":                   "review ready",
	"POST /v1/reviews/{key}/comments/{id}/reply":   "review reply",
	"POST /v1/runbook-runs/{id}/steps/{step}/done": "step done",
	"POST /v1/runtimes/{id}/pair":                  "orca pair",
	"DELETE /v1/runtimes/{id}/pair":                "orca unpair",
	"GET /v1/test-maps":                            "testmap show",
	"POST /v1/test-maps/refresh":                   "testmap refresh",
	"POST /v1/test-maps/explain":                   "testmap explain",
	"GET /v1/verify/settings":                      "verify repo",
	"PUT /v1/verify/settings":                      "verify repo",
	"GET /v1/verify/covered":                       "verify repo",
	"GET /v1/verify/machine":                       "verify slots",
	"PUT /v1/verify/machine":                       "verify slots",
	"GET /v1/verify/load":                          "verify slots",
	"GET /v1/verify/machines":                      "verify slots",
	"GET /v1/verify/placement":                     "verify order",
	"PUT /v1/verify/placement":                     "verify order",
	"POST /v1/update":                              "update",
	"POST /v1/verify/runs":                         "verify",
	"GET /v1/verify/runs":                          "verify ls",
	"GET /v1/verify/runs/{id}":                     "verify show",
	"GET /v1/verify/runs/{id}/log":                 "verify show",
	"POST /v1/verify/runs/{id}/cancel":             "verify cancel",
	"POST /v1/verify/runs/{id}/again":              "verify again",
	"GET /v1/verify/push-check":                    "verify push-check",
	"GET /v1/verify/statuses":                      "verify statuses",
	"GET /v1/verify/findings":                      "verify findings",
	"GET /v1/verify/note":                          "verify findings",
	"POST /v1/verify/findings/run":                 "verify findings",
	"GET /v1/verify/findings/{id}":                 "verify findings show",
	"POST /v1/verify/findings/{id}/state":          "verify findings state",
	"POST /v1/workers":                             "worker start",
	"GET /v1/workers/{id}":                         "ticket done",
	"POST /v1/workers/{id}/done":                   "worker done",
	"POST /v1/workers/{id}/escalate":               "worker escalate",
	"POST /v1/workers/{id}/send":                   "worker send",
	"POST /v1/workers/{id}/answer":                 "worker answer",
	"POST /v1/workers/{id}/interrupt":              "worker interrupt",
	"POST /v1/workers/{id}/stop":                   "worker stop",
	"GET /v1/workers/{id}/read":                    "worker read",
	"PUT /v1/workers/{id}/cursors/{reader}":        "worker read",
	"GET /v1/workers/{id}/wait":                    "worker wait",
	"GET /v1/workers/{id}/brief":                   "worker brief",

	"POST /v1/actions/{id}": "epic list",
	"GET /v1/actions":       "help",
	"GET /v1/state-owner":   "daemon status",
	"POST /v1/state-owner":  "group take-state",

	"POST /v1/agent-accounts/import": "agent account import",

	"GET /v1/prices":                    "agent prices ls",
	"GET /v1/prices/cards/{card}":       "agent prices show",
	"PUT /v1/prices/cards/{card}":       "agent prices set",
	"DELETE /v1/prices/cards/{card}":    "agent prices card rm",
	"GET /v1/agent-accounts/{id}/price": "agent account price",
	"PUT /v1/agent-accounts/{id}/price": "agent account price",

	"GET /v1/agent-secrets":                          "agent secret ls",
	"PUT /v1/agent-secrets/{scope}/{agent}/{key}":    "agent secret set",
	"DELETE /v1/agent-secrets/{scope}/{agent}/{key}": "agent secret rm",

	"GET /v1/agents":                     "agent ls",
	"GET /v1/agents/{name}":              "agent show",
	"PUT /v1/agents/{name}":              "agent set",
	"DELETE /v1/agents/{name}":           "agent rm",
	"POST /v1/agents/{name}/test":        "agent test",
	"GET /v1/agent-accounts/{id}":        "agent account show",
	"PUT /v1/agent-accounts/{id}":        "agent account set",
	"DELETE /v1/agent-accounts/{id}":     "agent account rm",
	"POST /v1/agent-accounts/{id}/check": "agent account check",

	"GET /v1/usage": "agent usage",

	"PUT /v1/ai/key": "ai key set",

	"GET /v1/approvals/settings": "approvals show",
	"PUT /v1/approvals/settings": "approvals set",
	"GET /v1/approvals/activity": "approvals recent",

	"GET /v1/arbor":               "arbor status",
	"PUT /v1/arbor/settings":      "arbor on",
	"POST /v1/arbor/sync":         "arbor sync",
	"GET /v1/reviews/{key}/links": "arbor link",

	"POST /v1/artifacts":                            "artifact new",
	"POST /v1/artifacts/put":                        "artifact put",
	"POST /v1/artifacts/{id}/snapshot":              "artifact snapshot",
	"GET /v1/artifacts":                             "artifact ls",
	"GET /v1/artifacts/{id}":                        "artifact ls",
	"POST /v1/artifacts/{id}/publish":               "artifact publish",
	"POST /v1/artifacts/move":                       "artifact move",
	"POST /v1/artifacts/{id}/link":                  "artifact link",
	"GET /v1/artifacts/pending":                     "artifact pending",
	"POST /v1/artifacts/pull":                       "artifact pull",
	"POST /v1/artifacts/{id}/export":                "artifact export",
	"POST /v1/artifacts/{id}/shared":                "artifact shared",
	"POST /v1/artifacts/{id}/shares":                "artifact share new",
	"GET /v1/artifacts/{id}/shares":                 "artifact share ls",
	"POST /v1/artifacts/{id}/shares/{share}/revoke": "artifact share revoke",
	"POST /v1/artifacts/{id}/tickets":               "artifact tickets",
	"GET /v1/artifacts/{id}/session":                "artifact session",
	"POST /v1/artifacts/{id}/session":               "artifact session",
	"GET /v1/artifacts/{id}/comments":               "artifact comment ls",
	"POST /v1/artifacts/{id}/comments":              "artifact comment add",
	"POST /v1/artifact-comments/{comment}/reply":    "artifact comment reply",
	"POST /v1/artifact-comments/{comment}/resolve":  "artifact comment resolve",
	"POST /v1/artifacts/{id}/feedback/wait":         "artifact feedback wait",
	"GET /v1/artifact-feedback":                     "artifact feedback show",
	"GET /v1/artifact-feedback/{batch}":             "artifact feedback show",
	"GET /v1/artifact-comments/{comment}/crop":      "artifact feedback show",
	"POST /v1/artifacts/{id}/systems":               "artifact system install",
	"GET /v1/artifact-settings":                     "artifact system default",
	"PUT /v1/artifact-settings":                     "artifact system default",

	"GET /v1/ci/stats": "ci stats",

	"POST /v1/group/leave": "client unpair",

	"GET /v1/runs":                           "conduct status",
	"GET /v1/runs/{id}":                      "conduct status",
	"POST /v1/runs":                          "conduct start",
	"POST /v1/runs/{id}/pause":               "conduct pause",
	"POST /v1/runs/{id}/resume":              "conduct resume",
	"POST /v1/runs/{id}/stop":                "conduct stop",
	"POST /v1/runs/{id}/next":                "conduct next",
	"PATCH /v1/runs/{id}/workers/{key}":      "conduct bind",
	"POST /v1/runs/{id}/workers/{key}/merge": "conduct merge",
	"POST /v1/runs/{id}/finish":              "conduct finish",
	// The fetch copies the branch of a ticket on another machine back before its merge.
	// `conduct merge` comes with OVERSIRE-1155: it copies the branch of a ticket on another machine back first.
	"POST /v1/conduct/fetch": "conduct merge",

	"GET /v1/vendor-data":          "data status",
	"POST /v1/vendor-data/refresh": "data refresh",

	"GET /v1/items/{key}/events": "events ls",
	"GET /v1/events/rows":        "events ls",
	"GET /v1/stream":             "events tail",

	"GET /v1/items/{key}/catch-up":          "item catch-up",
	"POST /v1/items/{key}/catch-up/recap":   "item catch-up",
	"POST /v1/items/{key}/catch-up/confirm": "item confirm",
	"POST /v1/items/{key}/seen":             "item seen",

	"GET /v1/item-images/{id}":    "item image",
	"PUT /v1/item-files/{sha256}": "item attach",
	"GET /v1/ci/digest":           "ci digest",

	"GET /v1/item-files/{id}": "item attachment get",

	"GET /v1/items/{key}/time":  "item time",
	"GET /v1/items/{key}/spans": "item time",

	"POST /v1/spans/ties":  "item time tie",
	"GET /v1/spans/untied": "item time untied",

	"GET /v1/agent-accounts":        "agent account limits",
	"POST /v1/agent-accounts/ack":   "agent account limits ack",
	"PUT /v1/agent-accounts/levels": "agent account limits levels",

	"GET /v1/logs":          "logs",
	"DELETE /v1/logs":       "logs clear",
	"PUT /v1/logs/settings": "logs level",

	"GET /v1/group/peers": "group peers",
	"POST /v1/group/ask":  "group ask",

	"GET /v1/needs":         "needs ls",
	"POST /v1/needs/snooze": "needs snooze",

	"GET /v1/notices":             "notice ls",
	"POST /v1/notices/{id}/press": "notice press",
	"POST /v1/notices/test":       "notice test",
	"GET /v1/status-light":        "light",
	"GET /v1/popover":             "popover",
	"POST /v1/open-in":            "open-in",

	"GET /v1/pace":          "pace",
	"PUT /v1/pace/settings": "pace set",
	"POST /v1/pace/gate":    "pace gate",
	"GET /v1/pace/wait":     "pace wait",

	"GET /v1/problems":               "problems",
	"POST /v1/problems/{id}/dismiss": "problems dismiss",

	"GET /v1/project-looks":          "project look",
	"GET /v1/projects/{key}/icon":    "project icon --out",
	"PUT /v1/projects/{key}/icon":    "project icon --set",
	"DELETE /v1/projects/{key}/icon": "project icon --clear",

	"GET /v1/reviews/{key}":                  "review show",
	"GET /v1/reviews/{key}/diff":             "review diff",
	"POST /v1/reviews/{key}/comments":        "review comment",
	"PATCH /v1/reviews/{key}/comments/{id}":  "review comment edit",
	"DELETE /v1/reviews/{key}/comments/{id}": "review comment rm",
	"POST /v1/reviews/{key}/submit":          "review submit",
	"POST /v1/reviews/{key}/fix":             "review fix",
	"DELETE /v1/reviews/{key}/approval":      "review unapprove",

	"POST /v1/reviews/backfill": "review backfill",

	"POST /v1/runbook-runs":                         "runbook start",
	"GET /v1/runbook-runs":                          "runbook runs",
	"GET /v1/runbook-runs/{id}":                     "runbook runs",
	"POST /v1/runbook-runs/{id}/approve":            "runbook approve",
	"POST /v1/runbook-runs/{id}/pause":              "runbook pause",
	"POST /v1/runbook-runs/{id}/resume":             "runbook resume",
	"POST /v1/runbook-runs/{id}/stop":               "runbook stop",
	"POST /v1/runbook-runs/{id}/steps/{step}/retry": "runbook retry",
	"POST /v1/runbook-runs/{id}/steps/{step}/skip":  "runbook skip",
	"PATCH /v1/runbook-runs/{id}/steps/{step}":      "runbook step",

	"GET /v1/runtimes":                            "runtime ls",
	"POST /v1/runtimes/{id}/retry":                "runtime retry",
	"GET /v1/repos":                               "runtime repos",
	"GET /v1/agents/{agent}/models":               "runtime models",
	"GET /v1/runtimes/{id}/agents":                "runtime agents",
	"GET /v1/runtimes/{id}/agents/{agent}/models": "runtime models",
	"GET /v1/workspaces":                          "workspace ls",
	"DELETE /v1/workspaces/{id}":                  "workspace rm",

	"GET /v1/sessions":                "session ls",
	"GET /v1/sessions/{id}":           "session show",
	"POST /v1/sessions/{id}/ask":      "session ask",
	"POST /v1/sessions/{id}/handover": "session handover",
	// The daemon action session.reveal does the same as this route.
	"POST /v1/reveal":                          "session reveal",
	"GET /v1/sessions/{id}/stream":             "session watch",
	"GET /v1/sessions/{id}/turns":              "session turns",
	"POST /v1/runner-sessions/{id}/permission": "session answer",
	"POST /v1/runner-sessions/{id}/answer":     "session answer",
	"GET /v1/questions":                        "question ls",
	"POST /v1/questions/{id}/answer":           "question answer",
	"GET /v1/questions/{id}/given":             "question show",
	"POST /v1/questions/{id}/hold":             "question hold",
	"POST /v1/questions/{id}/dismiss":          "question dismiss",
	"PUT /v1/sessions/{id}/keep-going":         "session keep-going",
	"POST /v1/sessions/{id}/resume":            "session resume",
	"GET /v1/sessions/{id}/summary":            "session summary",
	"POST /v1/sessions/{id}/summary":           "session summary",
	"POST /v1/sessions/{id}/about":             "session about",
	"PUT /v1/session-accounts/{session}":       "session account",
	"GET /v1/session-accounts/{session}":       "session account",

	"POST /v1/snaps/shots":                  "snap add",
	"GET /v1/snaps":                         "snap ls",
	"GET /v1/snaps/{id}":                    "snap show",
	"GET /v1/snaps/{id}/shots/{shot}/image": "snap export",
	"PUT /v1/snaps/{id}":                    "snap set",
	"DELETE /v1/snaps/{id}":                 "snap rm",
	"POST /v1/snaps/{id}/send":              "snap send",

	"GET /v1/health": "daemon status",

	"PUT /v1/test-maps":           "testmap set",
	"GET /v1/test-maps/history":   "testmap history",
	"GET /v1/test-maps/revision":  "testmap show --revision",
	"GET /v1/test-maps/outline":   "testmap outline",
	"POST /v1/test-maps/restore":  "testmap restore",
	"POST /v1/test-maps/proposal": "testmap propose",
	"POST /v1/test-maps/decide":   "testmap decide",
	"POST /v1/test-maps/ask":      "testmap ask",

	"GET /v1/verify/stats": "verify stats",

	"POST /v1/web/codes":       "web pair",
	"GET /v1/web/devices":      "web ls",
	"PUT /v1/web/devices/{id}": "web access",
	"GET /v1/web/https":        "web https",
	"PUT /v1/web/https":        "web https",

	"GET /v1/traces/{trace}": "why",

	"POST /v1/runs/{id}/workers/{key}/report": "worker done",
	"POST /v1/conduct/remote-workers":         "worker start",

	"GET /v1/worktrees":         "worktree ls",
	"GET /v1/worktree-bindings": "worktree bindings",
}

// internalRoutes gives the reason of a route that no human or agent runs: it is a protocol of the app, the daemons or the hub.
var internalRoutes = map[string]string{
	"GET /v1/connect":                              "the shim keeps a WebSocket here",
	"POST /v1/web-reports":                         "a page of the browser reports its own failure",
	"GET /v1/events":                               "the app pulls the event log page and acks it",
	"POST /v1/ack":                                 "the app pulls the event log page and acks it",
	"POST /v1/hooks/{harness}":                     "the ingest of the hooks of the agent CLIs (`oversire hook` posts it)",
	"POST /v1/agent-secrets/resolve":               "the daemon resolves the env of a session start",
	"POST /v1/app-calls":                           "the routes of an older oversire: they answer with an error",
	"PUT /v1/app/settings":                         "the routes of an older oversire: they answer with an error",
	"GET /v1/vendor-accounts":                      "a move of home: the new home copies the accounts of the old home",
	"PUT /v1/worktree-bindings":                    "the home daemon sends its worktree bindings to each member (`oversire item bind` sets one)",
	"POST /v1/events/links":                        "the app sends the item links",
	"POST /v1/usage/rows":                          "the outbox of a member daemon sends its usage rows to home",
	"GET /v1/usage/rows":                           "a new home copies the usage rows of the old home",
	"POST /v1/spans/rows":                          "the outbox of a member daemon sends its spans to home",
	"GET /v1/spans/rows":                           "a new home copies the spans of the old home",
	"POST /v1/spans":                               "an oversire command reports its own wait",
	"GET /v1/group/requests/{id}":                  groupProtocol,
	"POST /v1/group/requests":                      groupProtocol,
	"POST /v1/group/join":                          groupProtocol,
	"POST /v1/group/offer":                         groupProtocol,
	"POST /v1/group/poke":                          groupProtocol,
	"POST /v1/group/rekey":                         groupProtocol,
	"POST /v1/group/renew":                         groupProtocol,
	"POST /v1/group/devices":                       groupProtocol,
	"POST /v1/group/take-home":                     groupProtocol,
	"POST /v1/leases/{name}":                       "the automation lease of the app on the home machine",
	"DELETE /v1/leases/{name}":                     "the automation lease of the app on the home machine",
	"POST /v1/member-calls":                        "an app from before the shim gets the text that tells to update it",
	"GET /v1/mirror":                               mirrorProtocol,
	"GET /v1/mirror/docs":                          mirrorProtocol,
	"GET /v1/mirror/index":                         mirrorProtocol,
	"POST /v1/orders":                              "the work orders of the app (`oversire ticket stop` uses them)",
	"GET /v1/orders/{id}":                          "the work orders of the app (`oversire ticket stop` uses them)",
	"PUT /v1/reviews/{key}/viewed":                 "the UI state of the diff page",
	"POST /v1/files":                               "the attachment files of a session prompt",
	"GET /v1/store/ops":                            "the home store sync between the machines",
	"POST /v1/store/ops":                           "the home store sync between the machines",
	"PUT /v1/test-maps/graph":                      testMapProtocol,
	"PUT /v1/test-maps/unmapped":                   testMapProtocol,
	"POST /v1/test-maps/suspects":                  testMapProtocol,
	"GET /v1/test-maps/export":                     testMapProtocol,
	"POST /v1/conduct/workers":                     conductProtocol,
	"GET /v1/conduct/git/{run}/{path...}":          conductProtocol,
	"POST /v1/conduct/git/{run}/{path...}":         conductProtocol,
	"DELETE /v1/verify/runs/{id}/waiters/{waiter}": verifyProtocol,
	"POST /v1/verify/statuses":                     verifyProtocol,
	"GET /v1/verify/git/{path...}":                 verifyProtocol,
	"POST /v1/verify/git/{path...}":                verifyProtocol,
	"POST /v1/verify/remote":                       verifyProtocol,
	"PUT /v1/verify/remote/{id}/files":             verifyProtocol,
	"POST /v1/verify/remote/{id}/cancel":           verifyProtocol,
	"POST /v1/verify/ledger/claim":                 verifyProtocol,
	"PUT /v1/verify/ledger/runs/{id}":              verifyProtocol,
	"GET /v1/verify/ledger/runs/{id}":              verifyProtocol,
	"GET /v1/verify/ledger/runs":                   verifyProtocol,
	"POST /v1/verify/unit-passes":                  verifyProtocol,
	"POST /v1/verify/unit-passes/query":            verifyProtocol,
	"POST /v1/verify/findings/ai":                  verifyProtocol,

	"GET /v1/actions/{id}": "a browser runs a read with it; each action has its command",
	"POST /v1/mcp":         "a protocol for AI clients; each operation has its command",

	"GET /v1/artifact-targets": "the app pushes the project targets",
	"PUT /v1/artifact-targets": "the app pushes the project targets",

	"GET /v1/tickets/export":      "a new home copies the tickets of the old home",
	"GET /v1/tickets/files/{sha}": "a new home copies the files of the tickets of the old home",

	"PUT /v1/cloud/account": "hand-over of the app",

	"GET /v1/automations/memory": "a new home copies the memory of the automations of the old home",

	"POST /v1/agent-accounts/report": "the daemons send their agent account rows to home",
	"POST /v1/agent-accounts/read":   "home asks a member to read its agent accounts for a refresh",

	"POST /v1/handoff":     "the shim gives a text to the page that it opens",
	"GET /v1/handoff/{id}": "the page that the shim opens reads its text one time",

	"POST /v1/alerts/link": "protocol: the app gives the home daemon a pairing code of the cloud",

	"GET /v1/settings": "a new home copies the settings of the old home",

	"GET /v1/web/session":    browserProtocol,
	"DELETE /v1/web/session": browserProtocol,
	"POST /v1/web/pair":      browserProtocol,
}

// internalCommands gives the reason of a hidden command: the program runs it as a child process.
var internalCommands = map[string]string{
	"arbor worker": "the Arbor hub of the daemon starts it as a child process for each workspace; no human or agent runs it",
}

var routeRE = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /v1/\S*$`)

// moduleRoot is the root of the Go module, from cmd/oversire.
const moduleRoot = "../.."

// goLiterals gives the string literals of the non-test files of the module. It skips contract/ and
// internal/server/webrights.go, whose lists name routes but define none.
func goLiterals(t *testing.T) map[string]bool {
	t.Helper()
	lits := map[string]bool{}
	err := filepath.WalkDir(moduleRoot, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(moduleRoot, p)
		if e.IsDir() {
			if rel == "contract" || (rel != "." && strings.HasPrefix(e.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || rel == filepath.Join("internal", "server", "webrights.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if b, ok := n.(*ast.BasicLit); ok && b.Kind == token.STRING {
				if s, err := strconv.Unquote(b.Value); err == nil {
					lits[s] = true
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return lits
}

// usageCovers tells if the main usage text names the command. The words of the command must stand
// in the part of a usage line before its description, for example "group approve" in
// "oversire group invite | requests | approve <id> | deny <id>".
func usageCovers(cmd string) bool {
	words := strings.Fields(cmd)
	if len(words) == 0 {
		return false
	}
	for _, line := range strings.Split(usageText(), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "oversire "+words[0])
		if !ok || (rest != "" && rest[0] != ' ') {
			continue
		}
		if i := strings.Index(rest, "  "); i >= 0 {
			rest = rest[:i]
		}
		toks := strings.FieldsFunc(rest, func(r rune) bool { return r == ' ' || r == '|' })
		found := true
		for _, w := range words[1:] {
			if !slices.Contains(toks, w) {
				found = false
			}
		}
		if found {
			return true
		}
	}
	return false
}

func TestRouteParity(t *testing.T) {
	code := map[string]bool{}
	for s := range goLiterals(t) {
		if routeRE.MatchString(s) {
			code[s] = true
		}
	}
	if len(code) < 150 {
		t.Fatalf("only %d routes found. The collector is broken.", len(code))
	}
	for r := range code {
		_, a := routeCovers[r]
		_, b := internalRoutes[r]
		switch {
		case !a && !b:
			t.Errorf("%s has no command and no reason. Add a command and a row in routeCovers, or a row with a reason in internalRoutes.", r)
		case a && b:
			t.Errorf("%s is in routeCovers and in internalRoutes", r)
		}
	}
	for r, cmd := range routeCovers {
		if !code[r] {
			t.Errorf("routeCovers names %s, which the code does not have", r)
		}
		if !usageCovers(cmd) {
			t.Errorf("routeCovers: %s -> %q is not in the usage text", r, cmd)
		}
	}
	for r, why := range internalRoutes {
		if !code[r] {
			t.Errorf("internalRoutes names %s, which the code does not have", r)
		}
		if strings.TrimSpace(why) == "" {
			t.Errorf("internalRoutes: %s has no reason", r)
		}
	}
}

// TestInternalCommands checks that each hidden command has a reason and no usage line.
func TestInternalCommands(t *testing.T) {
	for cmd, why := range internalCommands {
		if strings.TrimSpace(why) == "" {
			t.Errorf("internalCommands: %s has no reason", cmd)
		}
		if usageCovers(cmd) {
			t.Errorf("internalCommands: %s is in the usage text", cmd)
		}
	}
}

// TestUsageKeepsGolden checks that each line of testdata/usage.golden is still in the usage text, in the same order.
// A family sub-item adds lines freely. A changed line needs a change of the golden file in the same commit.
func TestUsageKeepsGolden(t *testing.T) {
	f, err := os.Open("testdata/usage.golden")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	have := strings.Split(usageText(), "\n")
	i := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		for i < len(have) && have[i] != sc.Text() {
			i++
		}
		if i == len(have) {
			t.Fatalf("the usage text lost or moved the line %q (change testdata/usage.golden when this is on purpose)", sc.Text())
		}
		i++
	}
}

func TestFamilyUsageNamesTheFamily(t *testing.T) {
	for _, f := range families() {
		if f.usage == "" {
			continue
		}
		ok := false
		for _, line := range strings.Split(f.usage, "\n") {
			if strings.HasPrefix(line, "  oversire "+f.name+" ") || line == "  oversire "+f.name {
				ok = true
			}
		}
		if !ok {
			t.Errorf("the usage of the family %s has no line for %q", f.name, "oversire "+f.name)
		}
		if !strings.HasSuffix(f.usage, "\n") {
			t.Errorf("the usage of the family %s does not end with a new line", f.name)
		}
		if !strings.Contains(usageText(), f.usage) {
			t.Errorf("the usage text does not have the lines of the family %s", f.name)
		}
	}
}

func TestFamilyDispatch(t *testing.T) {
	var nilRun []string
	names, orders := map[string]bool{}, map[int]string{}
	for _, f := range families() {
		if names[f.name] {
			t.Errorf("the family %s is in the list twice", f.name)
		}
		if other, ok := orders[f.order]; ok {
			t.Errorf("the families %s and %s have the order %d", other, f.name, f.order)
		}
		names[f.name], orders[f.order] = true, f.name
		if f.run == nil {
			nilRun = append(nilRun, f.name)
		}
	}
	slices.Sort(nilRun)
	if want := []string{"digest", "ticket", "visor"}; !slices.Equal(nilRun, want) {
		t.Errorf("families with no run: %v, want %v (main() runs these before dispatch)", nilRun, want)
	}

	// The words after the family name go to run.
	c, _, _ := testCLI(t, "")
	if err := c.dispatch(context.Background(), []string{"events", "ls", "--limit", "zz"}); err == nil || !strings.Contains(err.Error(), `invalid value "zz" for flag -limit`) {
		t.Errorf("dispatch: %v", err)
	}
	if err := c.dispatch(context.Background(), []string{"zz-nothing"}); err == nil || !strings.Contains(err.Error(), `unknown command "zz-nothing"`) {
		t.Errorf("unknown command: %v", err)
	}
}
