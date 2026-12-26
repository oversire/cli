package artifact

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Routes holds the HTTP handlers of the artifacts. It uses only the exported methods of Service.
type Routes struct{ s *Service }

// NewRoutes makes the handlers of s.
func NewRoutes(s *Service) *Routes { return &Routes{s: s} }

// Routes gives the /v1 routes of the artifacts. The put and pull routes read a folder of the
// machine of the daemon and the pending route reads the offers of this Mac, so they are
// HostOnly; the other routes are Member, and link takes a paired CLI too (LoopbackOnly). The
// export route answers the file of an export of a version or of the draft. A route with onMember
// takes ?machine=<member> for an artifact of that member.
func (s *Service) Routes() []server.Route {
	h := NewRoutes(s)
	return []server.Route{
		{Pattern: "POST /v1/artifacts", Access: server.HostOnly, Handle: s.newRoute},
		{Pattern: "POST /v1/artifacts/put", Access: server.HostOnly, Handle: s.putRoute},
		{Pattern: "GET /v1/artifacts", Access: server.Member, Handle: s.listRoute},
		{Pattern: "GET /v1/artifacts/{id}", Access: server.Member, Handle: s.onMember(s.detailRoute)},
		{Pattern: "POST /v1/artifacts/{id}/publish", Access: server.Member, Handle: s.onMember(s.publishRoute)},
		{Pattern: "POST /v1/artifacts/{id}/snapshot", Access: server.Member, Handle: s.snapshotRoute},
		{Pattern: "GET /v1/artifacts/{id}/comments", Access: server.Member, Handle: h.commentsRoute},
		{Pattern: "POST /v1/artifacts/{id}/comments", Access: server.Member, Handle: h.commentNewRoute},
		{Pattern: "POST /v1/artifact-comments/{comment}/reply", Access: server.Member, Handle: h.commentReplyRoute},
		{Pattern: "POST /v1/artifact-comments/{comment}/resolve", Access: server.Member,
			Handle: server.HumanOnly("only a person resolves a comment", h.commentResolveRoute)},
		{Pattern: "GET /v1/artifact-comments/{comment}/crop", Access: server.Member, Handle: h.cropRoute},
		{Pattern: "POST /v1/artifacts/{id}/export", Access: server.Member, Handle: s.exportRoute},
		{Pattern: "POST /v1/artifacts/{id}/shares", Access: server.Member, Handle: s.onMember(h.shareNewRoute)},
		{Pattern: "GET /v1/artifacts/{id}/shares", Access: server.Member, Handle: s.onMember(h.sharesRoute)},
		{Pattern: "POST /v1/artifacts/{id}/shares/{share}/revoke", Access: server.Member, Handle: s.onMember(h.shareRevokeRoute)},
		{Pattern: "POST /v1/artifacts/move", Access: server.Member, Handle: s.onMember(s.moveRoute)},
		{Pattern: "POST /v1/artifacts/{id}/link", Access: server.LoopbackOnly, Handle: s.linkRoute},
		{Pattern: "GET /v1/artifacts/pending", Access: server.HostOnly, Handle: s.pendingRoute},
		{Pattern: "POST /v1/artifacts/pull", Access: server.HostOnly, Handle: s.pullRoute},
		{Pattern: "POST /v1/artifacts/{id}/shared", Access: server.Member, Handle: s.onMember(s.sharedRoute)},
		{Pattern: "POST /v1/artifacts/{id}/tickets", Access: server.Member, Handle: s.ticketsRoute},
		{Pattern: "GET /v1/artifacts/{id}/session", Access: server.Member, Handle: s.onMember(s.sessionRoute)},
		{Pattern: "POST /v1/artifacts/{id}/session", Access: server.Member, Handle: s.onMember(s.setSessionRoute)},
		{Pattern: "POST /v1/artifacts/{id}/systems", Access: server.HostOnly, Handle: s.installRoute},
		{Pattern: "GET /v1/artifact-settings", Access: server.Member, Handle: s.settingsGet},
		{Pattern: "PUT /v1/artifact-settings", Access: server.Member, Handle: s.settingsPut},
		{Pattern: "GET /v1/artifact-targets", Access: server.Member, Handle: s.targetsGet},
		{Pattern: "PUT /v1/artifact-targets", Access: server.Member, Handle: server.RefuseDaemonUnlessHome(s.home, targetsRefusal, s.targetsPut)},
		{Pattern: "POST /v1/artifacts/{id}/feedback/wait", Access: server.LoopbackOnly, Handle: s.feedbackWaitRoute},
		{Pattern: "GET /v1/artifact-feedback", Access: server.LoopbackOnly, Handle: s.feedbackOpenRoute},
		{Pattern: "GET /v1/artifact-feedback/{batch}", Access: server.LoopbackOnly, Handle: s.feedbackShowRoute},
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
			server.Fail(w, app.Refuse(app.Invalid, "The limit %q is not a number from 1 to 500.", raw))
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
		server.Fail(w, app.Refuse(app.Invalid, "The kind %q is not one of %s.", kind, strings.Join(wire.ArtifactKinds, ", ")))
		return
	}
	page := s.List(Filter{
		Ticket:  ticket,
		Project: q.Get("project"),
		State:   wire.ArtifactCopyState(q.Get("state")),
		Kind:    kind,
		Limit:   limit,
	})
	// Only the home lists the members. A member ignores all.
	if home := s.home(); q.Get("all") == "1" && s.group != nil && (home == "" || home == s.machine) {
		page = s.listAll(r.Context(), page, q, limit)
	}
	server.WriteJSON(w, http.StatusOK, page)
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

// snapshotRoute answers POST /v1/artifacts/{id}/snapshot: the draft of the artifact as a new
// version with the label snapshot. The actor is an agent when the request has the agent header,
// else a person.
func (s *Service) snapshotRoute(w http.ResponseWriter, r *http.Request) {
	ans, err := s.snapshot(r.Context(), r.PathValue("id"), exportActor(r, s.machine))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}

// webSnapshotRoute answers POST /artifacts/{token}/snapshot from the owner page, where comment
// mode freezes the view on a version. The link token is the right to save, as it is the right
// to see the page. The person of the browser is the actor. An error is {error: {code, message}}.
func (s *Service) webSnapshotRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := s.book.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	var in struct{}
	if !server.Decode(w, r, maxPutBody, "artifact snapshot: ", &in) {
		return
	}
	ans, err := s.snapshot(r.Context(), rec.ID, Actor{Type: wire.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebShareError(w, err)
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

// sessionRoute answers GET /v1/artifacts/{id}/session: the link of the artifact, the links
// before it and the sessions that a person can pick.
func (s *Service) sessionRoute(w http.ResponseWriter, r *http.Request) {
	page, err := s.pageOf(r.PathValue("id"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// setSessionRoute answers POST /v1/artifacts/{id}/session. The actor is the agent of the agent
// header, else a person. The cause is here for the session of the caller, clear for a clear, app
// for the app, and set for the rest.
func (s *Service) setSessionRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactSessionSet
	if !server.Decode(w, r, maxPutBody, "artifact session: ", &in) {
		return
	}
	a := exportActor(r, s.machine)
	cause := "set"
	switch {
	case in.Here != nil:
		cause = "here"
	case strings.HasPrefix(a.Via, "app@"):
		cause = "app"
	}
	page, err := s.setLink(r.Context(), r.PathValue("id"), in, a, cause)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

func (s *Service) targetsGet(w http.ResponseWriter, _ *http.Request) {
	server.WriteJSON(w, http.StatusOK, s.Targets())
}

// The home daemon sends the targets of its settings. An app before OVERSIRE-1253 sends its own.
const targetsRefusal = "only an app or the home sets the targets"

func (s *Service) targetsPut(w http.ResponseWriter, r *http.Request) {
	if c, ok := server.CallerFrom(r.Context()); ok && c.IsCLI() {
		server.WriteError(w, http.StatusForbidden, targetsRefusal)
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
// route, the share, snapshot, session and comment calls of its owner page, the reports of the
// anchors of its comments, the crops of its comments, the copies of the DOM for the crops, the
// share links of a share reader, and the page host of the library for /a/, /_t/, /h/ and the
// bridge routes.
func (s *Service) Web() http.Handler {
	h := NewRoutes(s)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /artifacts/{token}", h.stableRoute)
	mux.HandleFunc("GET /artifacts/{token}/v/{n}", h.versionRoute)
	mux.HandleFunc("GET /artifacts/{token}/live", h.liveRoute)
	mux.HandleFunc("GET /artifacts/{token}/export", s.webExportRoute)
	mux.HandleFunc("GET /artifacts/{token}/state", h.stateRoute)
	mux.HandleFunc("GET /artifacts/{token}/events", h.eventsRoute)
	mux.HandleFunc("GET /artifacts/{token}/shares", h.webSharesRoute)
	mux.HandleFunc("POST /artifacts/{token}/shares", h.webShareNewRoute)
	mux.HandleFunc("POST /artifacts/{token}/shares/{share}/revoke", h.webShareRevokeRoute)
	mux.HandleFunc("POST /artifacts/{token}/snapshot", s.webSnapshotRoute)
	mux.HandleFunc("GET /artifacts/{token}/session", s.webSessionRoute)
	mux.HandleFunc("GET /artifacts/{token}/session/sessions", s.webSessionsRoute)
	mux.HandleFunc("POST /artifacts/{token}/session", s.webSetSessionRoute)
	mux.HandleFunc("GET /artifacts/{token}/comments", h.webCommentsRoute)
	mux.HandleFunc("GET /artifacts/{token}/comments/stream", h.webCommentStreamRoute)
	mux.HandleFunc("POST /artifacts/{token}/comments", h.webCommentNewRoute)
	mux.HandleFunc("POST /artifacts/{token}/comments/submit", h.webCommentSubmitRoute)
	mux.HandleFunc("POST /artifacts/{token}/comments/anchored", h.webCommentAnchoredRoute)
	mux.HandleFunc("POST /artifacts/{token}/comments/{comment}/edit", h.webCommentRoute)
	mux.HandleFunc("POST /artifacts/{token}/comments/{comment}/delete", h.webCommentRoute)
	mux.HandleFunc("POST /artifacts/{token}/comments/{comment}/resolve", h.webCommentRoute)
	mux.HandleFunc("GET /artifacts/{token}/comments/{comment}/crop.png", h.webCropRoute)
	mux.HandleFunc("GET /artifact-snapshots/{key}", h.domCopyRoute)
	mux.HandleFunc("GET /share/{token}", h.shareRoute)
	mux.HandleFunc("GET /share/{token}/export", h.shareExportRoute)
	host := s.host.Handler()
	// The bridge answers JSON to a page of the daemon. No browser may sniff it or run it.
	for _, path := range []string{"/bridge", "/bridge/confirm"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "sandbox")
			host.ServeHTTP(w, r)
		})
	}
	mux.Handle("/", host)
	return mux
}

// webSessionRoute answers GET /artifacts/{token}/session for the session chip of the owner
// page. The link token is the right to read the link, as it is the right to see the page.
func (s *Service) webSessionRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	server.WriteJSON(w, http.StatusOK, hostSessionLink(s.links.view(rec.ID, rec.Session)))
}

// webSessionsRoute answers GET /artifacts/{token}/session/sessions: the sessions that a person
// can pick in the session chip of the owner page.
func (s *Service) webSessionsRoute(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.book.ByToken(r.PathValue("token")); !ok {
		http.NotFound(w, r)
		return
	}
	c := s.links.candidates()
	list := make([]artifacts.HostAgentSession, len(c))
	for i, v := range c {
		list[i] = hostAgentSession(v)
	}
	server.WriteJSON(w, http.StatusOK, artifacts.HostSessionList{Sessions: list})
}

// webSetSessionRoute answers POST /artifacts/{token}/session from the session chip of the owner
// page: a session id links the artifact to that session, and an empty id clears the link. The
// person of the browser is the actor. An error is {error: {code, message}}.
func (s *Service) webSetSessionRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var set artifacts.HostSessionSet
	if !server.Decode(w, r, maxPutBody, "artifact session: ", &set) {
		return
	}
	in := wire.ArtifactSessionSet{Session: set.Session, Clear: set.Session == ""}
	page, err := s.setLink(r.Context(), rec.ID, in, Actor{Type: wire.ActorHuman, Name: "browser", Via: "web"}, "web")
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, hostSessionLink(page.Link))
}

// hostSessionLink and hostAgentSession change the wire types of a link to the types of the
// library that its host page reads.
func hostSessionLink(v wire.ArtifactSessionLink) artifacts.HostSessionLink {
	l := artifacts.HostSessionLink{State: artifacts.HostSessionState(v.State), Reason: v.Reason}
	if v.Session != nil {
		s := hostAgentSession(*v.Session)
		l.Session = &s
	}
	return l
}

func hostAgentSession(v wire.ArtifactSession) artifacts.HostAgentSession {
	return artifacts.HostAgentSession{ID: v.ID, Agent: v.Harness, Title: v.Title, Folder: v.Folder, LastTurn: v.LastTurn}
}
