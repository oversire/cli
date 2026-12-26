package main

import (
	"context"
	"path/filepath"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/events"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage/prices"
	"github.com/oversire/cli/internal/usage/transcript"
)

// buildUsageCapture builds the usage capture.
func (c *cli) buildUsageCapture(ctx context.Context, p *parts) error {
	cfg, data, local, book, capt, places := p.cfg, p.data, p.local, p.book, p.capt, p.places
	rows, userHome, accBook := p.rows, p.userHome, p.accBook
	usageCapture := transcript.NewCapture(transcript.CaptureOptions{Store: rows.Usage(), Sessions: book, Ledger: c.ledger(), Places: places, Logins: accBook,
		Machine: cfg.Machine(), Projects: filepath.Join(userHome, ".claude", "projects"), ClaudeJSON: filepath.Join(userHome, ".claude.json"),
		Transcripts: []transcript.TranscriptHome{{Harness: agentwire.Claude}, {Harness: agentwire.Codex}, {Harness: agentwire.OMP}, {Harness: agentwire.OpenCode2}},
		StatePath:   filepath.Join(data, "usage-state.json"), Backfill: 30 * 24 * time.Hour, Visor: local.SessionUsage(), Log: c.log})
	capt.WithTokens(usageCapture)
	local.OnUsage(usageCapture)
	p.usageCapture = usageCapture
	return nil
}

// buildPrices builds the price book, the event routes and the usage routes, which use its costs.
func (c *cli) buildPrices(ctx context.Context, p *parts) error {
	cfg, capt, rows, oplog, accDefs := p.cfg, p.capt, p.rows, p.oplog, p.accDefs
	accLedger, agentCatalog, device := p.accLedger, p.agentCatalog, p.device
	pricesBook := prices.NewBook(oplog, accDefs, agentCatalog, rows.Usage(), accLedger, capt, func() *time.Location { return time.Local }, time.Now, device)
	p.pricesBook, p.eventRoutes = pricesBook, events.NewRoutes(rows, c.log)
	p.usageRoutes = webserver.NewUsageRoutes(rows.Usage(), accLedger, pricesBook, cfg.Machine(), capt.Human())
	return nil
}
