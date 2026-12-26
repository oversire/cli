package main

import (
	"context"
	"path/filepath"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/prices"
	"github.com/oversire/cli/usage"
)

// buildUsageCapture builds the usage capture.
func (c *cli) buildUsageCapture(ctx context.Context, p *parts) error {
	cfg, data, local, book, capt, places := p.cfg, p.data, p.local, p.book, p.capt, p.places
	rows, userHome, accBook := p.rows, p.userHome, p.accBook
	usageCapture := usage.NewCapture(usage.CaptureOptions{Store: rows.Usage(), Sessions: book, Ledger: c.ledger(), Places: places, Logins: accBook,
		Machine: cfg.Machine(), Projects: filepath.Join(userHome, ".claude", "projects"), ClaudeJSON: filepath.Join(userHome, ".claude.json"),
		Transcripts: []usage.TranscriptHome{{Harness: agentwire.Claude}, {Harness: agentwire.Codex}, {Harness: agentwire.OMP}, {Harness: agentwire.OpenCode2}},
		StatePath:   filepath.Join(data, "usage-state.json"), Backfill: 30 * 24 * time.Hour, Visor: local.SessionUsage(), Log: c.log})
	capt.WithTokens(usageCapture)
	local.OnUsage(usageCapture)
	p.usageCapture = usageCapture
	return nil
}

// buildPrices builds the price book and the event routes, which use its costs.
func (c *cli) buildPrices(ctx context.Context, p *parts) error {
	cfg, capt, rows, oplog, store, accDefs := p.cfg, p.capt, p.rows, p.oplog, p.store, p.accDefs
	accLedger, agentCatalog, device := p.accLedger, p.agentCatalog, p.device
	pricesBook := prices.NewBook(oplog, accDefs, agentCatalog, rows.Usage(), accLedger, capt, func() *time.Location { return time.Local }, time.Now, device)
	eventRoutes := events.NewRoutes(rows, c.log).WithHome(store).WithAccountLinks(accLedger).WithCoster(pricesBook).
		WithMachine(cfg.Machine(), capt.Human())
	p.pricesBook, p.eventRoutes = pricesBook, eventRoutes
	return nil
}
