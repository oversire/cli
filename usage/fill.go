package usage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/agenttime"
	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/wire"
)

// fillBudget is the longest time that Fill waits for a transcript read.
const fillBudget = 2 * time.Second

// Fill adds time and tokens to a turn.ended, subagent.ended or session.ended draft. The time comes from the
// spans of the session; it needs only the harness session. Claude, Codex, omp and OpenCode sessions give their
// token counts from their transcripts. A session of the oversire runtime also gives them from its visor rows.
// A late or failed read leaves the tokens out.
func (c *Capture) Fill(ctx context.Context, d *wire.EventDraft, s wire.DaemonSession) {
	if s.HarnessSession == "" {
		if s.Runtime != wire.RuntimeOrca || !isLinkHarness(s.Harness) {
			return
		}
		id, ok := c.linkForWithin(ctx, s)
		if !ok {
			return
		}
		s.HarnessSession = id
	}
	pl := map[string]json.RawMessage{}
	if len(d.Payload) > 0 && json.Unmarshal(d.Payload, &pl) != nil {
		return
	}
	f, final := events.UsageSumFilter{Session: s.HarnessSession}, ""
	sf := events.SpanFilter{Session: s.HarnessSession}
	var since, until time.Time
	switch d.Kind {
	case wire.KindTurnEnded:
		var dur int
		_ = json.Unmarshal(pl["durationSec"], &dur)
		start := d.At.Add(-time.Duration(dur) * time.Second)
		f.Since, f.Until = start.Add(-time.Second), d.At.Add(time.Second)
		// durationSec is rounded, so the clip starts half a second early. The end is the Stop hook.
		sf.Agent, sf.Since, sf.Until = wire.AgentMain, f.Since, d.At
		since, until = start.Add(-500*time.Millisecond), d.At
	case wire.KindSubagentEnded:
		var id string
		_ = json.Unmarshal(pl["agentId"], &id)
		if id == "" {
			return
		}
		f.Subagent, final = id, id
		sf.Agent = id
	case wire.KindSessionEnded:
		f.Subagent, final = "*", "*"
	default:
		return
	}
	claude := s.Harness == digest.Claude
	reader := claude || c.hasTranscriptHome(s.Harness)
	visor := s.Runtime == wire.RuntimeOversire
	// The queued hook spans go to held first, so that the read of the transcript can adopt them.
	c.flushSpans(ctx)
	synced, fromVisor := false, visor && !reader
	switch {
	case claude:
		ok, missing := c.syncWithin(ctx, s.HarnessSession, final)
		fromVisor = visor && missing
		synced = ok || fromVisor
	case reader:
		ok, _ := c.syncTranscriptWithin(ctx, s.Harness, s.HarnessSession, final)
		fromVisor = visor
		synced = ok || visor
	default:
		fromVisor = visor
		synced = visor
	}
	c.writeHeld(ctx)
	changed := false
	if t := c.timeOf(ctx, sf, since, until); !t.IsZero() {
		pl["time"], _ = json.Marshal(t)
		changed = true
	}
	if (reader || visor) && (!reader || synced) && c.fillTokens(ctx, pl, d.Kind, f, s, fromVisor) {
		changed = true
	}
	if !changed {
		return
	}
	if b, err := json.Marshal(pl); err == nil {
		d.Payload = b
	}
}

// fillTokens sets tokens (and the model of a subagent) in pl. It tells if it set them.
func (c *Capture) fillTokens(ctx context.Context, pl map[string]json.RawMessage, kind string, f events.UsageSumFilter, s wire.DaemonSession, fromVisor bool) bool {
	var sum wire.TokenCounts
	var have bool
	if fromVisor {
		c.flushVisor(ctx)
		if kind == wire.KindSessionEnded && c.o.Visor != nil {
			if u, ok := c.o.Visor.SessionUsage(ctx, s.ID); ok {
				sum, have = visorTotal(u.Total), true
			}
		}
	}
	if !have {
		var err error
		if sum, _, err = c.o.Store.UsageSum(ctx, f); err != nil {
			return false
		}
	}
	if sum.IsZero() {
		return false
	}
	pl["tokens"], _ = json.Marshal(sum)
	if kind == wire.KindSubagentEnded {
		if m, err := c.o.Store.UsageModel(ctx, f); err == nil && m != "" {
			pl["model"], _ = json.Marshal(m)
		}
	}
	return true
}

// timeOf adds the time of the spans of f: one lane for each agent, each clipped to [since, until).
// A turn does not count the wait for the prompt that started it: that question belongs to the turn before.
func (c *Capture) timeOf(ctx context.Context, f events.SpanFilter, since, until time.Time) wire.AgentTimeSplit {
	var t wire.AgentTimeSplit
	spans, _, _, err := c.o.Store.Spans(ctx, f)
	if err != nil {
		c.o.Log.Debug("usage: read the spans for the time", "err", err)
		return t
	}
	lanes := map[string][]wire.AgentSpan{}
	for _, sp := range spans {
		if !since.IsZero() && sp.Kind == wire.SpanYou && sp.Sub == "question" && sp.Source == wire.SpanHook && sp.Start.Before(since) {
			continue
		}
		lanes[sp.Subagent] = append(lanes[sp.Subagent], sp)
	}
	for _, l := range lanes {
		s := agenttime.Split(agenttime.Flatten(l), since, until)
		t.Model += s.Model
		t.Machine += s.Machine
		t.Remote += s.Remote
		t.You += s.You
		t.Tool += s.Tool
	}
	return t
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

// syncTranscriptWithin reads the stored transcript of a session. missing tells that the session has no transcript.
func (c *Capture) syncTranscriptWithin(ctx context.Context, harness, session, final string) (ok, missing bool) {
	done := make(chan error, 1)
	c.inflight.Add(1)
	go func() {
		defer c.inflight.Done()
		done <- c.SyncTranscript(ctx, harness, session, final)
	}()
	select {
	case err := <-done:
		if err != nil {
			c.o.Log.Debug("usage: sync transcript before an event", "err", err)
		}
		return err == nil, errors.Is(err, agentwire.ErrNoTranscript)
	case <-c.o.After(fillBudget):
		return false, false
	case <-ctx.Done():
		return false, false
	}
}
