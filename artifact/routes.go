package artifact

import (
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Routes gives the /v1 routes of the artifacts. The put and pull routes read a folder of the
// machine of the daemon and the pending route reads the offers of this Mac, so they are
// HostOnly; the other routes are Member, and link takes a paired CLI too (LoopbackOnly). The
// export route answers the file of an export of a version or of the draft.
func (s *Service) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/artifacts", Access: server.HostOnly, Handle: s.newRoute},
		{Pattern: "POST /v1/artifacts/put", Access: server.HostOnly, Handle: s.putRoute},
		{Pattern: "GET /v1/artifacts", Access: server.Member, Handle: s.listRoute},
		{Pattern: "GET /v1/artifacts/{id}", Access: server.Member, Handle: s.detailRoute},
		{Pattern: "POST /v1/artifacts/{id}/publish", Access: server.Member, Handle: s.publishRoute},
		{Pattern: "POST /v1/artifacts/{id}/export", Access: server.Member, Handle: s.exportRoute},
		{Pattern: "POST /v1/artifacts/{id}/shares", Access: server.Member, Handle: s.shareNewRoute},
		{Pattern: "GET /v1/artifacts/{id}/shares", Access: server.Member, Handle: s.sharesRoute},
		{Pattern: "POST /v1/artifacts/{id}/shares/{share}/revoke", Access: server.Member, Handle: s.shareRevokeRoute},
		{Pattern: "POST /v1/artifacts/move", Access: server.Member, Handle: s.moveRoute},
		{Pattern: "POST /v1/artifacts/{id}/link", Access: server.LoopbackOnly, Handle: s.linkRoute},
		{Pattern: "GET /v1/artifacts/pending", Access: server.HostOnly, Handle: s.pendingRoute},
		{Pattern: "POST /v1/artifacts/pull", Access: server.HostOnly, Handle: s.pullRoute},
		{Pattern: "POST /v1/artifacts/{id}/shared", Access: server.Member, Handle: s.sharedRoute},
		{Pattern: "POST /v1/artifacts/{id}/tickets", Access: server.Member, Handle: s.ticketsRoute},
		{Pattern: "POST /v1/artifacts/{id}/systems", Access: server.HostOnly, Handle: s.installRoute},
		{Pattern: "GET /v1/artifact-settings", Access: server.Member, Handle: s.settingsGet},
		{Pattern: "PUT /v1/artifact-settings", Access: server.Member, Handle: s.settingsPut},
		{Pattern: "GET /v1/artifact-targets", Access: server.Member, Handle: s.targetsGet},
		{Pattern: "PUT /v1/artifact-targets", Access: server.Member, Handle: s.targetsPut},
	}
}

const maxPutBody = 16 << 10

func (s *Service) newRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactNew
	if !server.Decode(w, r, maxPutBody, "artifact new", &in) {
		return
	}
	in.Agent = r.Header.Get(server.AgentHeader)
	out, err := s.New(r.Context(), in)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusCreated, out)
}

func (s *Service) putRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactPut
	if !server.Decode(w, r, maxPutBody, "artifact put", &in) {
		return
	}
	ans, err := s.Put(r.Context(), in)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}

func (s *Service) listRoute(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			server.Fail(w, server.Refuse(server.Invalid, "The limit %q is not a number from 1 to 500.", raw))
			return
		}
		limit = n
	}
	ticket := q.Get("ticket")
	if ticket == "" {
		ticket = q.Get("item")
	}
	kind := q.Get("kind")
	if kind != "" && !slices.Contains(wire.ArtifactKinds, kind) {
		server.Fail(w, server.Refuse(server.Invalid, "The kind %q is not one of %s.", kind, strings.Join(wire.ArtifactKinds, ", ")))
		return
	}
	server.WriteJSON(w, http.StatusOK, s.List(Filter{
		Ticket:  ticket,
		Project: q.Get("project"),
		State:   wire.ArtifactCopyState(q.Get("state")),
		Kind:    kind,
		Limit:   limit,
	}))
}

func (s *Service) installRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactInstall
	if !server.Decode(w, r, maxPutBody, "artifact install", &in) {
		return
	}
	row, err := s.Install(r.Context(), r.PathValue("id"), in, r.Header.Get(server.AgentHeader))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, row)
}

