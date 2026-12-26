package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/runbook"
)

func TestReplyRefusalWithoutProblems(t *testing.T) {
	rec := httptest.NewRecorder()
	replyRun(rec, http.StatusOK, runbook.RunbookRun{}, app.Refuse(app.Conflict, "Busy."))
	if rec.Code != 409 || rec.Body.String() != "{\"error\":\"Busy.\"}\n" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}
