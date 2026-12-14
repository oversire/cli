package usage

import (
	"context"
	"encoding/json"
	"time"

	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/wire"
)

// fillBudget is the longest time that Fill waits for a transcript read.
const fillBudget = 2 * time.Second

// Fill adds tokens to a turn.ended, subagent.ended or session.ended draft of a Claude session.
// It reads the transcript first. A late or failed read leaves the draft as it is.
func (c *Capture) Fill(ctx context.Context, d *wire.EventDraft, s wire.DaemonSession) {
	if s.HarnessSession == "" || s.Harness != digest.Claude {
		return
	}
	pl := map[string]json.RawMessage{}
	if len(d.Payload) > 0 && json.Unmarshal(d.Payload, &pl) != nil {
		return
	}
	f, final := events.UsageSumFilter{Session: s.HarnessSession}, ""
	switch d.Kind {
	case wire.KindTurnEnded:
		var dur int
		_ = json.Unmarshal(pl["durationSec"], &dur)
		f.Since, f.Until = d.At.Add(-time.Duration(dur)*time.Second-time.Second), d.At.Add(time.Second)
	case wire.KindSubagentEnded:
		var id string
		_ = json.Unmarshal(pl["agentId"], &id)
		if id == "" {
			return
		}
		f.Subagent, final = id, id
	case wire.KindSessionEnded:
		f.Subagent, final = "*", "*"
	default:
		return
	}
	if !c.syncWithin(ctx, s.HarnessSession, final) {
		return
	}
	sum, _, err := c.o.Store.UsageSum(ctx, f)
	if err != nil || sum.IsZero() {
		return
	}
	pl["tokens"], _ = json.Marshal(sum)
	if d.Kind == wire.KindSubagentEnded {
		if m, err := c.o.Store.UsageModel(ctx, f); err == nil && m != "" {
			pl["model"], _ = json.Marshal(m)
		}
	}
	if b, err := json.Marshal(pl); err == nil {
		d.Payload = b
	}
}

func (c *Capture) syncWithin(ctx context.Context, session, final string) bool {
	done := make(chan error, 1)
	c.inflight.Add(1)
	go func() {
		defer c.inflight.Done()
		done <- c.Sync(ctx, session, final)
	}()
	select {
	case err := <-done:
		if err != nil {
			c.o.Log.Debug("usage: sync before an event", "err", err)
		}
		return err == nil
	case <-c.o.After(fillBudget):
		return false
	case <-ctx.Done():
		return false
	}
}
