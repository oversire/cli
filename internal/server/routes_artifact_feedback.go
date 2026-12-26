package server

import (
	"net/http"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs"
)

// feedbackWaitRoute answers POST /v1/artifacts/{id}/feedback/wait: zero batches or one, after the wait of the body.
func (h *ArtifactRoutes) feedbackWaitRoute(w http.ResponseWriter, r *http.Request) {
	var in artifact.ArtifactFeedbackWait
	if !Decode(w, r, maxPutBody, "artifact feedback wait: ", &in) {
		return
	}
	obs.Current(r.Context()).Read()
	page, err := h.s.Feedback().Wait(r.Context(), r.PathValue("id"), in)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

// feedbackOpenRoute answers GET /v1/artifact-feedback?open=1: each batch that has open comments, oldest first.
func (h *ArtifactRoutes) feedbackOpenRoute(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("open") != "1" {
		Fail(w, app.Refuse(app.Invalid, "Give open=1."))
		return
	}
	page, err := h.s.Feedback().Open(r.Context())
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

// feedbackShowRoute answers GET /v1/artifact-feedback/{batch}: one batch. The query crops does nothing: an old
// CLI sends it. The crops come from the crop route.
func (h *ArtifactRoutes) feedbackShowRoute(w http.ResponseWriter, r *http.Request) {
	fb, err := h.s.Feedback().Show(r.Context(), r.PathValue("batch"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, artifact.ArtifactFeedbackPage{Batches: []artifact.ArtifactFeedback{fb}})
}
