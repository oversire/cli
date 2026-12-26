package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// ArtifactRoutes holds the HTTP handlers of the artifacts.
type ArtifactRoutes struct{ s *artifact.Service }

// NewArtifactRoutes makes the handlers of s.
func NewArtifactRoutes(s *artifact.Service) *ArtifactRoutes { return &ArtifactRoutes{s: s} }

// Routes gives the /v1 routes of the artifacts. The put and pull routes read a folder of the
// machine of the daemon and the pending route reads the offers of this Mac, so they are
// HostOnly; the other routes are Member, and link takes a paired CLI too (LoopbackOnly). The
// export route answers the file of an export of a version or of the draft. A route with onMember
// takes ?machine=<member> for an artifact of that member.
func (h *ArtifactRoutes) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/artifacts", Access: HostOnly, Handle: h.newRoute},
		{Pattern: "POST /v1/artifacts/put", Access: HostOnly, Handle: h.putRoute},
		{Pattern: "GET /v1/artifacts", Access: Member, Handle: h.listRoute},
		{Pattern: "GET /v1/artifacts/{id}", Access: Member, Handle: h.onMember(h.detailRoute)},
		{Pattern: "POST /v1/artifacts/{id}/publish", Access: Member, Handle: h.onMember(h.publishRoute)},
		{Pattern: "POST /v1/artifacts/{id}/snapshot", Access: Member, Handle: h.snapshotRoute},
		{Pattern: "GET /v1/artifacts/{id}/comments", Access: Member, Handle: h.commentsRoute},
		{Pattern: "POST /v1/artifacts/{id}/comments", Access: Member, Handle: h.commentNewRoute},
		{Pattern: "POST /v1/artifact-comments/{comment}/reply", Access: Member, Handle: h.commentReplyRoute},
		{Pattern: "POST /v1/artifact-comments/{comment}/resolve", Access: Member,
			Handle: HumanOnly("only a person resolves a comment", h.commentResolveRoute)},
		{Pattern: "GET /v1/artifact-comments/{comment}/crop", Access: Member, Handle: h.cropRoute},
		{Pattern: "POST /v1/artifacts/{id}/export", Access: Member, Handle: h.exportRoute},
		{Pattern: "POST /v1/artifacts/{id}/shares", Access: Member, Handle: h.onMember(h.shareNewRoute)},
		{Pattern: "GET /v1/artifacts/{id}/shares", Access: Member, Handle: h.onMember(h.sharesRoute)},
		{Pattern: "POST /v1/artifacts/{id}/shares/{share}/revoke", Access: Member, Handle: h.onMember(h.shareRevokeRoute)},
		{Pattern: "POST /v1/artifacts/move", Access: Member, Handle: h.onMember(h.moveRoute)},
		{Pattern: "POST /v1/artifacts/{id}/link", Access: LoopbackOnly, Handle: h.linkRoute},
		{Pattern: "GET /v1/artifacts/pending", Access: HostOnly, Handle: h.pendingRoute},
		{Pattern: "POST /v1/artifacts/pull", Access: HostOnly, Handle: h.pullRoute},
		{Pattern: "POST /v1/artifacts/{id}/shared", Access: Member, Handle: h.onMember(h.sharedRoute)},
		{Pattern: "POST /v1/artifacts/{id}/tickets", Access: Member, Handle: h.ticketsRoute},
		{Pattern: "GET /v1/artifacts/{id}/session", Access: Member, Handle: h.onMember(h.sessionRoute)},
		{Pattern: "POST /v1/artifacts/{id}/session", Access: Member, Handle: h.onMember(h.setSessionRoute)},
		{Pattern: "POST /v1/artifacts/{id}/systems", Access: HostOnly, Handle: h.installRoute},
		{Pattern: "GET /v1/artifact-settings", Access: Member, Handle: h.settingsGet},
		{Pattern: "PUT /v1/artifact-settings", Access: Member, Handle: h.settingsPut},
		{Pattern: "GET /v1/artifact-targets", Access: Member, Handle: h.targetsGet},
		{Pattern: "PUT /v1/artifact-targets", Access: Member, Handle: RefuseDaemonUnlessHome(h.s.Home, targetsRefusal, h.targetsPut)},
		{Pattern: "POST /v1/artifacts/{id}/feedback/wait", Access: LoopbackOnly, Handle: h.feedbackWaitRoute},
		{Pattern: "GET /v1/artifact-feedback", Access: LoopbackOnly, Handle: h.feedbackOpenRoute},
		{Pattern: "GET /v1/artifact-feedback/{batch}", Access: LoopbackOnly, Handle: h.feedbackShowRoute},
	}
}

