package usage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/wire"
)

// fillBudget is the longest time that Fill waits for a transcript read.
const fillBudget = 2 * time.Second

// Fill adds tokens to a turn.ended, subagent.ended or session.ended draft. A Claude session gives its
// counts from the transcript. A session of the oversire runtime also gives them from its visor rows.
// A late or failed read leaves the draft as it is.
func (c *Capture) Fill(ctx context.Context, d *wire.EventDraft, s wire.DaemonSession) {
	claude := s.Harness == digest.Claude
	visor := s.Runtime == wire.RuntimeOversire
	if s.HarnessSession == "" || !claude && !visor {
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
	fromVisor := !claude
	if claude {
		ok, missing := c.syncWithin(ctx, s.HarnessSession, final)
		if fromVisor = visor && missing; !ok && !fromVisor {
			return
		}
	}
	var sum wire.TokenCounts
	var have bool
	if fromVisor {
		c.flushVisor(ctx)
		if d.Kind == wire.KindSessionEnded && c.o.Visor != nil {
			if u, ok := c.o.Visor.SessionUsage(ctx, s.ID); ok {
				sum, have = visorTotal(u.Total), true
			}
		}
	}
	if !have {
		var err error
		if sum, _, err = c.o.Store.UsageSum(ctx, f); err != nil {
			return
		}
	}
	if sum.IsZero() {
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

// syncWithin reads the transcript of a session. missing tells that the session has no transcript.
func (c *Capture) syncWithin(ctx context.Context, session, final string) (ok, missing bool) {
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
		return err == nil, errors.Is(err, digest.ErrNoSession)
	case <-c.o.After(fillBudget):
		return false, false
	case <-ctx.Done():
		return false, false
	}
}