func (s *Service) settingsGet(w http.ResponseWriter, _ *http.Request) {
	server.WriteJSON(w, http.StatusOK, s.Settings())
}

func (s *Service) settingsPut(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactSettings
	if !server.Decode(w, r, maxPutBody, "artifact settings", &in) {
		return
	}
	out, err := s.SetSettings(r.Context(), in, r.Header.Get(server.AgentHeader))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) detailRoute(w http.ResponseWriter, r *http.Request) {
	d, err := s.Detail(r.PathValue("id"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, d)
}

func (s *Service) publishRoute(w http.ResponseWriter, r *http.Request) {
	ans, err := s.Publish(r.Context(), r.PathValue("id"), r.Header.Get(server.AgentHeader))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}

func (s *Service) moveRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactMove
	if !server.Decode(w, r, maxPutBody, "artifact move", &in) {
		return
	}
	ans, err := s.Move(r.Context(), in, r.Header.Get(server.AgentHeader))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}

func (s *Service) linkRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactLink
	if !server.Decode(w, r, maxPutBody, "artifact link", &in) {
		return
	}
	ans, err := s.Link(r.Context(), r.PathValue("id"), in, r.Header.Get(server.AgentHeader))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}

func (s *Service) pendingRoute(w http.ResponseWriter, r *http.Request) {
	server.WriteJSON(w, http.StatusOK, s.Pending(r.URL.Query().Get("session")))
}

func (s *Service) pullRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactPull
	if !server.Decode(w, r, maxPutBody, "artifact pull", &in) {
		return
	}
	ans, err := s.Pull(r.Context(), in)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}

func (s *Service) sharedRoute(w http.ResponseWriter, r *http.Request) {
	row, err := s.Shared(r.PathValue("id"), r.Header.Get(server.AgentHeader))
	if err != nil {
		if errors.Is(err, errAgentShare) {
			server.WriteError(w, http.StatusForbidden, err.Error())
			return
		}
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, row)
}

func (s *Service) ticketsRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactTickets
	if !server.Decode(w, r, maxPutBody, "artifact tickets", &in) {
		return
	}
	row, err := s.SetTickets(r.Context(), r.PathValue("id"), in, r.Header.Get(server.AgentHeader))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, row)
}

func (s *Service) targetsGet(w http.ResponseWriter, _ *http.Request) {
	server.WriteJSON(w, http.StatusOK, s.Targets())
}

func (s *Service) targetsPut(w http.ResponseWriter, r *http.Request) {
	if c, ok := server.CallerFrom(r.Context()); ok && (c.IsDaemon() || c.IsCLI()) {
		server.WriteError(w, http.StatusForbidden, "only an app sets the targets")
		return
	}
	var t wire.ArtifactTargets
	if !server.Decode(w, r, maxPutBody, "artifact targets", &t) {
		return
	}
	if err := s.SetTargets(t); err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, s.Targets())
}

// Web gives the public handler of the artifacts: the stable link of each artifact, its export
// route, the share calls of its owner page, the share links of a share reader, and the page
// host of the library for /a/, /_t/, /h/ and the bridge routes.
func (s *Service) Web() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /artifacts/{token}", s.stableRoute)
	mux.HandleFunc("GET /artifacts/{token}/v/{n}", s.versionRoute)
	mux.HandleFunc("GET /artifacts/{token}/live", s.liveRoute)
	mux.HandleFunc("GET /artifacts/{token}/export", s.webExportRoute)
	mux.HandleFunc("GET /artifacts/{token}/state", s.stateRoute)
	mux.HandleFunc("GET /artifacts/{token}/events", s.eventsRoute)
	mux.HandleFunc("GET /artifacts/{token}/shares", s.webSharesRoute)
	mux.HandleFunc("POST /artifacts/{token}/shares", s.webShareNewRoute)
	mux.HandleFunc("POST /artifacts/{token}/shares/{share}/revoke", s.webShareRevokeRoute)
	mux.HandleFunc("GET /share/{token}", s.shareRoute)
	mux.HandleFunc("GET /share/{token}/export", s.shareExportRoute)
	mux.Handle("/", s.host.Handler())
	return mux
}

