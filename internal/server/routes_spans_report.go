package server

import (
	"net/http"

	"github.com/oversire/cli/internal/usage"
)

// maxReport is the largest body of POST /v1/spans.
const maxReport = 4 << 10

// SpanReports takes the wait that a command of this machine reports (the usage capture).
type SpanReports interface {
	Report(r usage.AgentSpanReport) error
}

// SpanReportRoutes serves POST /v1/spans: an oversire command on this machine reports its own wait.
func SpanReportRoutes(reports SpanReports) []Route {
	return []Route{{Pattern: "POST /v1/spans", Access: LoopbackOnly, Handle: func(w http.ResponseWriter, req *http.Request) {
		var r usage.AgentSpanReport
		if !Decode(w, req, maxReport, "", &r) {
			return
		}
		if err := reports.Report(r); err != nil {
			WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		WriteJSON(w, http.StatusAccepted, map[string]int{"accepted": 1})
	}}}
}
