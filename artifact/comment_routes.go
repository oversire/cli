package artifact

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// commentHub is the stream of the tray: one list of subscribers for each artifact. A subscriber
// with a full channel drops a frame: the next frame makes the page read the list again.
type commentHub struct {
	mu   sync.Mutex
	subs map[string]map[chan artifacts.CommentChange]struct{}
}

func newCommentHub() *commentHub {
	return &commentHub{subs: map[string]map[chan artifacts.CommentChange]struct{}{}}
}

// publish gives a change to each open stream of the artifact id.
func (h *commentHub) publish(id string, ch artifacts.CommentChange) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs[id] {
		select {
		case sub <- ch:
		default:
		}
	}
}

// serve answers the stream of the comments of the artifact id: one "event: comments" for each
// change. It ends when the request ends.
func (h *commentHub) serve(w http.ResponseWriter, r *http.Request, id string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "the connection does not flush", http.StatusInternalServerError)
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	sub := make(chan artifacts.CommentChange, 1)
	h.mu.Lock()
	if h.subs[id] == nil {
		h.subs[id] = map[chan artifacts.CommentChange]struct{}{}
	}
	h.subs[id][sub] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.subs[id], sub)
		if len(h.subs[id]) == 0 {
			delete(h.subs, id)
		}
		h.mu.Unlock()
	}()
	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	for {
		select {
		case ch := <-sub:
			raw, _ := json.Marshal(ch)
			_, _ = fmt.Fprintf(w, "event: comments\ndata: %s\n\n", raw)
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// queryVersions reads each version of the query of a route by its key, in order. An absent key gives 0. Errors:
// Refuse Invalid for a value that is not a number from 1.
func queryVersions(q url.Values, keys ...string) ([]int, error) {
	ns := make([]int, len(keys))
	for i, key := range keys {
		raw := q.Get(key)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return nil, server.Refuse(server.Invalid, "The %s %q is not a number from 1.", key, raw)
		}
		ns[i] = n
	}
	return ns, nil
}

// commentsRoute answers GET /v1/artifacts/{id}/comments?state=&version=&in=: the comments of the
// artifact (an id or a name), of one origin version with version, in one state with state. in is
// the version of the match of each root; absent is the latest version.
func (s *Service) commentsRoute(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := artifacts.CommentState(q.Get("state"))
	ns, err := queryVersions(q, "version", "in")
	if err != nil {
		server.Fail(w, err)
		return
	}
	if state != "" && !state.Valid() {
		server.Fail(w, server.Refuse(server.Invalid, "The state %q is not one of pending, open, sent, addressed or resolved.", state))
		return
	}
	out, err := s.Comments(r.PathValue("id"), artifacts.CommentsListArgs{Version: ns[0], State: state}, ns[1])
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, out)
}

// commentNewRoute answers POST /v1/artifacts/{id}/comments: a comment on an element (its
// data-oid) or on a board of a canvas. The actor is an agent when the request has the agent
// header, else a person. Answers 201 with the comment.
func (s *Service) commentNewRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactCommentNew
	if !server.Decode(w, r, maxPutBody, "artifact comment: ", &in) {
		return
	}
	args := artifacts.CommentNewArgs{Version: in.Version, Text: in.Text, Anchor: artifacts.Anchor{Board: in.Board}}
	if in.OID != "" {
		args.Anchor.Element = &artifacts.ElementAnchor{OID: in.OID}
	}
	com, err := s.AddComment(r.Context(), r.PathValue("id"), args, exportActor(r, s.machine))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusCreated, com)
}

// commentReplyRoute answers POST /v1/artifact-comments/{comment}/reply: the answer of an agent to
// a thread. Addressed names the version with the change. Answers 201 with the reply.
func (s *Service) commentReplyRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactCommentReply
	if !server.Decode(w, r, maxPutBody, "artifact comment reply: ", &in) {
		return
	}
	com, err := s.ReplyComment(r.Context(), r.PathValue("comment"), in, exportActor(r, s.machine))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusCreated, com)
}

