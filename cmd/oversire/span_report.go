package main

import (
	"context"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/usage"
)

// spanReportWait is the longest wait for the daemon to take a span report.
const spanReportWait = time.Second

// reportSpan tells the local daemon the wait of this command in a Claude shell. No env var names the subagent:
// the daemon gives the span the agent of the shell span that holds it. A failure changes nothing.
func (c *cli) reportSpan(ctx context.Context, kind usage.SpanKind, sub, name, host string, start, end time.Time) {
	session := c.env("CLAUDE_CODE_SESSION_ID")
	// In client mode the session is on this machine, not on the paired daemon.
	if session == "" || c.clientTarget() != "" {
		return
	}
	d, err := c.daemonClient()
	if err != nil {
		c.log.DebugContext(ctx, "span report", "err", err)
		return
	}
	d.http = &http.Client{Timeout: spanReportWait}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), spanReportWait)
	defer cancel()
	r := usage.AgentSpanReport{Harness: "claude", Session: session, Start: start, End: end, Kind: kind, Sub: sub, Name: name, Host: host}
	if err := d.call(ctx, http.MethodPost, "/v1/spans", r, nil); err != nil {
		c.log.DebugContext(ctx, "span report", "err", err)
	}
}
