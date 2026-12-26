package usage

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// maxReport is the largest body of POST /v1/spans.
const maxReport = 4 << 10

// Routes serves POST /v1/spans: an oversire command on this machine reports its own wait.
func (c *Capture) Routes() []server.Route {
	return []server.Route{{Pattern: "POST /v1/spans", Access: server.LoopbackOnly, Handle: c.postSpan}}
}

func (c *Capture) postSpan(w http.ResponseWriter, req *http.Request) {
	var r wire.AgentSpanReport
	if !server.Decode(w, req, maxReport, "", &r) {
		return
	}
	sp, err := c.reportRow(r)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	c.AddSpans([]wire.AgentSpan{sp})
	server.WriteJSON(w, http.StatusAccepted, map[string]int{"accepted": 1})
}

// reportRow makes the span of a report. A remote wait on this machine is a machine span with no host.
func (c *Capture) reportRow(r wire.AgentSpanReport) (wire.AgentSpan, error) {
	name := strings.Join(strings.Fields(r.Name), " ")
	switch {
	case r.Harness == "" || r.Session == "":
		return wire.AgentSpan{}, errors.New("give the harness and the session")
	case r.Start.IsZero() || r.End.IsZero() || r.End.Before(r.Start):
		return wire.AgentSpan{}, errors.New("give a start and an end; the end must not be before the start")
	case r.Kind == "" || r.Sub == "":
		return wire.AgentSpan{}, errors.New("give the kind and the sub-kind")
	case name == "":
		return wire.AgentSpan{}, errors.New("give the name of the command")
	}
	kind, host := r.Kind, r.Host
	if kind == wire.SpanRemote && host != "" && strings.EqualFold(host, c.o.Machine) {
		kind, host = wire.SpanMachine, ""
	}
	sp := wire.AgentSpan{ID: "cmd:" + c.o.Machine + ":" + r.Session + ":" + strconv.FormatInt(r.Start.UnixMilli(), 10) + ":" + r.Sub,
		Start: r.Start, End: r.End, Machine: c.o.Machine, Harness: r.Harness, Session: r.Session, Kind: kind, Sub: r.Sub,
		Name: wire.ClipWithEllipsis(name, 80), Host: host, Source: wire.SpanDaemon, Subagent: r.Subagent}
	return usage.NormalizeSpan(sp)
}