const (
	maxPutBody   = 16 << 10
	forwardLimit = 30 * time.Second // one forwarded call
)

func (h *ArtifactRoutes) newRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactNew
	if !Decode(w, r, maxPutBody, "artifact new", &in) {
		return
	}
	in.Agent = r.Header.Get(app.AgentHeader)
	out, err := h.s.New(r.Context(), in)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, out)
}

func (h *ArtifactRoutes) putRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactPut
	if !Decode(w, r, maxPutBody, "artifact put", &in) {
		return
	}
	ans, err := h.s.Put(r.Context(), in)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ans)
}

func (h *ArtifactRoutes) listRoute(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			Fail(w, app.Refuse(app.Invalid, "The limit %q is not a number from 1 to 500.", raw))
			return
		}
		limit = n
	}
	ticket := q.Get("ticket")
	if ticket == "" {
		ticket = q.Get("item")
	}
	kind := q.Get("kind")
	if kind != "" && !slices.Contains(artifact.ArtifactKinds, kind) {
		Fail(w, app.Refuse(app.Invalid, "The kind %q is not one of %s.", kind, strings.Join(artifact.ArtifactKinds, ", ")))
		return
	}
	page := h.s.List(artifact.Filter{
		Ticket:  ticket,
		Project: q.Get("project"),
		State:   artifact.ArtifactCopyState(q.Get("state")),
		Kind:    kind,
		Limit:   limit,
	})
	if q.Get("all") == "1" {
		page = h.s.ListAll(r.Context(), page, q, limit)
	}
	WriteJSON(w, http.StatusOK, page)
}

func (h *ArtifactRoutes) installRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactInstall
	if !Decode(w, r, maxPutBody, "artifact install", &in) {
		return
	}
	row, err := h.s.Install(r.Context(), r.PathValue("id"), in, r.Header.Get(app.AgentHeader))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, row)
}

func (h *ArtifactRoutes) settingsGet(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, h.s.Settings())
}

func (h *ArtifactRoutes) settingsPut(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactSettings
	if !Decode(w, r, maxPutBody, "artifact settings", &in) {
		return
	}
	out, err := h.s.SetSettings(r.Context(), in, r.Header.Get(app.AgentHeader))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

func (h *ArtifactRoutes) detailRoute(w http.ResponseWriter, r *http.Request) {
	d, err := h.s.Detail(r.PathValue("id"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, d)
}

func (h *ArtifactRoutes) publishRoute(w http.ResponseWriter, r *http.Request) {
	ans, err := h.s.Publish(r.Context(), r.PathValue("id"), r.Header.Get(app.AgentHeader))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ans)
}

// snapshotRoute answers POST /v1/artifacts/{id}/snapshot: the draft of the artifact as a new
// version with the label snapshot. The actor is an agent when the request has the agent header,
// else a person.
func (h *ArtifactRoutes) snapshotRoute(w http.ResponseWriter, r *http.Request) {
	ans, err := h.s.SaveSnapshot(r.Context(), r.PathValue("id"), exportActor(r, h.s.Machine()))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ans)
}

// webSnapshotRoute answers POST /artifacts/{token}/snapshot from the owner page, where comment
// mode freezes the view on a version. The link token is the right to save, as it is the right
// to see the page. The person of the browser is the actor. An error is {error: {code, message}}.
func (h *ArtifactRoutes) webSnapshotRoute(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	rec, ok := h.s.ByToken(token)
	if !ok || token == "" {
		http.NotFound(w, r)
		return
	}
	var in struct{}
	if !Decode(w, r, maxPutBody, "artifact snapshot: ", &in) {
		return
	}
	ans, err := h.s.SaveSnapshot(r.Context(), rec.ID, event.Actor{Type: event.ActorHuman, Name: "browser", Via: "web"})
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ans)
}