// servePage serves the host page of a version in place: the address bar keeps the stable link,
// and each load makes a new page key of DefaultLinkTTL. n 0 means the latest version. live
// names the draft: its header says Live, it loads again from the SSE route, and its Export
// control takes the draft folder. The header also gets the number of saved versions, the state
// and the export route with the formats of the bundle. viewer is "owner" for the pages of the
// owner, or the share viewer of a share link (OVERSIRE-1005): a share page has no Share
// control, and its export route is under /share/.
func (s *Service) servePage(w http.ResponseWriter, r *http.Request, rec Record, n int, live bool, viewer string) error {
	id, state, reload := rec.ID, artifacts.HostSaved, ""
	export := &artifacts.HostExport{URL: "/artifacts/" + rec.LinkToken + "/export?v=" + strconv.Itoa(n)}
	if live {
		id, state, reload = rec.ID+DraftSuffix, artifacts.HostLive, "/artifacts/"+rec.LinkToken+"/events"
		export.URL = "/artifacts/" + rec.LinkToken + "/export?draft=1"
	} else if n == 0 {
		n = latestVersion(rec)
		export.URL = "/artifacts/" + rec.LinkToken + "/export?v=" + strconv.Itoa(n)
	}
	owner := viewer == "owner"
	if shareID, ok := strings.CutPrefix(viewer, "share:"); ok {
		// The export of a share page goes through the share link, not the owner link.
		if share, ok := s.shares.ByID(shareID); ok {
			export.URL = "/share/" + share.Token + "/export?v=" + strconv.Itoa(n)
		}
	}
	if fsys := s.bundleFS(rec, n, live); fsys != nil {
		export.Formats, _ = s.formatsOf(r.Context(), fsys)
	}
	l, err := s.host.Link(r.Context(), id, n, viewer, artifacts.DefaultLinkTTL)
	if err != nil {
		return err
	}
	cap := strings.TrimSuffix(strings.TrimPrefix(l.HostURL, "/h/"), "/")
	// A reload makes a new cap, so no cache may keep the page of an old cap.
	w.Header().Set("Cache-Control", "no-store")
	opts := artifacts.HostPageOptions{Bridge: "/bridge", Reload: reload, State: state, Of: len(rec.Versions), Export: export}
	if owner {
		// The owner page gets the Share popover: the scopes of the daemon and the share calls.
		opts.Share = &artifacts.HostShare{URL: "/artifacts/" + rec.LinkToken + "/shares", Version: n, Scopes: s.hostScopes()}
		opts.Switch = s.switchOf(rec, live)
	}
	return s.host.ServeHost(w, r, cap, opts)
}

// switchOf gives the target of the Live control of an owner page: the live draft from a saved
// version, the stable link from the draft. Empty hides the control when the target cannot show.
func (s *Service) switchOf(rec Record, live bool) string {
	stable := "/artifacts/" + rec.LinkToken
	if live {
		// With no saved version, the stable link goes back to the draft.
		if len(rec.Versions) == 0 {
			return ""
		}
		return stable
	}
	if _, err := os.Stat(s.draftDir(rec.ID)); err != nil {
		return ""
	}
	return stable + "/live"
}

// stableRoute serves the host page of the latest version in place. A record with no version
// keeps the redirect to its live draft.
func (s *Service) stableRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	if len(rec.Versions) == 0 {
		// A new artifact has no version yet: its stable link shows the draft while it grows.
		http.Redirect(w, r, "/artifacts/"+token+"/live", http.StatusSeeOther)
		return
	}
	if err := s.servePage(w, r, rec, 0, false, "owner"); err != nil {
		http.NotFound(w, r)
	}
}

// versionRoute serves the host page of version n of an artifact in place.
func (s *Service) versionRoute(w http.ResponseWriter, r *http.Request) {
	token, raw := r.PathValue("token"), r.PathValue("n")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || !hasVersion(rec, n) {
		http.NotFound(w, r)
		return
	}
	if err := s.servePage(w, r, rec, n, false, "owner"); err != nil {
		http.NotFound(w, r)
	}
}

func hasVersion(rec Record, n int) bool {
	for _, v := range rec.Versions {
		if v.N == n {
			return true
		}
	}
	return false
}
