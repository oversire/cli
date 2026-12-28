package main

import (
	"context"
	"path/filepath"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage/prices"
	"github.com/oversire/cli/internal/usage/transcript"
)

// buildUsageCapture builds the usage capture.
func (dm *daemon) buildUsageCapture(ctx context.Context, p *parts) error {
	cfg, local, book, capt, places := p.cfg, p.local, p.book, p.capt, p.places
	rows, userHome, accBook := p.rows, p.userHome, p.accBook
	usageCapture := transcript.NewCapture(transcript.CaptureOptions{Store: rows.Usage(), Sessions: book, Ledger: session.NewTicketLedger(dm.paths.Dir), Places: places, Logins: accBook,
		Machine: cfg.Machine(), Projects: filepath.Join(userHome, ".claude", "projects"), ClaudeJSON: filepath.Join(userHome, ".claude.json"),
		Transcripts: []transcript.TranscriptHome{{Harness: agentwire.Claude}, {Harness: agentwire.Codex}, {Harness: agentwire.OMP}, {Harness: agentwire.OpenCode2}},
		DB:          p.dbs.telemetry, Backfill: 30 * 24 * time.Hour, Visor: local.SessionUsage(), Log: dm.log})
	capt.WithTokens(usageCapture)
	local.OnUsage(usageCapture)
	p.usageCapture = usageCapture
	return nil
}

// buildPrices builds the price book, the event routes and the usage routes, which use its costs.
func (dm *daemon) buildPrices(ctx context.Context, p *parts) error {
	cfg, capt, rows, oplog, accDefs := p.cfg, p.capt, p.rows, p.oplog, p.accDefs
	accLedger, agentCatalog, device := p.accLedger, p.agentCatalog, p.device
	pricesBook := prices.NewBook(oplog, accDefs, agentCatalog, rows.Usage(), accLedger, capt, func() *time.Location { return time.Local }, time.Now, device)
	p.pricesBook, p.eventRoutes = pricesBook, webserver.NewEventRoutes(rows, dm.log)
	p.usageRoutes = webserver.NewUsageRoutes(rows.Usage(), accLedger, pricesBook, cfg.Machine(), capt.Human())
	return nil
}