// commentResolveRoute answers POST /v1/artifact-comments/{comment}/resolve: the thread ends. The
// route refuses the agent header with 403: only a person resolves a thread.
func (s *Service) commentResolveRoute(w http.ResponseWriter, r *http.Request) {
	com, err := s.comments.Resolve(r.Context(), r.PathValue("comment"), exportActor(r, s.machine))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, com)
}

// webActor is the person of the owner page: the owner of this Mac, through the web.
func (s *Service) webActor() Actor {
	return Actor{Type: wire.ActorHuman, Name: s.comments.Owner(), Via: "web"}
}

// webCommentsRoute answers GET /artifacts/{token}/comments: each comment of the artifact for the
// tray of its owner page. all_versions=1 gives the threads of each version, newest first. in is the
// version that the page shows, for the match of each root; absent is the latest version. The link
// token is the right to read the comments, as it is the right to see the page. An error is
// {error: {code, message}}.
func (s *Service) webCommentsRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	in, err := queryVersions(r.URL.Query(), "in")
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	out, err := s.Comments(rec.ID, artifacts.CommentsListArgs{AllVersions: r.URL.Query().Get("all_versions") == "1"}, in[0])
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, out)
}

// maxAnchoredBody is the most bytes of the body of the reports of a page, and maxReports the most
// reports of one body.
const (
	maxAnchoredBody = 64 << 10
	maxReports      = 200
)

// webCommentAnchoredRoute answers POST /artifacts/{token}/comments/anchored: the reports of a page on the
// anchors of its pins, {version, reports}. The daemon keeps the first report of each row, then each open tray
// reads the list again. It answers {changed: N}. The link token is the right, as for the other web routes.
// Errors: 404 for an unknown token or version; 400 for a bad body, a report on a comment of another artifact,
// a status that is not valid, or a version at or before the origin of a comment.
func (s *Service) webCommentAnchoredRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var in artifacts.CommentsAnchoredArgs
	if !server.Decode(w, r, maxAnchoredBody, "artifact comment anchored: ", &in) {
		return
	}
	if len(in.Reports) > maxReports {
		server.WriteError(w, http.StatusBadRequest, fmt.Sprintf("artifact comment anchored: at most %d reports", maxReports))
		return
	}
	if !hasVersion(rec, in.Version) {
		writeWebShareError(w, server.Refuse(server.NotFound, "No version %d of %s.", in.Version, rec.Name))
		return
	}
	n, err := s.comments.Anchored(r.Context(), rec.ID, in)
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	if n > 0 {
		s.anchorsChanged(rec.ID)
	}
	server.WriteJSON(w, http.StatusOK, map[string]int{"changed": n})
}

// maxCommentBody is the most bytes of the body of a new comment: its text, its anchor, and a copy of the DOM.
const maxCommentBody = artifacts.MaxSnapshotBytes + art.MaxAnchorBytes + 16<<10

// webCommentNewRoute answers POST /artifacts/{token}/comments from the composer of the tray: a
// comment on the open version, or a reply with parent_id. The body can hold a snapshot of the
// DOM for the crop. The person of the browser is the author. Answers 201 with the comment.
func (s *Service) webCommentNewRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var in artifacts.CommentNewArgs
	if !server.Decode(w, r, maxCommentBody, "artifact comment: ", &in) {
		return
	}
	if in.Version == 0 {
		writeWebShareError(w, server.Refuse(server.Invalid, "The page shows a state in progress. Save it as a version first."))
		return
	}
	com, err := s.AddComment(r.Context(), rec.ID, in, s.webActor())
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	server.WriteJSON(w, http.StatusCreated, com)
}