func (h *ArtifactRoutes) moveRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactMove
	if !Decode(w, r, maxPutBody, "artifact move", &in) {
		return
	}
	ans, err := h.s.Move(r.Context(), in, r.Header.Get(app.AgentHeader))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ans)
}

func (h *ArtifactRoutes) linkRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactLink
	if !Decode(w, r, maxPutBody, "artifact link", &in) {
		return
	}
	ans, err := h.s.Link(r.Context(), r.PathValue("id"), in, r.Header.Get(app.AgentHeader))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ans)
}

func (h *ArtifactRoutes) pendingRoute(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, h.s.Pending(r.URL.Query().Get("session")))
}

func (h *ArtifactRoutes) pullRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactPull
	if !Decode(w, r, maxPutBody, "artifact pull", &in) {
		return
	}
	ans, err := h.s.Pull(r.Context(), in)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, ans)
}

func (h *ArtifactRoutes) sharedRoute(w http.ResponseWriter, r *http.Request) {
	row, err := h.s.Shared(r.PathValue("id"), r.Header.Get(app.AgentHeader))
	if err != nil {
		if errors.Is(err, artifact.ErrAgentShare) {
			WriteError(w, http.StatusForbidden, err.Error())
			return
		}
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, row)
}

func (h *ArtifactRoutes) ticketsRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactTickets
	if !Decode(w, r, maxPutBody, "artifact tickets", &in) {
		return
	}
	row, err := h.s.SetTickets(r.Context(), r.PathValue("id"), in, r.Header.Get(app.AgentHeader))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, row)
}

// sessionRoute answers GET /v1/artifacts/{id}/session: the link of the artifact, the links
// before it and the sessions that a person can pick.
func (h *ArtifactRoutes) sessionRoute(w http.ResponseWriter, r *http.Request) {
	page, err := h.s.SessionPage(r.PathValue("id"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

// setSessionRoute answers POST /v1/artifacts/{id}/session. The actor is the agent of the agent
// header, else a person. The cause is here for the session of the caller, clear for a clear, app
// for the app, and set for the rest.
func (h *ArtifactRoutes) setSessionRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactSessionSet
	if !Decode(w, r, maxPutBody, "artifact session: ", &in) {
		return
	}
	a := exportActor(r, h.s.Machine())
	cause := "set"
	switch {
	case in.Here != nil:
		cause = "here"
	case strings.HasPrefix(a.Via, "app@"):
		cause = "app"
	}
	page, err := h.s.SetLink(r.Context(), r.PathValue("id"), in, a, cause)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

func (h *ArtifactRoutes) targetsGet(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, h.s.Targets())
}

// The home daemon sends the targets of its settings. An app before OVERSIRE-1253 sends its own.
const targetsRefusal = "only an app or the home sets the targets"

func (h *ArtifactRoutes) targetsPut(w http.ResponseWriter, r *http.Request) {
	if c, ok := CallerFrom(r.Context()); ok && c.IsCLI() {
		WriteError(w, http.StatusForbidden, targetsRefusal)
		return
	}
	var t artifact.ArtifactTargets
	if !Decode(w, r, maxPutBody, "artifact targets", &t) {
		return
	}
	if err := h.s.SetTargets(t); err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, h.s.Targets())
}

// Web gives the public handler of the artifacts: the stable link of each artifact, its export
// route, the share, snapshot, session and comment calls of its owner page, the reports of the
// anchors of its comments, the crops of its comments, the copies of the DOM for the crops, the
// share links of a share reader, and the page host of the library for /a/, /_t/, /h/ and the
// bridge routes.
func (h *ArtifactRoutes) Web() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /artifacts/{token}", h.stableRoute)
	mux.HandleFunc("GET /artifacts/{token}/v/{n}", h.versionRoute)
	mux.HandleFunc("GET /artifacts/{token}/live", h.liveRoute)
	mux.HandleFunc("GET /artifacts/{token}/export", h.webExportRoute)
	mux.HandleFunc("GET /artifacts/{token}/state", h.stateRoute)
	mux.HandleFunc("GET /artifacts/{token}/events", h.eventsRoute)
	mux.HandleFunc("GET /artifacts/{token}/shares", h.webSharesRoute)
	mux.HandleFunc("POST /artifacts/{token}/shares", h.webShareNewRoute)
	mux.HandleFunc("POST /artifacts/{token}/shares/{share}/revoke", h.webShareRevokeRoute)
	mux.HandleFunc("POST /artifacts/{token}/snapshot", h.webSnapshotRoute)
	mux.HandleFunc("GET /artifacts/{token}/session", h.webSessionRoute)
	mux.HandleFunc("GET /artifacts/{token}/session/sessions", h.webSessionsRoute)
	mux.HandleFunc("POST /artifacts/{token}/session", h.webSetSessionRoute)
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
	host := h.s.Host().Handler()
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
func (h *ArtifactRoutes) webSessionRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.s.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	WriteJSON(w, http.StatusOK, hostSessionLink(h.s.LinkView(rec)))
}

