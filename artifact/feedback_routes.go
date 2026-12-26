package artifact

import (
	"net/http"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// feedbackWaitRoute answers POST /v1/artifacts/{id}/feedback/wait: zero batches or one, after the wait of the body.
func (h *Routes) feedbackWaitRoute(w http.ResponseWriter, r *http.Request) {
	var in wire.ArtifactFeedbackWait
	if !server.Decode(w, r, maxPutBody, "artifact feedback wait: ", &in) {
		return
	}
	server.MarkRead(r.Context())
	page, err := h.s.Feedback().Wait(r.Context(), r.PathValue("id"), in)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// feedbackOpenRoute answers GET /v1/artifact-feedback?open=1: each batch that has open comments, oldest first.
func (h *Routes) feedbackOpenRoute(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("open") != "1" {
		server.Fail(w, app.Refuse(app.Invalid, "Give open=1."))
		return
	}
	page, err := h.s.Feedback().Open(r.Context())
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// feedbackShowRoute answers GET /v1/artifact-feedback/{batch}: one batch. The query crops does nothing: an old
// CLI sends it. The crops come from the crop route.
func (h *Routes) feedbackShowRoute(w http.ResponseWriter, r *http.Request) {
	fb, err := h.s.Feedback().Show(r.Context(), r.PathValue("batch"))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, wire.ArtifactFeedbackPage{Batches: []wire.ArtifactFeedback{fb}})
}