// webCommentRoute answers POST /artifacts/{token}/comments/{comment}/edit, /delete and /resolve
// from the tray. The link token is the right to change the comments of its artifact: a comment
// of another artifact answers 404. The last path part names the change.
func (s *Service) webCommentRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	id := r.PathValue("comment")
	com, err := s.comments.Get(r.Context(), id)
	if !ok || err != nil || com.ArtifactID != rec.ID {
		http.NotFound(w, r)
		return
	}
	switch r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:] {
	case "edit":
		var in artifacts.CommentEditArgs
		if !server.Decode(w, r, maxPutBody, "artifact comment: ", &in) {
			return
		}
		com, err = s.comments.Edit(r.Context(), id, in.Text)
	case "delete":
		if err = s.comments.Delete(r.Context(), id); err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	default:
		com, err = s.comments.Resolve(r.Context(), id, s.webActor())
	}
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, com)
}

// webCommentSubmitRoute answers POST /artifacts/{token}/comments/submit: all pending comments
// of the artifact as one batch. Answers 201 with the batch.
func (s *Service) webCommentSubmitRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var in artifacts.CommentSubmitArgs
	if !server.Decode(w, r, maxPutBody, "artifact comment submit: ", &in) {
		return
	}
	b, err := s.comments.Submit(r.Context(), rec.ID, in, s.webActor())
	if err != nil {
		writeWebShareError(w, err)
		return
	}
	server.WriteJSON(w, http.StatusCreated, b)
}

// webCommentStreamRoute answers GET /artifacts/{token}/comments/stream: the stream of the tray.
func (s *Service) webCommentStreamRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.commentHub.serve(w, r, rec.ID)
}

// cropRoute answers GET /v1/artifact-comments/{comment}/crop[?wait=<dur>]: the PNG of the crop
// of the comment. With wait (60 s at most), the route waits while the crop is in the queue.
// 503 when it still is; 404 when the comment has no crop, with the reason.
func (s *Service) cropRoute(w http.ResponseWriter, r *http.Request) {
	com, err := s.comments.Get(r.Context(), r.PathValue("comment"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	if raw := r.URL.Query().Get("wait"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 || d > maxCropWait {
			server.Fail(w, server.Refuse(server.Invalid, "The wait is above 0 and at most 60s."))
			return
		}
		crop, err := s.crops.Wait(r.Context(), com, d)
		if err != nil {
			server.Fail(w, err)
			return
		}
		com.Crop = &crop
	}
	raw, err := s.cropPNG(com)
	if err != nil {
		server.Fail(w, err)
		return
	}
	writeCrop(w, raw)
}

// webCropRoute answers GET /artifacts/{token}/comments/{comment}/crop.png: the thumbnail of the
// tray of the owner page. The link token is the right, as for the other web routes. A comment
// of another artifact, a crop that is not ready and an unknown token answer 404. A share page
// has no such route.
func (s *Service) webCropRoute(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.book.ByToken(r.PathValue("token"))
	com, err := s.comments.Get(r.Context(), r.PathValue("comment"))
	if !ok || err != nil || com.ArtifactID != rec.ID {
		http.NotFound(w, r)
		return
	}
	raw, err := s.cropPNG(com)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	writeCrop(w, raw)
}

// cropPNG reads the picture of a crop that is ready. Errors: Refuse NotFound when the comment
// has no crop, with the reason, or when its picture is not on this machine; Refuse Unavailable
// when the crop is still in the queue.
func (s *Service) cropPNG(com artifacts.Comment) ([]byte, error) {
	crop := noCrop("The daemon made no crop for it.")
	if com.ParentID != "" {
		crop = noCrop("A reply has no crop.")
	}
	if com.Crop != nil {
		crop = *com.Crop
	}
	switch crop.State {
	case artifacts.CropQueued:
		return nil, server.Refuse(server.Unavailable, "The crop of %s is still in the queue.", com.ID)
	case artifacts.CropReady:
	default:
		return nil, server.Refuse(server.NotFound, "%s has no crop: %s", com.ID, crop.Reason)
	}
	raw, err := os.ReadFile(s.crops.file(com.ArtifactID, com.ID, cropExt))
	if err != nil {
		return nil, server.Refuse(server.NotFound, "The crop of %s is not on this machine.", com.ID)
	}
	return raw, nil
}

// writeCrop answers a PNG of a crop that no cache keeps.
func writeCrop(w http.ResponseWriter, raw []byte) {
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(raw)
}