// webSessionsRoute answers GET /artifacts/{token}/session/sessions: the sessions that a person
// can pick in the session chip of the owner page.
func (h *ArtifactRoutes) webSessionsRoute(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.s.ByToken(r.PathValue("token")); !ok {
		http.NotFound(w, r)
		return
	}
	c := h.s.SessionCandidates()
	list := make([]artifacts.HostAgentSession, len(c))
	for i, v := range c {
		list[i] = hostAgentSession(v)
	}
	WriteJSON(w, http.StatusOK, artifacts.HostSessionList{Sessions: list})
}

// webSetSessionRoute answers POST /artifacts/{token}/session from the session chip of the owner
// page: a session id links the artifact to that session, and an empty id clears the link. The
// person of the browser is the actor. An error is {error: {code, message}}.
func (h *ArtifactRoutes) webSetSessionRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.s.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var set artifacts.HostSessionSet
	if !Decode(w, r, maxPutBody, "artifact session: ", &set) {
		return
	}
	in := artifact.ArtifactSessionSet{Session: set.Session, Clear: set.Session == ""}
	page, err := h.s.SetLink(r.Context(), rec.ID, in, event.Actor{Type: event.ActorHuman, Name: "browser", Via: "web"}, "web")
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, hostSessionLink(page.Link))
}

// hostSessionLink and hostAgentSession change the wire types of a link to the types of the
// library that its host page reads.
func hostSessionLink(v artifact.ArtifactSessionLink) artifacts.HostSessionLink {
	l := artifacts.HostSessionLink{State: artifacts.HostSessionState(v.State), Reason: v.Reason}
	if v.Session != nil {
		s := hostAgentSession(*v.Session)
		l.Session = &s
	}
	return l
}

func hostAgentSession(v artifact.ArtifactSession) artifacts.HostAgentSession {
	return artifacts.HostAgentSession{ID: v.ID, Agent: v.Harness, Title: v.Title, Folder: v.Folder, LastTurn: v.LastTurn}
}

// onMember passes a call with ?machine=<member> to that member (server.OnMember). The frames of a
// member do not reach a browser of this daemon, so it sends one after a forwarded write.
func (h *ArtifactRoutes) onMember(next http.HandlerFunc) http.HandlerFunc {
	group := h.s.Group()
	if group == nil {
		return next
	}
	forward := OnMember(group, forwardLimit, next)
	return func(w http.ResponseWriter, r *http.Request) {
		machine := r.URL.Query().Get("machine")
		if r.Method == http.MethodGet || machine == "" || machine == h.s.Machine() {
			forward(w, r)
			return
		}
		// A move names its artifact in the body.
		id := r.PathValue("id")
		if id == "" {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPutBody))
			if err != nil {
				Fail(w, app.Refuse(app.Invalid, "The call is too large."))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var in artifact.ArtifactMove
			_ = json.Unmarshal(body, &in) // the member checks the body
			id = in.ID
		}
		status := &statusWriter{ResponseWriter: w}
		forward(status, r)
		if status.code/100 == 2 && id != "" {
			h.s.Notify()
		}
	}
}

// statusWriter keeps the status of a reply.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap gives the proxy the flusher of the writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
